# fastCollector

[Português](README.pt-BR.md)

DaemonSet that records, on each Kubernetes node, the CPU, network and TCP counters of every pod of one application (one row per pod per sample, in a CPU file and a network file), and the lifecycle events of those pods. Part of [k8s_control_system](https://github.com/ramonvfs/k8s_control_system), where the [CSV columns](https://github.com/ramonvfs/k8s_control_system/blob/master/docs/data_schema.md) are documented.

## How it works

```
 informer (list + watch, label + spec.nodeName)   sampling loop (every SAMPLE_MS)
   pod Running ──► add target                        for each target:
   pod deleted ──► remove target                       cgroup cpu.stat            ─┐
   every change ──► Pod_Events_*.csv                   /proc/<pid>/net/dev        ─┤ cumulative
                                                       /proc/<pid>/net/snmp       ─┤ counters
                                                       /proc/<pid>/net/netstat    ─┘
                                                     current − previous ──► Pod_CPU_*.csv
                                                                          ──► Pod_Net_*.csv
```

| Source | Fields |
|--------|--------|
| Pod cgroup v2 `cpu.stat` | `usage_usec`, `throttled_usec`, `nr_throttled` |
| `/proc/<pid>/net/dev`, interface `eth0` | rx/tx bytes and packets, rx drops |
| `/proc/<pid>/net/snmp` (`Tcp`) | `ActiveOpens`, `PassiveOpens`, `RetransSegs`, `CurrEstab` |
| `/proc/<pid>/net/netstat` (`TcpExt`) | `ListenOverflows`, `ListenDrops` |

- **Pod discovery**: the pod cgroup is found from its UID (systemd and cgroupfs drivers, all QoS classes, and other kubelet cgroup roots such as kind's, by searching the hierarchy); the PID is any process of the pod, since all its containers share one network namespace. Both are resolved again if the container restarts.
- **Timing**: samples are taken at absolute deadlines (no drift); after an overrun the missed instants are skipped. Each row carries the measured interval, so rates are exact even when a sample is late.
- **No aggregation**: rows hold deltas per pod; rates and totals are computed in the analysis.
- **Two files**: CPU and network rows of a pod come from the same reading and share `Timestamp_us`, `Pod` and `SampleTime_us`, so they join exactly.
- **Logging**: lines are written by a background goroutine, flushed every second and on SIGTERM. Each run creates new files.

## Configuration

| Variable (default) | Description |
|--------------------|-------------|
| `APP_LABEL` (required) | Label selector of the monitored pods, e.g. `app=fuzzy-ctrl`. |
| `NODE_NAME` (required) | Node name (Downward API). |
| `NAMESPACE` (all) | Restrict to one namespace. |
| `SAMPLE_MS` (`100`) | Sampling period. |
| `LOG_DIR` (`/var/log/fastcollector`) | Output directory. |
| `EXP_NAME` (empty) | Optional tag in the file names. |
| `NET_IFACE` (`eth0`) | Pod network interface. |
| `CGROUP_ROOT` (`/sys/fs/cgroup`), `HOST_PROC` (`/host/proc`) | Host cgroup v2 and `/proc` mounts. |

Requirements: cgroup v2, `hostPID: true` (cgroup.procs shows host PIDs only in the host PID namespace), privileged container, RBAC `get/list/watch` on pods. See `collector.yaml`.

## Build and deploy

```
docker build -t ramonvfs/fastcollector:v2 .   # runs go vet and the tests
docker push ramonvfs/fastcollector:v2
kubectl apply -f collector.yaml               # logs in /tmp/dataset/fastcollector on each node
```

Tests only: `go test ./...` (Go 1.26). They parse fixtures and the running kernel's own files.
