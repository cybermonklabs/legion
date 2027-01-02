**Outcome:** a session of Oh My Pi, Claude Code or Codex can store a message to an agent, a role or a team's topic by itself, and the message survives a break of the connection.

**Why:** today each such message goes through the Envoy listener on the machine, so an agent can send nothing while that listener is down. This is the library's part in TypeScript of INFRA-7055. Nothing calls it yet: the programs follow in a pull request of their own, and a session does this only where its stack's auth service says that it may.

**Change:**

- **`SessionMail.sends.send`** stores a message to an agent or a team's topic in the log, and asks the role service to store one to a role. It answers within ten seconds: `stored`, `refused` with a reason, or `kept`.
- **A kept message** is sent again by the library until an answer says what became of it, each time with the same id. The log knows that id for 72 hours after it stored the message. So only a message whose answer got lost, and whose later tries didn't get through for three days, can be stored twice. `later` gives the last word.
- **A message that is refused or given up** says whether a try of it had no answer (`may_be_stored`), so that its agent isn't told "nobody gets it" about a message that may have arrived.
- **A second call with the same receiver and `key`** is the same message, whatever rights the session has by then: it gets that message's answer, also without a connection. The library remembers the last 1,000 messages with a key that are or may be stored.
- **After a break** kept messages go out in the order in which they were said. A message to a role is formed anew with its id where the session's rights have changed.
- **`sends.close`** takes the time that the host can wait, and returns the messages that it gave up, each with its id. The connection stays for the kept messages alone, for eleven minutes at most, whatever time the host names. The live view and the session's mail have ended by then.
- **`sends.isAllowed`** is the word of the session's present token: the new field `envoy_sends` of the auth service's answer, with the value `own`. `cipher-client` reads it from an answer and from a token file. Without it the programs keep sending through the listener, and no machine needs a setting.
- **The log of the program** names each message once it is kept and again once it is stored.

**Proven by:**

- **The cases:** `native-own-sends.test.ts` plays lost, late and repeated answers, breaks, changed rights, the limits and the end of a session against a stand-in log and role service.
- **A real NATS server:** `native-own-sends-hub.test.ts` stores a message through a real server, loses an answer, has the server refuse a subject (also one with quotes and characters that don't print), and reads the stream: each message is there once.
- **Types, Biome and the native and host tests** of `envoy-client` on the build cluster at the head, `1f199b90ebc3b09967737096b71e6293dc3ddca8`: 7,580 pass and none fails in 301 files, Biome and the types are clean (run `20270102T073005Z-1f199b90ebc3-57b1`).
- **The tests of `cipher-client`** at `87c446bc619ebee5285268c3cca31772960ed01c`: 476 pass and 6 fail. The six are the broker's refusals of an ended pod or account, which `main` lacked when this branch took it; #22548 has repaired them on `main` since.
- **The order searches of the library** and every target that depends on the change, at the head: 654 of 656 pass (run `20270102T073024Z-1f199b90ebc3-61b6`). One is `cipher-client`'s, named above. The other is `TestSessionMail_SU18_TheEndsGoOnAfterTheReturn` of the library in Go, which this doesn't touch. It fails now and then through a fault of that library on `main`: after the return, the pause before the next try of the list's end can grow longer than the connection stays open. INFRA-9024 repairs it. Alone, the same tests pass at the head (run `20270102T075952Z-1f199b90ebc3-6dd5`).

**Not proven:** no run against the role service itself or an auth service that says `own`, and no program uses this yet.

## Contract change census

- **The form of these messages** (`packages/contracts/src/envoy-native-session-send.ts`) is the form that the library in Go uses too. It is on `main` since #22340.
- **The field `envoy_sends` is new and optional.** Searched: `envoy_path_problem` and `envoy_list_differs`, the fields beside it, in this repository. The broker writes it from INFRA-9024's next pull request on. `BrokerTokenClient` and `TokenFileClient` read it here, `broker-sign-in.ts` takes it from them, and the library in Go reads it with the same pull request as the broker. Any other word than `own`, and no word at all, means no. A program of before this reads past it.
- **`BrokerToken` has one more member, `sends`.** Both clients of `cipher-client` make one. A caller that makes one of its own, as tests do, names it too: searched `listDiffers`.
- **`SessionMail` has one more member, `sends`.** Only `openSessionMail` makes one. The hosts read a type of their own (`src/host/session-mail.ts`), which doesn't change here.
- **Order of the rollout:** this and the broker's field can go in any order. The programs that call this come after it. A stack sets the field to `own` only after the old way has ended there for every agent: plugins older than pi-envoy 17.36.0 take a message under the new name of an agent's topic, answer that it is done and never show it.

Checks: `dispatch results --issue INFRA-7055` at `1f199b90ebc3b09967737096b71e6293dc3ddca8`.
