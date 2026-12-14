# fastCollector

[English](README.md)

DaemonSet que registra, em cada nó do Kubernetes, os contadores de CPU, rede e TCP de cada pod de uma aplicação (uma linha por pod por amostra, num arquivo de CPU e noutro de rede) e os eventos do ciclo de vida desses pods. Faz parte do [k8s_control_system](https://github.com/ramonvfs/k8s_control_system), onde as [colunas dos CSVs](https://github.com/ramonvfs/k8s_control_system/blob/master/docs/pt-BR/data_schema.md) estão documentadas.

## Funcionamento

```
 informer (list + watch, label + spec.nodeName)   laço de amostragem (CPU a cada CPU_SAMPLE_MS,
                                                    rede a cada NET_SAMPLE_MS)
   pod Running ──► adiciona alvo                     para cada alvo:
   pod removido ──► remove alvo                        cpu.stat do cgroup         ─┐
   toda mudança ──► Pod_Events_*.csv                   /proc/<pid>/net/dev        ─┤ contadores
                                                       /proc/<pid>/net/snmp       ─┤ acumulados
                                                       /proc/<pid>/net/netstat    ─┘
                                                     atual − anterior ──► Pod_CPU_*.csv
                                                                      ──► Pod_Net_*.csv
```

| Fonte | Campos |
|-------|--------|
| `cpu.stat` do cgroup v2 do pod | `usage_usec`, `throttled_usec`, `nr_throttled` |
| `/proc/<pid>/net/dev`, interface `eth0` | bytes e pacotes rx/tx, descartes rx |
| `/proc/<pid>/net/snmp` (`Tcp`) | `ActiveOpens`, `PassiveOpens`, `RetransSegs`, `CurrEstab` |
| `/proc/<pid>/net/netstat` (`TcpExt`) | `ListenOverflows`, `ListenDrops` |

- **Descoberta dos pods**: o cgroup do pod é encontrado pelo UID (drivers systemd e cgroupfs, todas as classes de QoS e outras raízes de cgroup do kubelet, como a do kind, por busca na hierarquia); o PID é qualquer processo do pod, já que todos os contêineres compartilham o namespace de rede. Ambos são resolvidos de novo se o contêiner reiniciar.
- **Tempo**: as amostras seguem prazos absolutos (sem deriva); após um atraso, os instantes perdidos são pulados. Cada linha traz o intervalo medido, então as taxas são exatas mesmo com amostra atrasada.
- **Sem agregação**: as linhas trazem deltas por pod; taxas e totais são calculados na análise.
- **Dois arquivos, dois períodos**: a CPU é lida a cada `CPU_SAMPLE_MS` e a rede a cada `NET_SAMPLE_MS` (um múltiplo dele). As amostras de rede são feitas nos ticks de CPU, na mesma leitura de uma linha de CPU, então cada linha de rede se cruza exatamente com uma linha de CPU por (`Timestamp_us`, `Pod`); com períodos iguais, os arquivos casam linha a linha. `ConfigSampleTime_us` traz o período de cada arquivo.
- **Log**: as linhas são gravadas por uma goroutine em segundo plano, a cada segundo e no SIGTERM. Cada execução cria arquivos novos.

## Configuração

| Variável (padrão) | Descrição |
|-------------------|-----------|
| `APP_LABEL` (obrigatória) | Seletor de label dos pods, por exemplo `app=fuzzy-ctrl`. |
| `NODE_NAME` (obrigatória) | Nome do nó (Downward API). |
| `NAMESPACE` (todos) | Restringe a um namespace. |
| `SAMPLE_MS` (`100`) | Período padrão de CPU e de rede. |
| `CPU_SAMPLE_MS` (`SAMPLE_MS`) | Período de amostragem da CPU. |
| `NET_SAMPLE_MS` (`SAMPLE_MS`) | Período de amostragem de rede/TCP; múltiplo de `CPU_SAMPLE_MS`. |
| `LOG_DIR` (`/var/log/fastcollector`) | Diretório de saída. |
| `EXP_NAME` (vazio) | Marcador opcional no nome dos arquivos. |
| `NET_IFACE` (`eth0`) | Interface de rede do pod. |
| `CGROUP_ROOT` (`/sys/fs/cgroup`), `HOST_PROC` (`/host/proc`) | Montagens do cgroup v2 e do `/proc` do host. |

Requisitos: cgroup v2, `hostPID: true` (o `cgroup.procs` só mostra PIDs do host no namespace de PIDs do host), contêiner privilegiado, RBAC `get/list/watch` em pods. Veja `collector.yaml`.

## Build e implantação

```
docker build -t ramonvfs/fastcollector:v2 .   # roda go vet e os testes
docker push ramonvfs/fastcollector:v2
kubectl apply -f collector.yaml               # logs em /tmp/dataset/fastcollector em cada nó
```

Só os testes: `go test ./...` (Go 1.26). Eles leem fixtures e os próprios arquivos do kernel em execução.

## Teste no kind

Confere se os dados estão corretos (não o desempenho: nós e plantas dividem a mesma máquina). Com `kind` e `kubectl`:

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
# rodar as plantas com CONTROLLER_URL=http://127.0.0.1:30005/control e escalar o Deployment no meio
kind delete cluster --name fc-test
```

Esperado, por pod: uma linha de CPU e uma de rede por amostra; `Tcp_PassiveOpens` = linhas do log do controlador + uma readiness probe a cada `periodSeconds`; pods criados por scale-up aparecem em `Pod_Events_*` (`added`, `phase`, `ready`) e nas métricas. Resultado de 03/12/2026 (4 plantas, 60 s, 1 → 3 réplicas): contagens iguais, `SampleTime_us` p99 = 101,2 ms para 100 ms.
