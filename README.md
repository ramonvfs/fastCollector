# fastCollector

[Português](README.pt-BR.md)

DaemonSet that records, on each Kubernetes node, the CPU, network and TCP counters of every pod of one application (one row per pod per sample, in a CPU file and a network file), and the lifecycle events of those pods. Part of [k8s_control_system](https://github.com/ramonvfs/k8s_control_system), where the [CSV columns](https://github.com/ramonvfs/k8s_control_system/blob/master/docs/data_schema.md) are documented.

## How it works

```
 informer (list + watch, label + spec.nodeName)   sampling loop (CPU every CPU_SAMPLE_MS,
                                                    network every NET_SAMPLE_MS)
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
- **Two files, two periods**: CPU is read every `CPU_SAMPLE_MS` and the network every `NET_SAMPLE_MS` (a multiple of it). Network samples are taken on CPU ticks, in the same reading as a CPU row, so each network row joins exactly one CPU row on (`Timestamp_us`, `Pod`); with equal periods the files match row by row. `ConfigSampleTime_us` holds the period of each file.
- **Logging**: lines are written by a background goroutine, flushed every second and on SIGTERM. Each run creates new files.

## Configuration

| Variable (default) | Description |
|--------------------|-------------|
| `APP_LABEL` (required) | Label selector of the monitored pods, e.g. `app=fuzzy-ctrl`. |
| `NODE_NAME` (required) | Node name (Downward API). |
| `NAMESPACE` (all) | Restrict to one namespace. |
| `SAMPLE_MS` (`100`) | Default period of both CPU and network. |
| `CPU_SAMPLE_MS` (`SAMPLE_MS`) | CPU sampling period. |
| `NET_SAMPLE_MS` (`SAMPLE_MS`) | Network/TCP sampling period; a multiple of `CPU_SAMPLE_MS`. |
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

## Testing on kind

Checks that the data is right (not performance: nodes and plants share one machine). With `kind` and `kubectl`:

```
cat > kind.yaml <<'K'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
  extraPortMappings: [{containerPort: 30005, hostPort: 30005, listenAddress: "127.0.0.1"}]
- role: worker
  extraMounts: [{hostPath: /tmp/kind/w1, containerPath: /tmp/dataset}]
- role: worker
  extraMounts: [{hostPath: /tmp/kind/w2, containerPath: /tmp/dataset}]
K
kind create cluster --name fc-test --config kind.yaml
docker build -t ramonvfs/fastcollector:v2 . && kind load docker-image ramonvfs/fastcollector:v2 --name fc-test
kubectl apply -f collector.yaml -f <k8s_control_system>/fuzzy-ctrl.yaml
# run plants with CONTROLLER_URL=http://127.0.0.1:30005/control, scale the Deployment midway
kind delete cluster --name fc-test
```

Expected, per pod: one CPU and one network row per sample; `Tcp_PassiveOpens` = controller log rows + one readiness probe every `periodSeconds`; pods created by a scale-up appear in `Pod_Events_*` (`added`, `phase`, `ready`) and in the metrics. Result of 2026-12-03 (4 plants, 60 s, 1 → 3 replicas): counts matched exactly, `SampleTime_us` p99 = 101.2 ms for 100 ms.
