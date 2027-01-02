# Part 15 A, steps 1 and 2, and the second review of #22914

Builder: LoginComponent. Plan version 28, "Part 15". Base of part 15: `a2296efca1f70490c1ffa36e889c01d506bdf415`.

## #22914, second review (points 1 to 9)

- Commit `41997a88f09af9dcf25bb4b26469a09b20fe5b94` = `legion/INFRA-9351.wip-component-18`, one commit on `9f4e7c145e7b`. Main and the reviewer have it.
- Red state: `206822d5dcb740bfd2a1de2cbd7ca477109b2214` = `wip-component-red18`: the same code without the rules.
- Green, 41 of 41: run `20270102T100239Z-41997a88f09a-b370`. Pushed to `legion/INFRA-9351.login-component` at 10:22Z. Main and the reviewer know the head. The reviewer asks for no further push.
- Red, as it has to be: run `20270102T103209Z-206822d5dcb7-63f4`, 21 rows fail by assertions. It is in the description (`body-first.md` here), which is complete but for `@HEAD@` and `@MAIN@`. Main knows. Nothing is open at #22914.
- Main was asked to pass the changed names on to the AWS builder (INFRA-10180).
- Names of `infra/core` that changed for the AWS component: `EnvoyLoginCPU`, `EnvoyLoginMemory` and `EnvoyLoginConfig.RoutesNamespaces` are gone. `EnvoyLoginConfig.CPU` and `.Memory` are strings that may not be empty.
- **#22914 is approved at `41997a88f09a` and with the merger. Nobody pushes to its branch.** The review (https://github.com/cybermonklabs/legion/pull/22914#pullrequestreview-6589618123) lists nine smaller points:
  - 1 (each issuer of `BROKER_K8S_OIDC_ISSUER` is https), 2 (no `#` in the database's address), 3 (an empty `BROKER_NATIVE_NATS_SERVER_NAMES` is refused, a missing one beside `nativeNatsUrls` is warned of), 5 (the message on `@`) and 6 (the operator's own name for `$$`) are in the commit `legion/INFRA-9351.wip-component-23` on `b34fc30d89b0`, the head of #22914 since 11:10Z. It is `1c493af8b5981a54e57a3b55e4332b2d642a554e`; `700c5ba55ab4` and `f14798b512c3` before it do not compile.  **Main decided at 11:46Z: it opens as a small pull request of its own on `main` once #22914 is in,** not in part 15's. Green, 37 of 37, at `55d3772d5fd8` (this commit with the guides on top): run `20270102T113753Z-55d3772d5fd8-f42e`. Red: `20270102T114917Z-93050568349e-a6b1` at `93050568349e`, eight checks fail by assertions. Description: `body-core.md` here. Main has the head for the AWS builder. Its red state: `wip-component-red23`.
  - 4 (two clusters: the `connection-cut` entry needs the cluster's name) is a sentence in the guides of part 13 B, `legion/INFRA-9351.wip-component-24`, since no guide of `41997a88f09a` names the component.
  - **Not done:** 7 (a server named twice, an audience listed twice, `TRUE` for `true` are refused only by the program), 8 (the preview checks no value while an address is unknown, and the ServiceAccount is made before the values are checked), 9 (the next line).
  - For the AWS component: `EnvoyLoginWorkload.CutWarning` takes a second argument, whether the setup has `nativeNatsUrls`. `EnvoyLoginWorkload.Input` is new.
- Left for a later change: `newEnvoyLoginKubernetes` repeats `newFanoutKubernetes` but for the Service and one rule, and in both the Deployment does not wait for its NetworkPolicy.

## Part 15 A

- Steps 1 and 2 with their tests, target and stored faults: `legion/INFRA-9351.wip-part15a-2`. Their red state: `legion/INFRA-9351.wip-part15a-red2` (the three new faults at once, and the connection's name without `keys=`).
- `step1.py` and `step2.py` make the code from the base's files, `mutants.py` the stored faults, `docs1.py` the two lines in the guides.
- First run at `f1a3374a5fa6` (`wip-part15a-3`), `20270102T105219Z-f1a3374a5fa6-abdc`: the package did not compile, since `joined` and `hubLogin` were taken. `airlock_mutants_apply_test`, `gazelle_test`, `changelog_fragments_test` and `bun_test_semantic_line_breaks_guides` passed.
- Repaired in `97733bc01f6e30c0e138417c37bc822a98700533` = `legion/INFRA-9351.wip-part15a-4`. **Green, 66 of 66:** run `20270102T112600Z-97733bc01f6e-4e14` (`natscallout_login_keys_test` in 28.8 s, the whole `natscallout_test` and `cipherd_test`, `airlock_mutants_apply_test`, `gazelle_test`).
- **Join with part 5** (`8d0e2f0c478712e95d0c66e2c82ba1e11497e130`): `eccf4185f34aa1bef5fa636513fcda983a1c5dcf` = `wip-part15a-5`, no text conflict. On top `44f6a7ec3149c3419dca6e0af02b12b10650d811` = `wip-part15a-6`: the opening is `unseal` in `hub_login.go`, and `hubLogin.follow` takes any loop's `run`. Red state: `a5592a462e9231b07d03d85fb32fe7a8ca42e2c9` = `wip-part15a-red6`.
- Red at `a5592a462e92`: run `20270102T120450Z-a5592a462e92-cabf`, six of the seven new tests fail by assertions. The seventh, `TestNeitherSetOfKeysSignsAsClickHouse`, has a red state of its own, `93bda83e7d44e9fbf882a5e91b8b0c49f19d83eb` = `wip-part15a-red7` (`go-red7.sh`), still to run.
- Six stored faults at `44f6a7ec3149`: all caught, run `20270102T121457Z-44f6a7ec3149-0189`. All labels there: 68 of 69, only `gazelle_test` red, for a line that part 5's next commit removes.
- **Merged with #23208's head `14df8e5c671d`: `4cde7114640e481c59e099cdd6788d98eb80e06d` = `wip-part15a-7`.** All labels there: 69 of 69, run `20270102T124126Z-4cde7114640e-e1b3`, with `//scripts:bun_test_semantic_line_breaks_guides`. The red state for the key of ClickHouse: run `20270102T125948Z-93bda83e7d44-be6a`, only that test fails.
- `body-part15a.md` is complete but for `@HEAD@`. Main opens the pull request with base `legion/INFRA-9351.login-start`. Open after it: the joins with parts 14 and 6, then steps 3 and 4, which wait for parts 7 B and 9.
- **Order of landing, from Main: part 14, then part 5, part 6 and 15 A.** Whoever lands second joins.
- **For the join with part 14** (`62c8871ebd87` and later), decided by Main at 11:46Z, mine to do:
  1. `uncheckedKind` in `queue.go` returns the `ConnectOptions`, and `serve` makes the kind from them.
  2. The set of keys that opened a request travels from `open` through `serve`, `queue` and `answer` to `send`.
  3. A rule with a test: the login's own tries are refused while the request still holds its place in the opening room. A flood under the login's public key takes no place beyond it.
  4. Part 6's three lines in `deliver` move to `queue.go` with it.
- Shape: `hub_login.go` has `Keys`, `loginKeys` (signing key, sealing key, the service's own user key, the eight letters that are shown) and `hubLogin` (one connection: `natsHub`, `loginStatus`, its loop's stop). `Service.logins` holds one or two. `answerer.keys` is the list of pairs.
- `labelOwnKey` stands in `hub_login.go` and not in `decide.go`, so that no stored fault of `decide.go` moves and part 6 has less to join.
- Nothing sets `Settings.Next`. `HoldsQueue` has no caller outside the tests before step 3 (`deadcode_test` looks only at Dispatch).
- Join with part 6: `hubLogin.follow` takes a `*loginLoop` today and has to take part 6's `loop` interface. `judgeLoop` runs by it too, with one set. `loginName` gets the service's name as its first argument. `reportLogin` has to keep part 6's silent switch. `send` has to keep `answerer.reply`.
- Each remote run: one at a time, `LEGION_REMOTE_TEST_SRC_BUNDLE=off`, `--class build-nosandbox-spot --cpus 16 --mem 64Gi --work-disk 80Gi`, with `--bazel` also `--test-disk 12Gi --sandbox-mem 12Gi`.
