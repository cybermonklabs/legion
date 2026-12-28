# Census parser fixtures

`machine.txt` is an authored machine-contract fixture, not captured output.
Its machine line includes the versioned fields consumed by the starter; tests frame it with the existing script's gzip/base64 transport and verdict lines.

The `start-*.txt` files are authored machine lines too, one per starter case: no server, a silent server, two servers, a silent second server, a gated first server beside a stock second, a closed session, and two servers where the second, read after the first, entered lame duck mode and closed its clients with `Server Shutdown` so that they could reconnect to the first unseen.

`legacy-capture.txt` is a trimmed, sanitized and recompressed capture-derived fixture from a scheduled census pod log read on 2026-12-23.
It retains the captured start, configuration, hub, server, representative connection, end and verdict line shapes.
Identifiers, configuration keys, addresses and client names are replaced with example placeholders; counts reflect the retained rows.
The machine line is absent, so this legacy log must fail closed.

`scheduled-job-capture.json` and `scheduled-pod-capture.json` retain only parsed fields from read-only Kubernetes Job/Pod list responses captured on 2026-12-23.
Object names and UIDs are consistently replaced with placeholders.
Gate-init, races and API refusals in tests are authored Kubernetes-contract cases, not captures.

The machine extension follows the published producer contract; its human transport baseline is the census script at agent-infra commit `362a9ce37e19e6621bc3aa9bbe68b33272a9c01b`, `envoy-cluster/census/nats-users.sh` and its stdout assertion cases.
