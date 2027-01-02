# Part 15 A, steps 1 and 2, and the second review of #22914

Builder: LoginComponent. Plan version 28, "Part 15". Base of part 15: `a2296efca1f70490c1ffa36e889c01d506bdf415`.

## #22914, second review (points 1 to 9)

- Commit `41997a88f09af9dcf25bb4b26469a09b20fe5b94` = `legion/INFRA-9351.wip-component-18`, one commit on `9f4e7c145e7b`. Main and the reviewer have it.
- Red state: `206822d5dcb740bfd2a1de2cbd7ca477109b2214` = `wip-component-red18`: the same code without the rules.
- The run over core_test, provider_test, gcp_test, gazelle_test, changelog_fragments_test and airlock_mutants_apply_test began at 09:55Z.
- To do: when it is green, run the red state (`core_test_shard_1`, `gcp_test_shard_1`, `-test.run=^(TestALoginSetup.*|TestEachLoginSetup.*|TestTheLogin.*|TestConstructTakesTheLogins.*)$`), push `41997a88f09a` to `legion/INFRA-9351.login-component` as a fast-forward, bring the description up to date, tell Main and the reviewer.
- Names of `infra/core` that changed for the AWS component: `EnvoyLoginCPU`, `EnvoyLoginMemory` and `EnvoyLoginConfig.RoutesNamespaces` are gone. `EnvoyLoginConfig.CPU` and `.Memory` are strings that may not be empty.
- Left for a later change: `newEnvoyLoginKubernetes` repeats `newFanoutKubernetes` but for the Service and one rule, and in both the Deployment does not wait for its NetworkPolicy.

## Part 15 A

- Branch `legion/INFRA-9351.wip-part15a-1`. `step1.py` makes the code of step 1 from the base's files.
- Shape: `hub_login.go` has `Keys`, `loginKeys` (signing key, sealing key, the service's own user key, the eight letters that are shown) and `hubLogin` (one connection: `natsHub`, `loginStatus`, its loop's stop). `Service.logins` holds one or two. `answerer.keys` is the list of pairs.
- `labelOwnKey` stands in `hub_login.go` and not in `decide.go`, so that no stored fault of `decide.go` moves and part 6 has less to join.
- Nothing sets `Settings.Next`. `HoldsQueue` has no caller outside the tests before step 3, so `deadcode_test` may name it until then.
- Join with part 6: `hubLogin.follow` takes a `*loginLoop` today and has to take part 6's `loop` interface. `judgeLoop` runs by it too, with one set. `loginName` gets the service's name as its first argument. `reportLogin` has to keep part 6's silent switch. `send` has to keep `answerer.reply`.
- Each remote run: one at a time, `LEGION_REMOTE_TEST_SRC_BUNDLE=off`, `--class build-nosandbox-spot --cpus 16 --mem 64Gi --work-disk 80Gi`, with `--bazel` also `--test-disk 12Gi --sandbox-mem 12Gi`.
