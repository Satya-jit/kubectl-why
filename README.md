# kubectl-why

`kubectl describe pod` tells you everything. This tells you the one thing
you actually asked: **why is this pod not running?**

![kubectl-why demo](docs/image.gif)

```console
$ kubectl why pod checkout-7d9f4b6c5-x2abc -n prod
prod/checkout-7d9f4b6c5-x2abc (Running)

CrashLoopBackOff — the app keeps exiting

Container app starts, exits, and kubelet keeps restarting it with growing
backoff (CrashLoopBackOff). The app itself is failing — this is rarely a
Kubernetes problem. Exit code 1 is the app's own generic failure — its logs
will say why.

Evidence:
  - container app restarts: 7
  - last termination: Error, exit code 1
  - BackOff: Back-off restarting failed container (x12)

Try:
  kubectl logs checkout-7d9f4b6c5-x2abc -n prod -c app --previous  # logs from the crashed run
  Check config/env the app needs at startup — missing values are the usual cause
  kubectl describe pod checkout-7d9f4b6c5-x2abc -n prod
```

Summary first, evidence second, next steps last. That's the whole idea.

## What it can explain

- **ImagePullBackOff / ErrImagePull** — and whether it looks like a bad tag
  or a private registry with no working pull secret
- **CrashLoopBackOff** — exit code translated (127 = command not found,
  137 = SIGKILL, …), restart count, last termination
- **OOMKilled** — called out separately, with the memory limit, because
  "raise the limit or fix the leak" is a different fix than a crash loop
- **Pending, unscheduled** — insufficient CPU/memory, untolerated taints,
  nodeSelector/affinity matching nothing, unbound PVC
- **Pending, assigned** — FailedMount / FailedAttachVolume /
  FailedCreatePodSandBox, or stuck in ContainerCreating
- **CreateContainerConfigError** — missing ConfigMap/Secret/key
- **Init container stuck, failing, or running long** — and native
  sidecars (`restartPolicy: Always`) called out as sidecars
- **Probe failures** — liveness vs readiness, and what each one costs you
- **Terminating / stuck Terminating** — grace period vs a finalizer
  holding the pod
- **Failed** — a Job pod that exited non-zero, or DeadlineExceeded
- **Evicted / NodeLost / Completed / Running-but-not-ready** —
  including readiness gates holding otherwise-ready containers
- **Healthy** — says so plainly, with how long it has been ready and
  its restart count. History does not override current state: a pod
  that OOM'd last week and recovered reads as healthy, not OOMKilled.

## Install

Not in the krew index yet. Build from source:

```sh
git clone https://github.com/Satya-jit/kubectl-why
cd kubectl-why
make build
sudo install -m 0755 bin/kubectl-why /usr/local/bin/kubectl-why
kubectl why pod <name> -n <namespace>
```

Any binary named `kubectl-why` on your `PATH` works as `kubectl why`.
A krew manifest (`.krew.yaml`) is included for when releases are cut.

## Usage

```
kubectl why pod <name> [-n namespace] [--context ctx] [--kubeconfig path] [-o text|json]
```

- `-n, --namespace` — default is your kubeconfig context's namespace
- `-o json` — machine-readable, for scripts and dashboards. Each
  diagnosis carries a stable `code` (e.g. `oom_killed`, `crash_loop`,
  `pending_assigned`) and, where relevant, the `container` it blames —
  parse those, not the human title.
- Exit code `0` whenever a diagnosis is produced, even for an unhealthy
  pod. `1` only on error: pod not found, no cluster access, bad flags.

It only reads: one Pod GET and one Events LIST (selected by pod UID, so
a recreated pod doesn't inherit the old one's events). If your RBAC
can't read events, it still diagnoses from the pod alone and says so —
a warning on stderr, or a `warning` field in JSON.

## How it decides

An ordered set of rules over the pod status and its events; the first
match wins. Order carries the judgement — OOMKilled is checked before
CrashLoopBackOff because the OOM is the root cause, and a missing
ConfigMap is checked before "pending" because that's the actionable bit.
Each rule returns a summary, the evidence it rests on, and next steps.
The rules are pure functions over `corev1.Pod` + events, so every
diagnosis is unit-tested with fixture objects — no cluster needed.

## Limits, honestly

- Pods only, for now. Deployments/Jobs would mostly point back at a pod.
- It explains the state Kubernetes reports. It can't read your app's mind:
  for a crash loop it gets you to `--previous` logs fast, that's the job.
- Events expire after about an hour, so old failures may have thin evidence.
- No log fetching. Deliberate — keeps it read-only and fast.

## Develop

```sh
make test   # go test ./...
make lint   # gofmt check + go vet
make build  # bin/kubectl-why
```

MIT licensed.
