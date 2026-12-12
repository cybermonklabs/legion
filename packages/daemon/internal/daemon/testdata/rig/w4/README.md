# Reconnect reader fixtures

These fixtures are hand-built wire-shape examples, not live captures and not proof evidence.
They must be replaced by sanitized captures from the first eligible rig runs before the final reconnect proof.

The session-list and transcript fields follow the readers at source revision `f92389986351269fdb4f0ce3f8340a19ebd3027b`.
The connection fixture follows nats-server's `/connz` JSON and includes the plugin's build suffix after the session name.
`pane-renewal.txt` is also hand-built, using the shim's spawned-line format and illustrative renewal output.
No command or live configuration produced these files.
The intended capture command is `bash scripts/e2e/session-reconnect.sh --end heartbeat-stopped --state idle` for the session list and connections, and a `--state wait` run for the transcript.
The run retains raw `sessions-<n>.json`, `connz-<n>.json`, `transcript-wait.jsonl` and pane logs privately in its caller-selected evidence directory.
Replace session and event ids, claim keys, local paths and machine details consistently when reducing captures for public fixtures.

Shim and renewal captures belong to the first base renewal run.
The watchdog stderr fixture belongs to the first post-fix stopped-heartbeat run, after its producer exists.
Neither has been captured here.
