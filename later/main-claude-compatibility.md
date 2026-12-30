# MAIN Claude compatibility preparation

`main-claude-compatibility.sh` prepares sources and commands only. It does not install dependencies, build, run tests, launch a host, or contact CI. No qualification result is claimed. NEXT D is `8f5c304362c44c4b17773c30b19cf9a40c3676d9`.

## Inputs and isolation

Run this on the parent's remote qualification machine:

```bash
COMPAT_SOURCE_REPO=/path/to/local/legion \
  bash /path/to/main-claude-compatibility.sh \
  "$NEXT_D_SHA" \
  a8c6bf7fad6212c0382308ab2999b213a7b88ae2 \
  /path/to/new-compatibility-output
```

Both revisions must be full commit SHAs already present in that local repository. The MAIN pin is fixed in the script, not a moving ref: `a8c6bf7fad6212c0382308ab2999b213a7b88ae2`, the main commit that NEXT D last joined (merge `71a5d1941f20cfcb77cb2b8591678be7273c9244`). `d-claude-compat.sh` and `d-extra.sh` pass the same SHA and inject the current preparation script from the tester's source directory, so change all three together. The preparer requires the pin to be an ancestor of NEXT D, which refuses `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed` and every other D commit from before that merge. It refuses MAIN and the old D candidate `dec5ec719e74cee2dbc16d58b82b62f3326f426a` as the product revision by exact SHA.

The output must be new and outside the shared repository. A private `GIT_INDEX_FILE`, `git read-tree`, and `git checkout-index --prefix` materialize the complete NEXT D source tree into `OUTPUT/fixture`. Neither the shared index nor its checkout changes. Source blobs are checked against the immutable tree. Symlinks leaving the fixture are refused.

The preparer removes NEXT D's Claude test directory, envoy-client and cipher-client test directories, `packages/contracts/fixtures/envelope-without-role.json`, and test-fixtures package from the isolated fixture (keeping NEXT D's production `packages/contracts/fixtures/daemon-api/` data intact). It then copies only the reviewed MAIN test/helper list below, plus MAIN's `packages/test-fixtures/package.json`. No MAIN production source, production package manifest, assertion edit, or records adapter is overlaid. All production files, runtime package exports, lockfile, Bun pin, and other repository configuration remain NEXT D's bytes and are hashed against NEXT D's tree before any dependency install or test run.

## Exact test and helper manifest

The eleven MAIN suites, all under `packages/claude-envoy/tests/`, are:

- `channel-relay.test.ts`
- `channel-startup-flush.test.ts`
- `envelope-role-field.test.ts`
- `envoy-channel-consumer-stop.test.ts`
- `envoy-channel-deregistration.test.ts`
- `envoy-channel-handoff.test.ts`
- `envoy-channel-refused-topics.test.ts`
- `envoy-channel-relay-loss.test.ts`
- `envoy-role-claim.test.ts`
- `envoy-role-reassertion.test.ts`
- `envoy-channel-registry.test.ts`

Their MAIN helper closure is copied unchanged:

- `packages/claude-envoy/tests/channel-session-harness.ts`
- `packages/claude-envoy/tests/no-transpiler-cache-preload.ts`
- `packages/claude-envoy/tests/pane-environment.ts`
- `packages/claude-envoy/tests/transpiler-cache.ts`
- `packages/envoy-client/test/registration-outage.ts`
- `packages/envoy-client/test/relay-socket-stand-in.ts`
- `packages/envoy-client/test/subscribe-answer.ts`
- `packages/cipher-client/test/no-outside-services-preload.ts`
- `packages/cipher-client/test/sign-ins.ts`
- `packages/contracts/fixtures/envelope-without-role.json`
- `packages/test-fixtures/src/deadline.ts`
- `packages/test-fixtures/src/fake-clock.ts`
- `packages/test-fixtures/src/fixture-secret.ts`
- `packages/test-fixtures/src/remove-trees.ts`
- `packages/test-fixtures/src/row-clock.ts`
- `packages/test-fixtures/src/row-deadline.ts`
- `packages/test-fixtures/src/temporary-directories.ts`
- `packages/test-fixtures/src/timer-record.ts`
- `packages/test-fixtures/src/wait.ts`

`temporary-directories.ts` starts `remove-trees.ts` as a fallback cleanup subprocess rather than importing it; that edge is explicit. The sign-in helper is reached through the relay socket helper. It imports `jose`; the other non-builtin external helper dependency is `@nats-io/nats-core`, including its `/internal` export. Dependencies come from NEXT D's frozen lockfile.

Bun loads preloads from two places, and the import walk starts from both as well as from the eleven suites:

- The command line names `@legion/test-fixtures/row-deadline`, which is `packages/test-fixtures/src/row-deadline.ts` from MAIN.
- `packages/claude-envoy/bunfig.toml` names the rest. The preparer reads the `[test]` preload list from NEXT D's copy, because that copy is the one in the fixture. A preload under a replaced test directory must be in the MAIN overlay; any other must be a file that NEXT D keeps. Otherwise preparation fails.

At the MAIN pin that `bunfig.toml` names three files:

- `packages/contracts/src/held-secrets-test-preload.ts` is outside the replaced directories, so the fixture uses NEXT D's copy and NEXT D's copies of its imports, `packages/contracts/src/held-secrets.ts` and `bazel/bun/case-hook.ts`. The walk does not follow this file's imports.
- `packages/claude-envoy/tests/no-transpiler-cache-preload.ts` comes from MAIN and imports `packages/claude-envoy/tests/transpiler-cache.ts`, also from MAIN.
- `packages/cipher-client/test/no-outside-services-preload.ts` comes from MAIN and imports NEXT D's `packages/cipher-client/src/environment.ts`, which is in the product boundary.

The script follows MAIN's static test/helper imports and checks every local import against either this overlay or an explicit NEXT D product boundary. It also requires NEXT D's workspace exports to resolve those imports to the same paths MAIN used. Missing files, unlisted helpers, new product-boundary imports, changed export targets, and unlisted dynamic module inputs fail preparation. The only dynamic import in the reviewed helper closure is the Node builtin `node:timers/promises`.

`OUTPUT/manifest.json` records both immutable SHAs, each MAIN test/helper blob and SHA-256, import edges, the cleanup subprocess edge, the preload paths read from NEXT D's `bunfig.toml` (`next_d_bun_preloads`), removed NEXT D test inputs, the direct product boundary, the command, and `source-prepared-not-run` status. `OUTPUT/product-inputs.json` inventories every retained NEXT D repository input with its blob and SHA-256, including transitive production sources and configuration. `main.sha`, `next-d.sha`, and `command.txt` make the pins and command readable without parsing JSON.

## Why D's harness cannot mask the legacy path

The reviewed difference is in `channel-session-harness.ts`: MAIN's `sessionOptions` returns ordinary session options without `hostRecords` or a notifier that appends Claude transcript rows. D's version also exports `optionsWithRecords`, which supplies both, and D's own suites use it. This fixture copies the entire MAIN harness byte-for-byte; it does not remove a line from D's helper or adapt MAIN's expectations. The preparer rejects a MAIN harness containing `hostRecords`, `writesRows`, or `claude-host-records`.

The channel server requires `transcriptSources`. MAIN's harness and the suites that build their own options supply it as `() => UNKNOWN_TRANSCRIPT_SOURCES`, from NEXT D's `@legion/contracts`. `packages/claude-envoy/tests/transcript-sources-harness.ts` is not in the overlay: at the MAIN pin only `transcript-sources.test.ts` and `transcript-sources-codex.test.ts` import it, and neither is one of the eleven suites. D's own `envoy-channel-handoff.test.ts` imports it, but the fixture replaces that file with MAIN's.

No D file remains in any of the overlaid helper directories. MAIN's suites import the real NEXT D `src/envoy-channel-server.ts` and other product files in their original repository layout. In particular, the harness imports production types and relay helpers from NEXT D; it does not copy those implementations from MAIN. Generated `run-named-tests.sh` first checks all recorded source bytes and rejects an altered harness or product file. Dependency symlinks must stay inside this fixture; a shared checkout's workspace packages cannot supply the tests or production code.

## Remote commands to execute later

Preparation writes, but does not execute:

```bash
bash OUTPUT/prepare-dependencies.sh
bash OUTPUT/run-named-tests.sh
```

Dependency preparation uses `bun install --frozen-lockfile --ignore-scripts` in the isolated NEXT D fixture. Ignoring lifecycle scripts prevents the root `postinstall` generator from changing the immutable source inputs. A missing runtime input fails; the runner does not generate it, copy it from the shared checkout, or substitute MAIN production code.

The test command runs from `OUTPUT/fixture/packages/claude-envoy`:

```bash
bun test --parallel=4 --timeout=60000 --preload @legion/test-fixtures/row-deadline \
  ./tests/channel-relay.test.ts \
  ./tests/channel-startup-flush.test.ts \
  ./tests/envelope-role-field.test.ts \
  ./tests/envoy-channel-consumer-stop.test.ts \
  ./tests/envoy-channel-deregistration.test.ts \
  ./tests/envoy-channel-handoff.test.ts \
  ./tests/envoy-channel-refused-topics.test.ts \
  ./tests/envoy-channel-relay-loss.test.ts \
  ./tests/envoy-role-claim.test.ts \
  ./tests/envoy-role-reassertion.test.ts \
  ./tests/envoy-channel-registry.test.ts
```

This follows MAIN's `packages/claude-envoy/package.json` `test:main` flags and row-deadline preload. MAIN's root `README.md:43` permits direct named Bun tests. The Bazel selections are wider: these files span `:bun_test`, `:bun_test_channel`, and `:bun_test_codex`; invoking those targets would run unnamed suites. No package-wide test command or Bazel build is generated here.

The generated commands use an empty inherited environment apart from `PATH`, with private HOME, TMPDIR, XDG config/state/cache directories and the Bun transpiler cache disabled. The runner requires the exact NEXT D `.bun-version` and a fixture-local dependency installation. Parent should preserve stdout, stderr, exit status, the manifest, and the immutable pins from the remote run. A source or dependency error is not a compatibility pass.

## Negative controls, not executed

1. **Harness contamination:** in a disposable prepared fixture, replace the MAIN harness with D's records-enabled helper. The runner must refuse the changed source hash before running any test. This checks that the provenance gate detects the reviewer's original masking mechanism.
2. **Behavioral sensitivity:** make a separate immutable negative-control candidate that omits the real product's shutdown deregistration call, then prepare the same unchanged MAIN overlay against it. Run only the same named command remotely. The deregistration suite must fail its unregister assertion. Keep this mutation out of the candidate and all shared sources; do not update assertions to make it pass.

These source regression suites answer the reviewer's “Claude stays as it is” request. They are not a substitute for the parent's real packed-host, real Relay, and persistence-gate runs required by the approved verification.

## Preparation status

The import closure and product boundary at this MAIN pin were read from Git objects, and match the lists in the script. The preparer and the launcher have not been run at this pin, and no suite result exists for NEXT D. The 112 passes of run 52562391000 are for product `efafa944` with main's tests at `0d96bd3e0125782a022e0cae9ad1ede678e35a84`, and do not carry to NEXT D. Parent owns execution and validation.
