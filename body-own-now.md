**Outcome:** a session of Oh My Pi, Claude Code or Codex can store a message to an agent, a role or a team's topic by itself, and the message survives a break of the connection.

**Why:** today each such message goes through the Envoy listener on the machine, so an agent can send nothing while that listener is down. This is the library's part in TypeScript of INFRA-7055. Nothing calls it yet: the programs follow in a pull request of their own, and a session does this only where its stack's auth service says that it may.

**Change:**

- **`SessionMail.sends.send`** stores a message to an agent or a team's topic in the log, and asks the role service to store one to a role. It answers within ten seconds: `stored`, `refused` with a reason, or `kept`.
- **A kept message** is sent again by the library until an answer says what became of it, each time with the same id, so the log takes it once. `later` gives the last word.
- **A message that is refused or given up** says whether a try of it had no answer (`may_be_stored`), so that its agent isn't told "nobody gets it" about a message that may have arrived.
- **A second call with the same `key`** is the same message: it has the first call's id, and where the first still waits, its answer. The library remembers the last 1,000 keys of a session's process.
- **After a break** kept messages go out in the order in which they were said. A message to a role is formed anew with its id where the session's rights have changed.
- **`sends.close`** takes the time that the host can wait, and returns the messages that it gave up, each with its id. The connection stays until nothing is kept, for eleven minutes at most.
- **`sends.isAllowed`** is the word of the session's present token: the new field `envoy_sends` of the auth service's answer, with the value `own`. `cipher-client` reads it from an answer and from a token file. Without it the programs keep sending through the listener, and no machine needs a setting.
- **The log of the program** names each message once it is kept and again once it is stored.

**Proven by:**

- **The cases:** `native-own-sends.test.ts` plays lost, late and repeated answers, breaks, changed rights, the limits and the end of a session against a stand-in log and role service.
- **A real NATS server:** `native-own-sends-hub.test.ts` stores a message through a real server, loses an answer, has the server refuse a subject, and reads the stream: each message is there once.
- **Types, Biome and the native, host and role tests** of `envoy-client`, and those of `cipher-client`, on the build cluster: 7,532 pass and none fails in 300 files, Biome and the types are clean. That run was at `3f3afef1139c`; this head adds the line breaks of one test.
- **The order tests of session mail and role mail, and the type checks of the packages that read the library,** on the build cluster: they run at this head now, and this stays a draft until they pass.

**Not proven:** no run against the role service itself or an auth service that says `own`, and no program uses this yet.

## Contract change census

- **The form of these messages** (`packages/contracts/src/envoy-native-session-send.ts`) is the form that the library in Go uses too. It comes with #22340, which has to be on `main` before this. Until then the diff here shows its commits too.
- **The field `envoy_sends` is new and optional.** Searched: `envoy_path_problem` and `envoy_list_differs`, the fields beside it, in this repository. The broker writes it from INFRA-9024's next pull request on. `BrokerTokenClient` and `TokenFileClient` read it here, `broker-sign-in.ts` takes it from them, and the library in Go reads it with the same pull request as the broker. Any other word than `own`, and no word at all, means no. A program of before this reads past it.
- **`BrokerToken` has one more member, `sends`.** Both clients of `cipher-client` make one. A caller that makes one of its own, as tests do, names it too: searched `listDiffers`.
- **`SessionMail` has one more member, `sends`.** Only `openSessionMail` makes one. The hosts read a type of their own (`src/host/session-mail.ts`), which doesn't change here.
- **Order of the rollout:** #22340 first. Then this, in any order with the broker's field.

Checks: `dispatch results --issue INFRA-7055` at `09d1764a63c04cfa88572b470c981694ba91659f`.
