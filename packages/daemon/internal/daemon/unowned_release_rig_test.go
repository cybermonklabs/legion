package daemon

// idleRigUnownedTeardown is the line the teardown of a historical release of a pod no role could
// use writes once its record is written.
const idleRigUnownedTeardown = "outbox: released the pod of an issue no role can use; the release suspended no role, and a role that a pause or an earlier release stopped comes back at its own next wake, in a new pod"

// idleRigUnownedFoundNothing is the line that teardown writes where the runtime holds no Sandbox
// of the issue.
const idleRigUnownedFoundNothing = "outbox: the release found no Sandbox of the issue to release and released nothing"
