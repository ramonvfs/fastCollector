// fastcollector: per-pod CPU, network and TCP counters for the pods of one
// application on one Kubernetes node, plus their lifecycle events.
// Runs as a DaemonSet (one instance per node); see collector.yaml.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"fastcollector/internal/collector"
	"fastcollector/internal/csvlog"
	"fastcollector/internal/discovery"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)

	label := os.Getenv("APP_LABEL")
	node := os.Getenv("NODE_NAME")
	if label == "" || node == "" {
		log.Fatal("APP_LABEL (e.g. app=fuzzy-ctrl) and NODE_NAME are required")
	}
	// SAMPLE_MS sets both periods; CPU_SAMPLE_MS and NET_SAMPLE_MS override it.
	ms := func(name, def string) int {
		v, err := strconv.Atoi(env(name, def))
		if err != nil || v <= 0 {
			log.Fatalf("invalid %s %q", name, os.Getenv(name))
		}
		return v
	}
	sampleMs := ms("SAMPLE_MS", "100")
	cpuMs := ms("CPU_SAMPLE_MS", strconv.Itoa(sampleMs))
	netMs := ms("NET_SAMPLE_MS", strconv.Itoa(sampleMs))
	if netMs%cpuMs != 0 {
		log.Fatalf("NET_SAMPLE_MS (%d) must be a multiple of CPU_SAMPLE_MS (%d)", netMs, cpuMs)
	}
	cfg := collector.Config{
		Node:        node,
		Interval:    time.Duration(cpuMs) * time.Millisecond,
		NetInterval: time.Duration(netMs) * time.Millisecond,
		Iface:       env("NET_IFACE", "eth0"),
		CgroupRoot:  env("CGROUP_ROOT", "/sys/fs/cgroup"),
		HostProc:    env("HOST_PROC", "/host/proc"),
	}
	namespace := os.Getenv("NAMESPACE")
	logDir := env("LOG_DIR", "/var/log/fastcollector")

	// File names: <kind>_<start UTC>[_Exp_<EXP_NAME>]_node_<node>.csv
	suffix := time.Now().UTC().Format("2006-01-02_15-04-05")
	if e := os.Getenv("EXP_NAME"); e != "" {
		suffix += "_Exp_" + e
	}
	suffix += "_node_" + node + ".csv"
	cpuPath := filepath.Join(logDir, "Pod_CPU_"+suffix)
	netPath := filepath.Join(logDir, "Pod_Net_"+suffix)
	eventsPath := filepath.Join(logDir, "Pod_Events_"+suffix)

	// The writers are created after the API client, so a failing start
	// (e.g. in a crash loop) leaves no empty files behind. Nothing is written
	// before the informer and the sampling loop start.
	var cpuLog, netLog, events *csvlog.Writer
	col := collector.New(cfg, func(s string) { cpuLog.Write(s) }, func(s string) { netLog.Write(s) })
	w, err := discovery.NewWatcher(namespace, label, node, col, func(s string) { events.Write(s) })
	if err != nil {
		log.Fatalf("watcher: %v", err)
	}
	if cpuLog, err = csvlog.Create(cpuPath, collector.HeaderCPU); err != nil {
		log.Fatalf("cpu log: %v", err)
	}
	if netLog, err = csvlog.Create(netPath, collector.HeaderNet); err != nil {
		log.Fatalf("net log: %v", err)
	}
	if events, err = csvlog.Create(eventsPath, discovery.EventsHeader); err != nil {
		log.Fatalf("events log: %v", err)
	}

	fmt.Printf("fastcollector\n  node=%s label=%s namespace=%q\n  sample cpu=%dms net=%dms iface=%s cgroup=%s proc=%s\n  cpu=%s\n  net=%s\n  events=%s\n",
		node, label, namespace, cpuMs, netMs, cfg.Iface, cfg.CgroupRoot, cfg.HostProc, cpuPath, netPath, eventsPath)

	// SIGTERM (pod deletion) or SIGINT: stop sampling, then flush the logs.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	watchDone := make(chan error, 1)
	go func() { watchDone <- w.Run(ctx) }()
	col.Run(ctx)

	if err := <-watchDone; err != nil {
		log.Printf("watcher: %v", err)
	}
	cpuLog.Close()
	netLog.Close()
	events.Close()
	log.Print("logs flushed, exiting")
}
