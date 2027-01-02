**Outcome:** a session that takes a role by force gets it at once, also where the role service can't say whether its holder still runs.

**Why:** since #19752 the role service answers a question for the holder with `unavailable` and the holder's epoch while nobody can say whether that holder runs, or whether the session may see it. The library read only the wait in that answer, so a claim by force waited for it, up to minutes, though the epoch is all that the claim needs. INFRA-9025.

**What to read:** this stands on #19752, which isn't on `main` yet. It stays a draft until then. Its own part alone: `git diff 431d8a416186bd13800477d72c59843da9784737..cfdc63211ad564e9167cf857a6119823684184c4`.

**Change:**

- **A claim by force goes at once with that epoch,** as if the host had named it. If another session has taken the role since, that session keeps it.
- **An epoch older than one that the library knows** counts for nothing.
- **Where a claim for the same order is still without an answer, or the epoch is the session's own,** the session goes on with a soft claim, which takes the role from nobody.
- **`holder()` hands the answer with its epoch on to the host,** and the host's claim by force uses it. A host that doesn't know the field goes on as before.
- **Tests only:** the stand-in of the read service gives a session its own mail beside the 64 replaced ones of a page, as the service in Go does. The order tests of session mail have 601 parts, a prime, so each part plays many starts. `ARCHITECTURE.md` says what those tests cost today.

**Proven by:**

- **The claim:** the three new runs of case K25 in `native-role-cases-waits.test.ts`, a new test in `session-transport.test.ts`, and four new orders in the order tests of role mail. Their judge now also demands that such a claim goes at once.
- **The control:** the same tests with the old library files and the old stand-in, on the build cluster. 10 fail: 3 of the cases, 1 of the host, 5 of the role orders and 1 of the stand-in. Each is about such an epoch or the 65th mailbox. The third run of K25 passes there too, since it checks that a soft claim stays as it was.
- **Types, Biome and the native, host and role tests** of `envoy-client`, on the build cluster: running at this head.
- **The order tests of session mail and role mail, the replaced plays and the type checks of the packages that read the library,** on the build cluster: running at this head.

**Not proven:** no run against the role service itself. The tests use the library's stand-in, which answers in the form of the contract (`packages/contracts/src/envoy-native-roles.ts`).

## Contract change census

- **The field:** `holder_epoch` of an `unavailable` answer to `read`. It came to the contract before this change and is optional. Nothing in `packages/contracts` changes here.
- **Who gives it:** the role service, with #19752.
- **Who reads it:** `readPutOff` in `src/native/lease.ts` and `epochOf` in `src/host/session-transport.ts`. Both are in this change.
- **What the library gives on:** the type `RoleHolder` has one more form, `unavailable` with an epoch. Its one reader in this repository is that host file: a search for `RoleHolder` and `.holder(` in `packages` and `scripts` finds no other, apart from tests. `readRoleHolder` in `pi-envoy` asks the listener and has a type of its own. In theorem-labs/agent-infra a code search for `RoleHolder` finds no file of `envoy-measure`, the one part there that runs this library.
- **Order of the rollout:** none. Without the field the library behaves as before.

Checks: `dispatch results --issue INFRA-9025` at `cfdc63211ad564e9167cf857a6119823684184c4`.
