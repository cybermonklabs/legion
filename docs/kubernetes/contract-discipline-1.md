# Contract discipline

This subsection is the retired TypeScript daemon's;
for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), and for the live rules [Contract discipline](contract-discipline.md#contract-discipline), the Go daemon's.

For a daemon contract change, first merge the worker image and the two plugin releases, then set `runtime.kubernetes.image` to its digest, install both plugin releases (`@sjawhar/pi-envoy`, `@sjawhar/pi-legion`) in the Legion profile, and restart the daemon.
The Go daemon's own contract discipline — which processes a boot pass relaunches, how, and what it logs
— is [Contract discipline](contract-discipline.md#contract-discipline) under [Kubernetes runtime: the Go daemon on Agent Sandbox](kubernetes-runtime-the-go-daemon-on-agent-sandbox.md#kubernetes-runtime-the-go-daemon-on-agent-sandbox); this runtime does none of it.
