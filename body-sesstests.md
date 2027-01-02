**Outcome:** Dispatch's tests of sessions now run the way in which Dispatch reaches sessions in production, over NATS, so the old way through the listener's HTTP routes can be deleted without losing them.

**Why:** both stacks run with `DISPATCH_SESSION_DELIVERY=envoy`, but most tests still asked a fake HTTP listener. They kept a way alive that nobody uses, and said little about the one in use. INFRA-9354, for INFRA-7180.

**Change:** tests, test kits and one setting of the test build. The program's own code only moves two lines into a function (`reachSessions`) that the test build calls too.

- **One stand-in for Envoy in Go,** `internal/dispatch/envoy/envoytest`. It holds sessions, what they follow, the holders of roles and every send, and it answers in the types of the message contract. A test can make any one question fail, wait or lose its answer.
- **The tests of the API and of `cmd/dispatch`** use it. The ones that start the real program use a real NATS server with the same stand-in behind it.
- **The browser tests' fake Envoy** answers both forms, and the test build asks it in the new form with `DISPATCH_TEST_SESSIONS_AT_ENVOY_URL=1`. A released build that knows only the listener asks the same fake in the old form.
- **What stays at the listener's routes,** each for its reason, until those routes go:
  - the tests of the HTTP client itself, of a token in the listener's address, and of the bytes that it posts;
  - the tests in which an older build runs beside this one: that build knows only the listener;
  - `subscribers_subject_test.go`, which holds a form that only the HTTP route has;
  - `TestATargetedMessageWhoseAttemptNamesAnotherSessionIsNotQueued`, whose case only the HTTP answer can make.

**What a test now asserts otherwise:**

- An envelope's id is that of the stored send. An HTTP status became the kind of Envoy's failure, and a count of HTTP calls a count of questions. A silent session is one whose record is ten minutes old, and one is gone after an hour.
- **A Retry of a stored message** is an attempt of its own, with its own key. It is no repeat.
- **`deliveries_golden`:** the words of a 503 are those of Dispatch's own client for NATS.
- **Words and fields:** the log line of a send no longer has `call_window`. A mention in a private project that the agent lacks fails with the new client's words, and so does a role that could not be resolved. On the browser's page the archivist reads "Unresponsive".
- **Release one's direct sends** are read from the stand-in (`Send.Direct`). The relay of a deleted post asks nothing and sends nothing. `messages_test.go` counts the sends that are no repeat.
- **The move of a session** no longer checks the account's bearer at the listener: over NATS that is a right of the login.
- **Three rows are gone,** each held elsewhere: the `whole` form in `subscribers_test.go` (`subscribers_subject_test.go`), the row without a form in `session_copy_project_test.go` (`envoy/client_too_large_test.go`), and a stopped handoff in `message_queue_publish_test.go` that was the same as its neighbour.
- **In the browser:** the silent agents of the Agents page have been silent for 50 minutes, since Envoy calls one gone after 60. The agent whose state changes is the writer of a message, since a claim's holder that falls silent loses the claim.

**Proven by:**

- **The Go tests** of Dispatch, `cmd/dispatch` and the outbox on the build cluster: 645 targets (run `Y`). Those that only ran out of time on the full machine ran once more by themselves and pass (run `W`).
- **The browser tests:** 248 of the 249 targets pass (run `Z`, and for five of them run `OLDB2`); the last one is named below.
- **`go vet`** of the module with each set of build tags.

**Not proven:**

- Nothing here ran against a real stack.
- `e2e/approval.e2e.ts`, "reading an approved spec and moving the caret through its numbered list", fails in shard 1026. It fails there on `main` too (`42a53e57b5d3`), so this change is not its cause.

Checks: `dispatch results --issue INFRA-9354` at `X`.
