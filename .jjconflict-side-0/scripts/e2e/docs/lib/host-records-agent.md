# lib/host-records-agent.ts

The Claude Code control process for the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
`Host` starts it with `HOST_RECORDS_LAUNCH_JSON`; it is not a selector entrypoint.
The launch describes the session, run token, private root, packed plugin and its data directory, executable paths and isolated service URLs.

The wrapper requires the Claude Code version that the launch names, and writes its configuration below the private root.
Stream-mode sessions run through the production `legion claude-bridge`; terminal schedules run the real Claude composer in a private tmux server.
The scripted model is the only model endpoint.
The wrapper opens the logs of its child for append, because Bun writes a `Bun.file` target without truncating it, and a restart would overwrite the start of the earlier process's log.

Every control request must carry the launch token in `x-host-records-run`.
`/state` locates the real transcript, inbox and keeper, and `proofHook` says whether the plugin's bundle has the proof hook; `/prompt` submits through the bridge or terminal.
In a terminal, `/prompt` waits until the screen shows no running turn, types the text, and presses Enter only once the composer shows it.
It answers with the screen where that does not happen.
`/escape` presses Escape once and answers when no turn runs, or with the screen after 20 seconds.
`/close` presses Ctrl-C every half second until the terminal has ended, and answers with the screen after 20 seconds.
`/socket` forwards a request to the real inbox or keeper and bounds its answer wait to 30 seconds.
It waits up to 30 seconds for a socket that accepts a connection, because a killed bridge leaves its inbox's file behind and a new one makes its own a little after the start.
`/files` exposes only the named transcript, records, adapter/keeper proof events and output files.
`/control` and `/clear-control` write the production seam's opt-in control file.
`/inbox-sequence` sends the supplied inputs through one real inbox connection and retains the replies for the requested observation window.

The wrapper reports readiness and child exit as JSON lines.
Its files and socket replies are private proof evidence, not substitutes for durable host rows.
