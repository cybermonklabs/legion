# lib/host-records-pi-doors.ts

HTTP observation and hold points around real dependencies in the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
They do not replace Oh My Pi, its packed plugin or the listener's decisions.

`PiModelDoor(model, evidence, hostname, advertise, isSaved, savesFirst)` stands before the scripted Messages backend.
It checks marked conversation messages through the caller's durable `isSaved` reader before forwarding them and records any provider input that has no saved row.
Such an input counts as a fault, in `unsaved`, only while `savesFirst` says that the running release holds a request until its messages are saved.
Side-question `<btw>` content is excluded from that row requirement because it runs outside the conversation.
It also supplies explicitly requested offered tools and counts real requests to the `/shell/<uuid>` endpoint used by `!` commands.
`command`, `ran` and `requests` expose the generated shell command and independent execution/provider counts.

`PiListenerGate(listener, evidence)` is a loopback proxy used by local role-claim schedules.
`hold(path)` delays calls under that path until `release()`.
It retains method, path, status and timing, and does not forward a held request whose caller has already aborted, since that caller asks again and its old claim must not arrive after another session's.
Headers and response bodies otherwise pass to and from the real listener.
Both servers are unreferenced so they do not keep the runner alive; callers must release their deliberate holds.
