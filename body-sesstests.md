**Outcome:** Dispatch's tests of sessions now run the way in which Dispatch reaches sessions in production, over NATS, so the old way through the listener's HTTP routes can be deleted without losing them.

**Why:** both stacks run with `DISPATCH_SESSION_DELIVERY=envoy`, but most tests still asked a fake HTTP listener. They kept a way alive that nobody uses, and said little about the one in use. INFRA-9354, for INFRA-7180.

**Change:** tests, test kits and one setting of the test build. The program's own code only moves two lines into a function (`reachSessions`) that the test build calls too.

- **One stand-in for Envoy in Go,** `internal/dispatch/envoy/envoytest`. It holds sessions, what they follow, the holders of roles and every send, and it answers in the types of the message contract. A test can make any one question fail, wait or lose its answer.
- **The tests of the API and of `cmd/dispatch`** use it. The ones that start the real program use a real NATS server with the same stand-in behind it.
- **The browser tests' fake Envoy** answers both forms, and the test build asks it in the new form with `DISPATCH_TEST_SESSIONS_AT_ENVOY_URL=1`. A released build that knows only the listener asks the same fake in the old form.
- **The rig of `cmd/dispatch`** also makes the ClickHouse reader's durable on its stream, so a stop no longer waits five seconds for one that is not there.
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

- **The Go tests** of Dispatch, `cmd/dispatch` and the outbox on the build cluster: 645 targets (run `20270102T103517Z-0daaef46e43d-8928`), of which 629 pass there. The 16 others pass in later runs: one was a real fault in a test, now repaired, and the rest ran out of time on the full machine and ran again in small runs (`20270102T112054Z-740ab626abf9-ee3a`, `20270102T115746Z-e27a5294a607-0b3c`, `20270102T115747Z-e27a5294a607-21fa`, `20270102T121656Z-0e8392e58b09-0f7f`, `20270102T123158Z-0e8392e58b09-64c3`).
- **After the last merge of `main`:** the 40 targets that the merge and the last repairs reach (run `20270102T123329Z-744ff3f156ea-6417`): 38 pass. The vet found one compile error, now repaired. At this head both vets, the Gazelle check and that package's targets pass (run `20270102T125558Z-0175b8e09909-bac7`), and so does `dispatch_test_shard_11`, which had run out of time (run `20270102T130248Z-0175b8e09909-1d0d`).
- **A planted fault:** `Direct` reads a session that is silent or gone as live (`fb2faeda3377`, a commit on a scratch branch). Then `conversations_test_shard_2`, `conversations_test_shard_3` and `removal_request_test` in `api/tests` fail (run `20270102T122749Z-fb2faeda3377-071e`).
- **The browser tests:** 248 of the 249 targets pass (run `20270102T101503Z-0daaef46e43d-9d70`, and for five of them run `20270102T113505Z-bde8544253b2-ba7c`); the last one is named below.
- **`go vet`** of the module with each set of build tags.

**Not proven:**

- Nothing here ran against a real stack.
- `e2e/approval.e2e.ts`, "reading an approved spec and moving the caret through its numbered list", fails in shard 1026. It fails there on `main` too (`42a53e57b5d3`), so this change is not its cause.

Checks: `dispatch results --issue INFRA-9354` at `0175b8e099097e390ede75580f59bdde1e06f0d1`.
