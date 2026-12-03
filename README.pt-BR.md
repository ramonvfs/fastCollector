# fastCollector

[English](README.md)

DaemonSet que registra, em cada nó do Kubernetes, os contadores de CPU, rede e TCP de cada pod de uma aplicação (uma linha por pod por amostra, num arquivo de CPU e noutro de rede) e os eventos do ciclo de vida desses pods. Faz parte do [k8s_control_system](https://github.com/ramonvfs/k8s_control_system), onde as [colunas dos CSVs](https://github.com/ramonvfs/k8s_control_system/blob/master/docs/pt-BR/data_schema.md) estão documentadas.

## Funcionamento

```
 informer (list + watch, label + spec.nodeName)   laço de amostragem (a cada SAMPLE_MS)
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
- **Dois arquivos**: as linhas de CPU e de rede de um pod vêm da mesma leitura e têm os mesmos `Timestamp_us`, `Pod` e `SampleTime_us`, então o cruzamento é exato.
- **Log**: as linhas são gravadas por uma goroutine em segundo plano, a cada segundo e no SIGTERM. Cada execução cria arquivos novos.

## Configuração

| Variável (padrão) | Descrição |
|-------------------|-----------|
| `APP_LABEL` (obrigatória) | Seletor de label dos pods, por exemplo `app=fuzzy-ctrl`. |
| `NODE_NAME` (obrigatória) | Nome do nó (Downward API). |
| `NAMESPACE` (todos) | Restringe a um namespace. |
| `SAMPLE_MS` (`100`) | Período de amostragem. |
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
