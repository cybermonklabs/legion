# Census parser fixtures

`machine.txt` is an authored machine-contract fixture, not captured output.
Its machine line includes the versioned fields consumed by the starter; tests frame it with the script's gzip/base64 transport and verdict lines.

The `start-*.txt` files are authored machine lines, one per starter case: no server, a silent server, two servers, a silent second server, a closed session, and two servers where the second entered lame duck mode and closed its clients so that they could reconnect to the first unseen.

`legacy-capture.txt` is a trimmed, sanitized and recompressed capture-derived fixture from a scheduled census pod log read on 2026-12-23.
Identifiers, configuration keys, addresses and client names are example placeholders.
It has no machine line, so it gives no reading.

`scheduled-job-capture.json` and `scheduled-pod-capture.json` retain parsed fields from Kubernetes Job/Pod responses captured on 2026-12-23, with placeholder names and UIDs.
Races and API refusals in tests are authored Kubernetes-contract cases, not captures.

`login-reading.txt` is the output of agent-infra's census test at commit `8534379e4baac87bfe2d1f7db0a1f36d88d50e92`, from `envoy-cluster/census/testdata/reading.log`.
The original's SHA-256 is `e7f8d0ddb9d744c1b471981a7a34f8ee7cbac5e92358efdf1a0e11b70a1f338c`.
The three human-readable `server` addresses are replaced with `192.0.2.1`, `192.0.2.2` and `192.0.2.3` before recompression.
Every other address in the unpacked text is `127.0.0.1`.
Its machine lines are unchanged.
On `envoy-nats-0`, admitted ended connection `32` has class `no-user` and a name tag, whereas refused connection `31` has no name tag.
On `envoy-nats-1`, login connection `21` is open in the first machine line but appears only in `authEnded` in the closing round.
On `envoy-nats-2`, the untagged daemon is connection `22`, not the login service's connection `21`.
