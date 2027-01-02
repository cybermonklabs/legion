**Approved at `0788b130d2c4ba887e43e17cebe77468db7cb811`.** I have no open finding. The change may land once #19752 is on `main`. I then read only what that join resolves by hand, and `ci` with the larger tests must be green on the head that lands.

**What I read:** the whole change, `0d9200258ee959a2f3a9b8f602de0b053e7144e7...0788b130d2c4ba887e43e17cebe77468db7cb811`, against the clean-up's point and the named limits of spec v70, and how it joins with #19752 and with `main` a6992f35.

- **The release:** the listener reads the lease and then the session's entry, both at their leaders, and releases only with the epoch that it read. It releases nothing where the newest registration names the project, and at an edge listener nothing where the session has registered elsewhere since. It claims no role back.
- **The limit:** a registration that crosses the release leaves the role free until the session's next heartbeat, about 90 seconds at most. The guide and the description say so.
- **The answers:** a stored send with `keep: false` hears `200`, no HTTP caller hears `202` for one, and a claim that landed is answered as held. No answer names a private role or its holder to a caller who may not know of it.
- **A store record that is read:** a listener that took the hub for one without a role service serves no role once it has read one of the two records, until it has read the other. `main` went on for up to ten seconds.
- **The late answer:** a request looks into its inbox after every error of its publish, so an answer that has come is given also where the flush runs out of time.
- **The repair of two lines that this join needs:** a role that is kept through an outage is noted for the clean-up in both branches of the renewal (`packages/envoy/cmd/listener/api.go`). Without either line its own cases are red.
- **The audits:** structure and correctness, on the whole change and on each later repair. Each finding is repaired or answered. These stay and are smaller: a message of a sender without a session can be stored 65 bytes over `ENVOY_LISTENER_FINISHED_BODY_LIMIT`, as on the base; `RequestCore` and the stored forward still look into their inbox only after a lost connection, as on `main`.

**Evidence at 0788b130, on the build cluster:**
- Mine: the repair 50 of 50, and without each of its two lines only that line's cases are red (`20270102T021534Z-0788b130d2c4-cdb7`). The tests that carry the clean-up 360 of 360, 8 single cases, and 2021 of 2022 neighbours (`20270102T021535Z-0788b130d2c4-e6ae`); the one red needs Quint and passes through Bazel (`20270102T023536Z-0788b130d2c4-668b`).
- Mine: @@CASES@@ random cases of kept messages through a silence of the hub, none lost. @@WAITS@@
- The implementer's: the five Go vets (`20270102T021833Z-0788b130d2c4-7afc`), and all of `cmd/listener` in one process, 17,741 pass and 2 red (`20270102T021900Z-0788b130d2c4-d455`). One needs Quint. The other, `TestARegistrationsConfirmCutOffByAReplacedConnectionMakesNoPassBeforeItsStoresMove`, shows a fault that `main` has and this change does not touch: a call under a lock on a replaced connection, whose state is not read within 100 ms, answers a loss that names no client, so the confirm is not made again (`awaitConnectedFor`, `packages/envoy/internal/bus/kv.go`). Played on `main` dbe41b85 it is red 20 of 20 and with the repair green 20 of 20 (`20270102T031757Z-39164c79e19e-6634`). I read the cause and the repair. It gets a pull request of its own.
- The implementer's, whose logs I read: `internal/bus` 4646, `internal/roles` with the role service and its server 1541, the stores 1090, `internal/session` 1199 (`20270102T021854Z-0788b130d2c4-15f5`), and the daemon's role messages (`20270102T022720Z-0788b130d2c4-fde8`). None is red. The description names the rest.

**With `main` 6c544c32** the head conflicts in `internal/contracts/BUILD.bazel` and `natslayout/native.go`. Both are #19752's files, none is of this change.

**Left as it is, named as limits in the description:** a role can be free for about 90 seconds where a newer registration crosses its release; no group of roles is at a role service anywhere yet, so no deployed stack was run.

Applied from the base at 0d9200258ee959a2f3a9b8f602de0b053e7144e7: AGENTS.md, CONTRIBUTING.md, ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md
