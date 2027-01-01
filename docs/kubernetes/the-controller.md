# The controller

The controller is the one Legion session a person talks to.
`controller` in `legion.yaml` says who launches it:
`operator` (the default), a person running `legion controller start` on a machine of theirs ([Operator-launched controller](operator-launched-controller.md#operator-launched-controller)), or `daemon`, the daemon itself, as an Agent Sandbox pod it supervises ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)), or under `runtime: tmux` as a pane in a window of its own (docs/deployment.md, "The `runtime.tmux` block").
`controller: daemon` needs `dispatch_url` (`controller: daemon needs dispatch_url: …`), and the loader refuses any value but the two.

Under either mode a controller reads its daemon's resolved settings
— `worker_boot_timeout_seconds`, `admission_cap`, `hooks` (each hook's `name`, `on`, `moves`, `every`, `roles` and `prompt_file`, and never the words it puts in front of its roles) and the rest of `legion.yaml`, with every credential, credential source and credential file path left out
— from `read_state`'s `settings` (contract 35, LEGION-791), never from the ConfigMap in `legion-system`, which the account the project's pods run as may not read.

When the pod of an issue cannot start, no agent of the issue can act, so the daemon tells the project's controller once, and starts nothing of the issue until somebody lets it go on ([When a pod cannot start](a-pod-that-stops-answering.md#when-a-pod-cannot-start)).

## Controller liveness

Under either `controller` mode the daemon checks the project's controller every minute:
it reads the controller's record and, while a session holds it, that session's liveness from the Envoy role registry.
While no session holds the current capability, or the registry says the session is gone, it logs `controller not registered; run legion controller start` at most once per `worker_boot_timeout_seconds`.
Under `controller: daemon` the line goes on with that mode's remedy, `… only under controller: operator; this daemon launches its own controller and relaunches it`, and names the state of the controller's claim as the daemon's store holds it (`claimState`):
`launching` while a launch is in flight, `failed` or `queued` while the daemon waits to retry it, so a launch or a backoff reads apart from a death.
A boot under `controller: daemon` with no live controller logs the line from its first check until its first launch registers, and again each `worker_boot_timeout_seconds` while scheduling and the image pull take longer than that.
The check runs beside the daemon's keeping of its controller and never waits on a launch, however long one takes.
While the registry holds the controller role for nobody, the daemon also logs `controller
liveness: the controller role has no live holder; the controller is gone` at every check.
Both modes log both lines on the same schedule, and every line names the mode (`mode`;
the not-registered line also says whether a session holds the record, `registered`), so one log query on either line's text counts either mode.
