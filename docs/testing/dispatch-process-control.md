# Observing a Dispatch test process

The required-members fixture starts the real `cmd/dispatch` binary with `testhooks`.
`callerfixture.NewProcessControl(t)` creates one control client for each process.
Its `Configure` method appends two anonymous pipes to the command's inherited files and sets `TEST_PROCESS_CONTROL_FDS` to their descriptor numbers.
Call `Ready` after starting the process; it closes the parent's copies of the child's pipe ends and reads the process's release metadata.

The channel is not an HTTP route and opens no listener.
Only the fixture and the child inherit its pipe ends; the child marks them close-on-exec.
It answers the release build used by `release_pass_receipts`, the names in the compiled `releasePasses` registration, and associated data observed for a question-map ETag.
The AEAD wrapper delegates each operation without changing its return value or error.
The channel returns no key or decrypted tag contents, and writes nothing to the product process's standard output or standard error.

An unknown tag is an error.
The observer retains at most 4 MiB of tag names and associated data; after exceeding that bound, every lookup is an error.
A canceled exchange closes the channel so its answer cannot be mistaken for a later call's answer.
The caller must treat missing associated data and a failed authenticated open as fatal.
No observer, control handler, or registration is compiled without `testhooks`.
The ordinary and tagged `registerQuestionsState` implementations must keep the same initialization apart from the tagged observer call.
