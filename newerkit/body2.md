**Outcome:** two copies of one program that follow topics under the same name can tell which of them is the newer, so that only that one hands on messages.

**Why:** `envoy-follow` (INFRA-7057, [the page](https://dispatch.theorem.dev/issues/INFRA-7057/artifacts/programs-follow-md)) runs in two copies for a while when a program is rolled out. Both get every message, and the older one has to stand back. It is work of INFRA-9590, and it changes the heartbeat of INFRA-8632 and the library of INFRA-9024.

**Change:**

- **A heartbeat can ask,** with `newer_wanted`, whether a newer copy runs. The answer has `newer`, and `newer_id` where there is one.
- **The read service stores nothing new for it.** It writes the copy's own presence, then reads the others under the same name. So the newer of two copies never hears of the older one, and the older hears of the newer at its next heartbeat.
- **A copy counts for 300 seconds after its last heartbeat,** and by its id, which begins with the time of its start. Copies with another kind of id are not compared.
- **`nativeclient` has `Config.NewerWanted` and `Session.NewerCopy(ctx, maxAge)`.** The call sends the next heartbeat early if the last answer is older than `maxAge`. It shortens no pause after a refused or unanswered heartbeat. It can cut short the wait that an answer about mail names, as a regular heartbeat does too.
- **Where no answer comes, the last word stays.** A copy that was told of a newer one does not go on because the service is silent.

**What it is not:** a lock. For a moment both copies can take themselves for the newest, and a clock that runs ahead makes its copy the newer one. The page accepts both, since each message carries its id.

## Verification

| What | Where | Result |
| --- | --- | --- |
| The read service's answer, its 300 seconds, and that a session that does not ask hears nothing new | `internal/catchup`, `newer_test.go` | pass |
| A copy that the leader lists and cannot read gives no word | `presence`, `newer_test.go` | pass |
| The library: what it asks, what it keeps when no answer comes, and which pauses `NewerCopy` leaves alone | `nativeclient`, `newer_test.go` | pass, the early heartbeat 20 times of 20 |
| The shared vectors | `listenerwire/native` in Go, `envoy-native-heartbeat.test.ts` in TypeScript | pass |
| 19 faults planted in the new code, one at a time | the tests above | each caught |
| `catchup_test`, `nativeclient_test`, `presence_test`, `native_test` and `//:gazelle_test`, 53 tests, before the last commit | build cluster | run `20270102T032640Z-82bc55953f67-cfcf`, each green |
| `go vet` over eight sets of packages, before the last commit | build cluster | run `20270102T032732Z-82bc55953f67-9f26`, 8 of 8 |
| The targets that the last commit reaches: `catchup_test`, `presence_test` and `//:gazelle_test` | build cluster, at this head | run `20270102T035110Z-63dd9e0f80db-2d88`, 34 of 34 tests |

**The last commit** takes 300 seconds in place of an hour, which both reviewers found, and gives the test room for a slow start.

## Contract change census

| Contract | Writers | Readers | What they need |
| --- | --- | --- | --- |
| Heartbeat request, `newer_wanted` (new, optional) | `nativeclient`, where the program asks | the read service (`internal/catchup`) | an older service ignores the field and answers without `newer` |
| Heartbeat answer, `newer` and `newer_id` (new, optional) | the read service, only to one that asked | `nativeclient`; the plugins' reader in `packages/contracts/src/envoy-native-heartbeat.ts` | an older reader ignores them. An unreadable word counts as none, and the rest of the answer counts |
| The shared vectors `fixtures/envoy-native/heartbeat.json` | by hand | the Go test of `listenerwire/native` and the TypeScript test | both read the new cases |

**Order of the rollout:** any. A program that asks an older service hears "no fresh word" and keeps what it knew.

**The search,** over the whole repository at this head: `git grep -l -E 'HeartbeatAnswer|HeartbeatRequest|heartbeatAnswer|heartbeatRequest|envoy-native-heartbeat|envoy-native/heartbeat'`, 97 files. Outside tests, documents and generated code, these send or read a heartbeat:

- `nativeclient/heartbeat.go` and `internal/catchup/heartbeat.go`, which this changes.
- `packages/envoy-client/src/native/mail-link.ts`, the plugins' client. It reads with the shared reader and never asks.
- `cmd/envoy-probe/probe/native.go`. It reads `HeartbeatAnswer` with the Go reader, looks at neither field and never asks.
- `internal/sessionmailruns/calls.go`, the judge of the library's runs. It gives answers without the two fields, as an older service does.

**Proven by:** the runs above, at the head named below.

**Not proven:** two copies of a real program in a deployment, since `envoy-follow` is not on `main` yet.

Checks: `dispatch results --issue INFRA-9590`, head `63dd9e0f80dbe7fda793331bef25af8cf5d3ab58`. This part adds no check of its own.
