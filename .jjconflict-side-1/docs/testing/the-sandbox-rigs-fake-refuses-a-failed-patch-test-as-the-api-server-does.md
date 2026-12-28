# The sandbox rig's fake refuses a failed patch test as the API server does

In `packages/daemon/internal/runtime/sandbox`, every reaction that applies a Sandbox patch to a tracker applies it through `applySandboxPatches` (`rig_test.go`).
That holds for the rig's own reaction and for each one a test prepends, whatever tracker it applies to.
The helper answers a failed fence as the API server does, with a 422.
Its doc comment describes client-go's different response.
Only an Invalid response activates the relabel retry in `ensureSandbox`.
So under the fake's own answer, a write of the Sandbox between a launch's read and its relabel fails the launch.
A reaction that answers a patch with an error of its own, such as a made-up refusal or a lost answer, keeps that answer.
`TestARelabelReadsAgainAfterAConcurrentStatusUpdate` (`busy_test.go`) forces such a write, and fails under the fake's own answer.
A launch that fails so logs only the failed fence, not the write that moved the resourceVersion.
A CI log does not identify that write.
The regression forces one such write.
