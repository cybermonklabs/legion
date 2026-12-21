# The daemon's live-proof rig

The daemon's live proofs run on one rig: the whole daemon, as `localruntime_live_test.go` boots it, among the real parts production runs around it.
This note is how a proof uses the rig.
The rig is `rig_live_test.go`, `rig_nats_live_test.go` and `rig_runtime_live_test.go`, each behind the `e2e` build tag, with `rig_model_test.go` and `rig_notices_test.go`, which carry no tag, so their tests run in the package's ordinary `go test` and the tagged rig reads the same types.
Each file's header says what it holds.
`packages/daemon/internal/testenvoy` starts the listener, `scripts/e2e/lib/live-rig.sh` makes the run around a driver, and `scripts/e2e/live-rig-smoke.sh` runs the rig's own proof, `rig_smoke_live_test.go`, which drives each part the rig carries once.

## What the rig is

| Part | What runs | Where it is |
| --- | --- | --- |
| The daemon | `run`, the function `legion start` calls (`startDaemonLoggingFor`), with its own NATS user, the listener's bearer as its Envoy token, and the rig's runtime; its API port is one socket the rig holds for the whole run (`takeHeldSocket`, `heldSocketListen`), so a daemon the rig restarts serves where every pane was told | `r.boot`, `r.d`, `r.apiSocket` |
| Workers | the real `legion worker-shim` this checkout builds (`buildProofLegion`) around a real Oh My Pi, each launch a child process group of the driver, which the rig starts through `localRuntime` itself | `r.rt` (`localRuntime`) |
| PostgreSQL | the server `LEGION_TEST_PG_DSN` names, on a loopback host; the daemon runs on a clone of the package's migrated template there (`testDSN`) | `r.cfg.PostgresDSN`, `r.st` |
| NATS | the real `nats-server` that `scripts/e2e/lib/live-daemon-proof.sh` pins (`nats_version`), or the one `LEGION_E2E_NATS_BIN` names, with JetStream, at a loopback address of its own; its client and monitoring ports stay reserved for the whole run, including across outages | `r.nats` (`rigNATS`, `startRigNATS`) |
| The grants | a client that presents no credential is `members`, the `no_auth_user`, holding `core.SessionPermissions`; the listener holds `core.ListenerHostPermissions(legion-rig)` and Dispatch `core.DispatchPermissions(legion-rig)`, all three read at `testenvoy.PinnedGrantsRevision`; the daemon holds this head's `natsgrant.Daemon`; the rig's own reads go through a user of the harness's that holds every subject | `rigGrants`, `readRigGrants`, `scripts/e2e/lib/live-rig-grants.go` |
| `/connz` | the server's monitoring port, read with each connection's user | `r.nats.connections()`, `r.nats.userOf` |
| Envoy | by default, the listener release production pins (`testenvoy.PinnedRelease`), built from its commit as its image is built; the role retry proof and the first-message proofs instead run the checkout's listener, which creates none of the buckets it copies, so the rig first gives its server those buckets through Envoy's `fixturebuckets`, as a user of its own that no process under test is handed. Both use production's configured session age (`rigSessionAge`) and the listener's NATS user | `testenvoy.PinnedBinary`, `rigHeadListener`, `r.nats.provisionCopiedBuckets`, `testenvoy.Start`, `r.listener` |
| The listener's front | a reverse proxy every pane and the daemon reach the listener through, which can refuse one session's registrations | `r.front` (`rigFront`) |
| The worker stream | a relay on a unix socket of its own, which every shim dials, that carries each connection to the daemon's stream unchanged and records each frame the daemon sends the shim | `r.relay` (`rigRelay`) |
| Sessions and plugins | each pane an Oh My Pi with `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` packed from this checkout, or `LEGION_E2E_PLUGIN_ROOT`, in a profile of the run's own, which registers with the real listener and reaches NATS as `members` | `installProofPlugins`, `r.home`, `r.profile` |
| The model | the driver's scripted stand-in (`paneStandin`), or the model gateway the run names, whichever the run took (`rigModelFor`) | `r.choice`, `r.model`, `r.standin` |
| Dispatch | the stand-in the other live proofs use, which the daemon reads; where a proof asks, also a real scratch Dispatch that publishes its events on the rig's NATS as Dispatch's user, which every pane is told | `r.board`, `rigOptions.dispatch`, `r.scratch` |
| The run's mark | `LEGION_E2E_RUN`, the run's work directory, which `lib/live-rig.sh` exports; the panes are told it (`localRuntime.environment`), and the listener and the nats-server carry it from the driver | `rigRunEnv`, `marked_processes` |

## The inputs

`lib/live-rig.sh` reads these:

- `LEGION_TEST_PG_DSN`, required: the PostgreSQL the daemon migrates and runs on, on a loopback host, or the run is refused with exit 2 (`require_loopback_env`).
  In an issue pod it is the pod's own test PostgreSQL, never the database the file `OMP_SESSION_SQL_DSN_FILE` names, which is the live sessions database every pod shares.
  A proof that enables scratch Dispatch also needs [its database server's Dispatch extensions](../../../../scripts/e2e/docs/live-rig-smoke.md).

- `LEGION_OMP_PATH`, required: an executable Oh My Pi, which every pane runs.

- The model, optional.
  With neither `LEGION_E2E_MODEL_KEY_FILE` (a file that holds the key) nor `LEGION_E2E_MODEL_KEY_COMMAND` (an Oh My Pi `!command` that prints it) set, a proof that takes either model runs on the driver's stand-in, which needs no key and no base URL.
  With one set, it runs on the model gateway at `LEGION_E2E_MODEL_BASE_URL`, or at `ANTHROPIC_BASE_URL` where that is unset, and `LEGION_E2E_MODEL` names the model (`sessionsDefaultModel` when it is unset).
  In an issue pod the key is `LEGION_E2E_MODEL_KEY_FILE=/var/run/model-gateway-key/key` and the base URL is the pod's own `ANTHROPIC_BASE_URL`.

- `LEGION_E2E_NATS_BIN`, optional: the nats-server to run.
  Without it the run builds `nats_version` (`build_nats_server`) into a directory of its own.

- `LEGION_E2E_PLUGIN_ROOT`, optional: a checkout tree with its own `node_modules` from which `startRig` packs both plugins.
  A tree without that directory is refused, naming the variable.
  The rig notes the selected plugin tree.
  The daemon, head driver, Dispatch and default shim still come from `proofCheckoutRoot` (`LEGION_E2E_CHECKOUT_ROOT`); `LEGION_E2E_LEGION_BINARY` still supplies a prebuilt shim.
  A reconnect base run can set `r.rt.legion` from `LEGION_E2E_W4_BASE_LEGION` before admitting a claim without changing any other binary.
  `session-reconnect.sh` validates a supplied executable's Go package path, exact clean base revision and `vcs.modified=false`, then keeps D3's production-source comparison authoritative: matching sources still use the head shim.
  With no supplied base binary it preserves the conditional fallback build.
  Its `base.txt` records whether a supplied binary was selected or unnecessary.
  The [reconnect guide](../../../../scripts/e2e/docs/session-reconnect.md#reusing-built-artifacts) gives both executable producer commands.

- `LEGION_E2E_W4_CIPHER_BINARY`, optional, read by `newW4PodEnrollment` in reconnect `renewal-unanswered` cases: the real `packages/envoy/cmd/cipher` executable from the proof's head checkout in both base and head modes.
  The fixture checks executability and Go build information for `github.com/sjawhar/envoy/cmd/cipher`, the actual proof checkout's `HEAD` and `vcs.modified=false`, and logs the selected path and revision before admitting the claim.
  A bad supplied executable fails before a model turn and is never replaced with a build.
  With no input the fixture builds the checkout's real Cipher as before; other ends do not read it.

- `LIVE_RIG_TEST_TIMEOUT`, optional: the driver's `-test.timeout`, 90 minutes when unset.

- The evidence directory, which the entry script reads from a variable of its own (`LIVE_RIG_SMOKE_EVIDENCE_DIR` for the smoke), optional: a fresh directory under `TMPDIR` when it is unset.

- `LEGION_E2E_RIG_LEAVE_OUT`, which a negative control sets (below): `listener`, or empty, which runs every part.

The run hands the driver these, and the driver skips its test, naming the variable and the script, only where `LEGION_OMP_PATH`, `LEGION_E2E_ENVOY_LISTENER` or `LEGION_E2E_RIG_GRANTS` is unset, which is a driver run outside its script.
Every other input it cannot use fails the test with the reason.

| Variable | Is | The driver |
| --- | --- | --- |
| `LEGION_E2E_ENVOY_LISTENER` (`testenvoy.PinnedListenerEnv`) | the listener `pinned-listener` built | by default, refuses a binary `testenvoy.CheckPinned` refuses; the head-listener proof builds and verifies its own instead |
| `LEGION_E2E_ENVOY_FIXTUREBUCKETS` (`testenvoy.PinnedFixtureBucketsEnv`) | the optional provisioner from the pinned listener's tree | checks its package, revision and clean-tree bit, then provisions the rig's NATS before starting the listener; unset for older pins that create their own buckets |
| `LEGION_E2E_RIG_GRANTS` (`rigGrantsEnv`) | `grants.json` in the evidence | refuses, naming the file and the variable, a file it cannot read or decode, one read at another tree than `testenvoy.PinnedGrantsRevision`, one that names no machine, and one that gives a user no publish or no subscribe entry (`readRigGrants`) |
| `LEGION_E2E_NATS_BIN` (`rigNATSBinEnv`) | the nats-server | refuses an unset one and one that is no executable |
| `LEGION_E2E_RIG_MODEL` (`rigModelEnv`) | `standin` or `gateway`, the model the run took | refuses an unset or unknown value, and one the proof does not take (`rigModelFor`) |
| `LEGION_E2E_RIG_LEAVE_OUT` (`rigLeaveOutEnv`) | the part a control leaves out | refuses any value but `listener` and the empty one |
| `LEGION_E2E_DAEMON_LOG` | `daemon.log` in the evidence | writes the daemon's log there, and beside it the nats-server's log, each pane's log and what a step keeps |
| `LEGION_E2E_RUN` (`rigRunEnv`) | the run's mark | tells every pane it |
| `TMPDIR` | the run's work directory | keeps its temporary directories there |

An entry script whose proof starts a scratch Dispatch also exports `LEGION_E2E_REPO_ROOT`, the checkout testbuild builds that Dispatch from, since the driver runs from a directory where testbuild finds no checkout of its own. These live proofs run outside Bazel. Configured Bazel tests use binaries built from their own tree and refuse `LEGION_E2E_REPO_ROOT` and `LEGION_E2E_PREBUILT_ENVOY` overrides.
The server runs in that checkout and serves its web files unless an explicit `scratchDispatchOptions.root` selects another; without either root input, it uses four directories above the working directory.
An explicit `scratchDispatchOptions.binary`, an archived checkout's server, uses an empty private database and migrates it on its first start.
Without one, testbuild builds the server, or takes the one `LEGION_E2E_PREBUILT_ENVOY` names, and the server uses a private clone of the database this process's first boot migrated.

In an issue pod a run starts from a clone of the head under `$TMPDIR`, never from the shared workspace, whose files the issue's other roles change:

```sh
d=$(mktemp -d "$TMPDIR/rig.XXXXXX") && git clone -q "$LEGION_WORKSPACE" "$d/legion" && git -C "$d/legion" checkout -q --detach <head>
cd "$d/legion" && bun install --frozen-lockfile
LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" LEGION_OMP_PATH="$LEGION_OMP_PATH" bash scripts/e2e/live-rig-smoke.sh
```

## How a proof runs

A proof's entry script sets `set -euo pipefail` and `root`, the checkout, sources `lib/live-rig.sh`, and calls `live_rig_proof` as its last command:

```sh
. "$root/scripts/e2e/lib/live-rig.sh"     # sourced, never run
live_rig_proof LABEL SLUG PATTERN EVIDENCE [EXPECT [MODEL]]
```

`scripts/e2e/live-rig-smoke.sh` is the one to copy.
The role retry proof uses the same library without a separate entry script.
From the checkout, with the inputs above set:

```sh
bash -c 'set -euo pipefail; root=$PWD; export LEGION_E2E_REPO_ROOT="$root"; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "live role retry" live-role-retry "^TestRoleClaimSurvivesLostAnswers$" "" pass standin'
```

`PATTERN` is the driver's `-test.run`, `EXPECT` is `pass` (the default) or `fail`, and `MODEL` is `standin`, `gateway` or `either` (the default).
Each check prints `== <check>`, what it observed and `ok <check> (<s>s)`, and the first that fails prints `FAIL <check>: <why>` and ends the run, with exit 2 for an input of the caller's and exit 1 for every other failure.
A failed `proof` is the one exception: it is printed, `teardown` still runs, and the run then exits 1.
The last line is `LABEL e2e: PASS in <n>s (evidence: <dir>)`, or `LABEL e2e: FAIL at <check> after <n>s (evidence: <dir>)`.

| Check | What it holds |
| :--- | :--- |
| `prerequisites` | `go`, `git`, `bun`, `awk` and `python3` on PATH; `LEGION_TEST_PG_DSN` on a loopback host; the checkout's `node_modules`, which the driver packs the two plugins through; an executable `LEGION_OMP_PATH`; the model `MODEL` and the inputs give (`live_rig_model`); and a nats-server, named or built |
| `pinned-listener` | both pins, read from `testenvoy`'s `pinned.go`; each commit fetched into a git repository of the run's own and checked out detached there; the listener built as its image's Dockerfile builds it (`testenvoy.PinnedBuild`), after `bun run gen:go` left its tracked files as they were, and its build information naming `PinnedRevision` and an unmodified tree (`vcs.revision`, `vcs.modified`), as `testenvoy.CheckPinned` holds the driver's listener to; and `lib/live-rig-grants.go` run in the grants tree's `packages/envoy/infra`, whose answer the evidence keeps as `grants.json` |
| `driver` | the daemon package's `-tags e2e` test binary (`build_daemon_driver`) |
| `proof` | the driver, with `-test.run PATTERN` and an environment that holds none of the caller's own Envoy, Dispatch, NATS or Oh My Pi session variables; it fails when the pattern matched no test or the test skipped, and, with `EXPECT` `pass`, when the driver exited non-zero or printed no `--- PASS` line for the test |
| `teardown` | after the driver exits, whatever its status, no process of the run is left (below) |

`MODEL` is the model the proof's panes take their turns from, and `live_rig_model` decides the run's from it:

- `standin`: the driver's scripted stand-in, which needs no key and no base URL.
  A run that names a key is refused with exit 2, since nothing would read it.

- `gateway`: the model gateway.
  A run that names no base URL or no key is refused with exit 2.

- `either`: the gateway when the run names a key, and the stand-in when it names none.

The run names its choice to the driver in `LEGION_E2E_RIG_MODEL`, unsets the key variables for a stand-in run, and writes `model.txt` to the evidence: the model, and on the gateway its base URL, its model id and whether its key came from a file or a command, never the key.
The driver holds that choice to the proof's own `rigOptions.model` (`rigModelFor`): `rigModelStandin` for a proof whose claims must each do what it scripts, `rigModelGateway` for one that needs a real model's turns, and `rigModelEither` for one that passes on either.
So the entry script's `MODEL` and the proof's `rigOptions.model` name the same model, and no run passes on a model it did not mean.
A gateway run's profile names the key as an Oh My Pi command, `!cat <file>` or the command given, which Oh My Pi runs at each call: the key is written into no file of the run, and a key file its volume refreshes is read afresh.

The evidence directory, `EVIDENCE` or a fresh `legion-e2e-SLUG-evidence.*` under `TMPDIR`, is kept and printed.
It holds:

- `transcript.log`, the run's own output, and `proof.log`, the driver's;

- `model.txt`;

- `listener.txt`: both pins, the pinned image, where each commit was fetched from (`checkout`, or the public repository) and the binary's build information;

- `listener-build.log`, every fetch and build of `pinned-listener`;

- `fixturebuckets-build-info.txt` and `fixturebuckets.log`, when the pinned tree supplies the bucket provisioner;

- `grants.json`;

- `daemon.log`, `nats.log` and `panes/`, one log for each pane's launch, which the driver writes;

- what a step keeps beside them, such as the smoke's `stored-role-message.json`.

The work directory, `legion-e2e-SLUG.<pid>.*` under `TMPDIR`, holds the run's own git repository, the two pinned trees, the listener, the driver and the driver's own `TMPDIR`, and is removed on any exit.
Nothing of the run writes to the checkout's git: a pinned commit the checkout's git holds is fetched from it by its path, a fetch that only reads it, and any other from the public repository with no credential.

A proof whose script is a row of `.github/e2e-scripts.json`'s `hosted` list also runs on a GitHub-hosted runner (`gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=<script>`).
That runner takes no secret, so the run there names no key: a `standin` or `either` proof runs on the stand-in, and a `gateway` proof is refused at `prerequisites`.
Its checkout is one commit deep, so `pinned-listener` fetches both pinned commits from the public repository, and `listener.txt` says so.

## Starting the rig in Go

```go
func TestTheClaimIsReadyOnTheRigLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	r := startRig(t, rigOptions{script: "scripts/e2e/<proof>.sh", model: rigModelEither})
	key := r.cfg.Project + "-1"
	token := r.token(key, claim.RoleImplementer)
	r.seed(rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer,
		task: "Reply with the one word READY and nothing else. Call no tool."})
	r.boot()
	r.step("the-claim-is-ready", func() {
		r.awaitReady(token)
		if held := r.claim(token); held.Session == "" {
			r.fails("session", "%s is ready with no session", token)
		}
	})
}
```

`startRig` calls `fixtureenv.Live(t)` first, then builds and starts everything but the daemon: the nats-server, the listener, the front, the store, the scratch Dispatch where `rigOptions.dispatch` asks for one, this checkout's `legion`, the profile with its model, the relay and the runtime.
The role retry proof sets `rigOptions.headListener`; its build must name the checkout's commit and `vcs.modified=false`.
The reconnect proof leaves `headListener` false and always takes the pinned listener, including in base-plugin and base-shim runs.
`seed` records issues as the daemon holds them at its boot: each a root in its phase, holding its tree's admission slot with its lifecycle open, its worker's claim mid-launch, and the task the phase's start left pending on the claim, which the pane the boot launches again is sent once it reports ready.
A proof sets what else its daemon boots with on `r.cfg` before `boot`, as the smoke sets `r.cfg.ControllerLaunch` to `config.ControllerLaunchDaemon` and `r.cfg.ControllerWakeInterval` to 30 seconds, so the daemon launches the project's controller through the rig's runtime.
`boot` starts the daemon on the top-level test, so a daemon a step restarts outlives that step, and a boot that fails, with a daemon that exits before it serves or does not answer `/healthz`, fails the test that is running at the assertion `daemon-boot`: inside a step, that step alone (`startDaemonLoggingFor`).
`step(name, body)` runs one step as a subtest of its own, between its `== name` and `ok name (<s>s)` lines, and a step that fails does not stop the next.
A step that fails prints `FAIL name at <assertion> (<s>s)`, naming the assertion `fails` gave, or `FAIL name at none of its named assertions (a wait or a read of its own) (<s>s)` where a read of the rig's, the runtime's, the daemon's or the nats-server's failed it (`step` in `rig_live_test.go` prints that text).
While a step runs, the rig's reads fail that step rather than the whole run.
`fails(assertion, format, args...)` ends the running step at the assertion it names, which a negative control reads back.

A server a proof puts between the panes and a part they call, such as a proxy in front of the daemon (`r.rt.daemonURL`), closes in a cleanup the proof gives `r.cleanupAfterPanes`, never in its own `t.Cleanup`.
`startRig` registers the runtime's cleanup, which stops every pane, before the proof registers any of its own, so a cleanup of the proof's runs while the panes still run, and `httptest.Server.Close` waits for every request it serves.
A pane's request that nothing answers, one the proxy holds or one it forwards to the daemon's API socket after the daemon stopped (the rig holds that socket for the whole run), then holds the teardown until Oh My Pi gives up on it.
`cleanupAfterPanes`'s cleanups run once the runtime's cleanup has stopped every pane, last added first.

The reads a step makes:

- `liveAgentProof`'s: `claim`, `awaitReady`, `await`, `awaitLog`, `awaitLogFrom`, `logs`, `legionClaims`, and the daemon's own log as records (`r.daemon`);

- the rig's: `heldClaim`, a claim as the operator's listing shows it, and false while the daemon holds none of it; `sessionRow` and `lastSeen`, the listener's own session list (`GET /v1/sessions?include=unresponsive`); `roleHolder`, the live holder of a role (`GET /v1/roles/<token>`); `storedFor`, every message the listener's stream holds on a session's agent subjects; `noticesFor` and `roleNotices` (below); `conn`; `markedProcesses`, the teardown's own read; and `clockAt`, a moment as a note prints it.

## The pins and how they move

`packages/daemon/internal/testenvoy/pinned.go` holds two pins:

- the listener release the deployment configuration pins: `PinnedImage`, `PinnedRevision`, the commit that image was built from, and `PinnedRelease`, the release tag at that commit;

- the envoy-infra release whose NATS grants production's users hold: `PinnedGrantsRelease` and its commit, `PinnedGrantsRevision`.
  It is not the listener's commit: the deployment repository renders the hub's users with the envoy-infra package it pins, which moves apart from the listener's image.

The configured listener pin can lead the latest successful apply, so it does not establish the deployed release.
The rig builds `fixturebuckets` from the pinned listener's tree when the command exists and provisions NATS before starting the listener.
The provisioner alone receives a harness user that can create the buckets; the listener keeps its production grants.
NATS restarts on the same file store, preserving those buckets.
An older pinned tree with no provisioner starts unchanged: those listener releases create their own buckets.

The reads that give them, which `pinned.go` names beside each, and the read of the session age that moves with them:

1. `envoyImage` in the deployment repository's `envoy-cluster/Pulumi.prod.yaml` is `PinnedImage`.

2. `gh api --paginate "/orgs/cybermonklabs/packages/container/legion%2Fenvoy/versions?per_page=100"` lists that digest with the commit it was built from among its tags: `PinnedRevision`.

3. `gh api repos/cybermonklabs/legion/git/ref/tags/<release>` answers `PinnedRelease` with `PinnedRevision`.

4. The `envoy-infra:` line of the deployment repository's `envoy-cluster/Pulumi.yaml` names `envoy-infra@<version>`, whose tag `envoy-infra-v<version>` is `PinnedGrantsRelease`, and `gh api repos/cybermonklabs/legion/git/ref/tags/<that tag>` answers it with `PinnedGrantsRevision`.

5. Read the session-age setting again whenever the pins move.
   Set `rigSessionAge` (`rig_live_test.go`) to the `ENVOY_SESSION_MAX_AGE` that production's listener uses.
   The current fixture's declaration is in the deployment repository's `envoy-cluster/listener.go`.
   If the deployment declares it elsewhere, read that declaration.
   If no setting exists, read `session_max_age` from the running listener's `/healthz`.
   This value is the session bucket's actual age.
   Do not use `session.BucketMaxAge` at `PinnedRevision` alone.
   A session bucket that already exists keeps its age until the setting changes it.

A proof on the rig makes these reads again before its checks run, and moves `pinned.go` and `rigSessionAge` in a pull request of its own where production moved.
Nothing else names a pin: `lib/live-rig.sh` reads each from its line of `pinned.go` (`live_rig_pin`) and refuses a revision that is not a full commit.
`rigSessionAge`, 2 hours, is the `ENVOY_SESSION_MAX_AGE` the deployment repository sets on production's listener, which is also `session.BucketMaxAge` at `PinnedRevision`, and the smoke's first step holds the listener to it.
The smoke prints both pins, in `listener.txt` and in its first step's note, and reads no file of the deployment repository, since a hosted row holds no credential for that private repository.

## The seams the rig carries

The rig carries each seam that two or more of the proofs on it use, and a step of the smoke runs each one, but for the listener's `Stop(t)`, which no step runs (below).
The smoke's steps, in order:

1. `the-listener-is-the-pinned-release-with-productions-session-age`

2. `the-session-registers-and-holds-its-role`

3. `each-part-is-on-nats-as-its-own-user`

4. `the-daemon-reads-the-claim-ready-through-the-real-shim`

5. `a-role-message-reaches-the-transcript-once`

6. `the-scratch-dispatch-publishes-on-the-rigs-nats`

7. `the-daemon-restarts-on-its-port-and-the-shim-binds-again`

8. `the-front-blocks-and-lets-through-a-sessions-registrations`

9. `the-controller-runs-in-its-own-window-and-holds-its-role`

10. `the-teardown-reader-names-the-rigs-processes`

11. `a-killed-process-group-leaves-no-process`

12. `the-nats-server-restarts-on-its-reserved-ports-and-store`

| Seam | Call | Steps |
| --- | --- | --- |
| The pinned listener's build check | `testenvoy.PinnedBinary(t)`, which `startRig` calls, and `testenvoy.CheckPinned(path)`, which step 1 calls again, each reading the binary's Go build information against `PinnedRevision`; beside them the pins `PinnedImage`, `PinnedRelease`, `PinnedGrantsRevision`, `PinnedGrantsRelease` and `PinnedListenerEnv`, and `PinnedBuild`, which states the build `lib/live-rig.sh` runs and which no code reads | 1 |
| The listener | `testenvoy.Start(t, binary, natsURL, testenvoy.Options{MachineID, NATSSeedFile, SessionAge})`; `r.listener.BaseURL()`, `Token()` and `TokenFile(t)`, which steps 1 and 2 read; `Output()`, which `listener_test.go` reads; and `Stop(t)`, which no step runs: the rig carries it for the checks after this piece | 1, 2 |
| The nats-server with production's grants | `readRigGrants`, `startRigNATS`; `r.nats.connections()`, `r.nats.userOf(c)`, `r.nats.storedOn(subject)`, where a wildcard subject reads every subject it matches | 1, 3, 5, 6, 9; the grants control |
| NATS stopped and started again | `r.nats.stop()`, `r.nats.start()`: the same host, client and monitoring ports, store and harness connection; `testenvoy.ReservePort(t)` keeps both ports bound, non-listening, with `SO_REUSEADDR` until cleanup | 12, whose `ports-held-while-down` assertion refuses plain binds of both ports; `TestTheRigsNATSOutageHoldsItsClientPortAndStartsAgainLive` repeats three outages and reads stored data afterwards |
| The listener restarted after an exit | `r.listener.RestartOnExit(delay)` restarts the binary supplied to `Start`, on the same reserved address and environment; `Restarts()` snapshots `Exited`, `Started`, `Healthy`, `State` and `Err`; `Stop(t)` ends supervision too | `TestAListenerThatExitsIsStartedAgainOnItsAddress`; the reconnect proof's NATS outage |
| Per-claim shim flags | `localRuntime.shimArgs func(claim.Token) []string`, inserted before the shim's `--` in `agentCommand`; nil leaves other launches unchanged | the reconnect unanswered-renewal runs, through the real shim |
| Requests left unanswered | `r.front.hold()`, `answer()`, `hangNext(session, d)`, `arrivals(session)`; each arrival carries `at`, `session`, `path`, `hung`, `ended`, `status` and `outcome`; `closeUnanswered` closes a held, hung or blocked request with no HTTP answer | `TestTheRigFrontRecordsHeldRequestsAndTheirAnswers`, `TestTheRigFrontHangsOnlyTheNextHeartbeat`, `TestTheRigFrontClosesItsUnansweredRequestsAtCleanup`; the reconnect listener-outage and hung-heartbeat runs |
| Plugin heartbeat stop | `localRuntime.claimEnvironment` sets `ENVOY_HEARTBEAT_STOP_AFTER_MS` for the selected claim; only its original host heartbeat stops, and the watchdog keeps its default window | the reconnect stopped-heartbeat runs |
| The rig, its seed and its model | `startRig(t, rigOptions{script, model, dispatch})`, `r.seed`, `r.token`, `r.boot`, `r.step`, `r.fails`, `clockAt`; `r.listenerHealth()` | every step |
| A daemon restarted on its own port | `r.restartDaemon()`, which answers when the old daemon stopped and when the new one served; the panes, the runtime and the relay stay | 7 |
| The daemon's own connection to a shim | `conn, ok := r.conn(token)`, then `conn.GetState(ctx)` | 7 |
| A role's notices | `r.noticesFor(session, kind)`, every notice of kind the listener stored for one session, each stored message read with `noticeIn` and kept with the notice (`data`), which step 9 reads for the controller's session; and `r.roleNotices(token, kind)`, the same read for the live holder of token's role, which fails the step where the listener names no live holder of the role, so no check reads an absence from a role nobody held; `TestNoticeInFindsTheDaemonsNoticeInTheListenersStoredMessage` (`rig_notices_test.go`, untagged) holds `noticeIn` to `testdata/rig/stored-role-message.json`, the message the pinned listener stored for the holder in a run's step 5, formatted, in which it finds the kind, the claim and the reason the step published, and no notice once the payload's `kind` is deleted; the listener stores a role's message on the holder's `notifications.agent.<session>` alone, so that one message is every form it stores | 5, 9 |
| A scratch Dispatch | `rigOptions{dispatch: true}` starts `r.scratch`; `createScratchDispatchIssue(r.t, r.scratch.base)` | 3, 6 |
| The runtime | `r.rt.current(token)`, a claim's latest launch: the pane `localRuntime` started (`*localPane`), with its `spec`, `pid`, `cmd`, `locator` and `running()`; every secret of a spec beside its boot token written as a launch file (`rigSecretFiles`, which `startRig` sets as `localRuntime.secretFiles`); a state home of each claim's own, and the end of what a generation left under it (`rigRoleStateHome`, which `startRig` sets as `localRuntime.stateHome`, and `endRoleProcesses`) | 4, 7, 9, 10, 11; the teardown check |
| The controller's launch | `r.cfg.ControllerLaunch = config.ControllerLaunchDaemon` before `r.boot()`: `localRuntime`'s launch runs the controller in window `controller`, from `<state>/controller` | 9 |
| A process group killed | `killGroup(pid)` | 11 |
| The worker-stream relay | `r.relay.connsOf(bootToken)`, each connection with `firstFrame(typ)`, `opened`, `helloAt`, `ackAt` and `label()`, named by the launch that minted its boot token (`r.rt.bootTokenOf`, which `startRig` sets as the relay's `resolve`) | 4, 7 |
| The listener's front | `r.front.blockRegistrations(session)`, `unblock(session)`, `refusals(session)`; `r.lastSeen(session)` | 2, 8 |

Conditional `/v1/roles/set-if-holder` claims are recorded at the front but are not heartbeat registrations and do not consume `hangNext`.
The front keeps `resetRoleClaim`, `resetCount` and `conditionalClaims` for the role-retry proof.
An arrival is visible before any hold; `ended` stays zero until completion, and `status` zero means no HTTP answer.
Cleanup closes unanswered requests before stopping the front.

## The seams a later piece adds

Each seam below is used by the checks of one piece alone, so that piece adds it.
Every seam of a launch among them goes on `localRuntime.launch`, the one launch the rig runs and each later piece extends, as an optional field of `localRuntime` that leaves the launch as it is where a proof does not set it, as `secretFiles`, `stateHome` and `claimEnvironment` do.
A seam of the daemon's boot goes on `rigOptions`, as an optional field that leaves every other proof's boot as it is, as `supervising` does.

| Seam | The piece that adds it |
| --- | --- |
| A reusable entry-script check that builds the checkout's listener for proofs other than the role retry proof | dispatch://INFRA-6995 |
| The listener's other two session windows (its live window and its gone horizon), an environment of the caller's for the listener, and the read of the shape of its session list | dispatch://INFRA-6998 |
| A controller registered with the daemon with no process, as `legion controller start` registers one | dispatch://INFRA-6996 |
| An environment of a proof's own for each launch | none: `localRuntime.claimEnvironment` is that hook already |
| Each worker's session kept as rows of a database of the run's own, and a session that holds no claim | dispatch://INFRA-6995 |
| A process reported gone while it runs, a shim started with a boot token the proof names, and the record of every probe of a process by the daemon | dispatch://INFRA-6996 |
| The relay's shim that reads the daemon's stop frame and drops it, its hold and release of a shim's redial, its cut of a connection at both ends, and the list of the frame types the daemon sent a shim | dispatch://INFRA-6996 |
| The relay's hold of the daemon's prompts to a claim's shims | dispatch://INFRA-6995 |
| The supervisor each boot builds, with the function that applies a fact, handed to a proof that posts an event to a claim's machine as the daemon's own passes post one: `rigOptions.supervising`, of `overrides.supervising`'s own type, which `r.overrides()` sets as `overrides.supervising` | `message_refused_live_test.go`, the driver of `scripts/e2e/message-refused-rig.sh` |
| A claim of a second role on a seeded issue, admitted mid-launch with its prompt written as `seed` admits its own worker's: `r.admitLaunching(issue, role)`, which `seed` calls too | `message_refused_live_test.go` |
| The front's record of every publish and the real listener's answer to it: a pass-through `http.RoundTripper` (`rigPublishes`) the proof sets as `r.front.proxy.Transport` before `boot`, since no request reaches the front before the boot | `message_refused_live_test.go` |
| The daemon's log with each record's level: a JSON handler beside the rig's recording log (`slog.NewMultiHandler` over `r.daemon.inner`), which the proof sets as `r.daemon` before `boot` | `message_refused_live_test.go` |

## The controls

`scripts/e2e/live-rig-smoke.sh` takes two negative controls, each a run that must fail where the part it leaves out is read:

- `--leave-out listener` sets `LEGION_E2E_RIG_LEAVE_OUT=listener`.
  `startRig` starts no listener, notes that, and points the front and the rig's own reads of the listener at a socket it holds and never accepts on, so every call through the front runs out its own deadline with no answer.
  The run fails at step 1, printing `FAIL the-listener-is-the-pinned-release-with-productions-session-age at listener-health`, and at step 2, printing `FAIL the-session-registers-and-holds-its-role at registration` with the session or the claim it waited for, and every step after them still runs.

- `--leave-out grants` sets `live_rig_render_grants=no`.
  `pinned-listener` removes any `grants.json` an earlier run left in the evidence directory before the build, as every run does, writes none, and the run names its path to the driver in `LEGION_E2E_RIG_GRANTS` all the same.
  The run fails in `proof` before any step: `readRigGrants` fails the test with a line that names the grants file, which cannot be read, and `LEGION_E2E_RIG_GRANTS`.

The grants control's last line is `live rig smoke e2e: FAIL at proof after <n>s (evidence: <dir>)`.
The listener control's is the same once the driver ends of itself, after every later step has run, each to its own end: some fail at their bound, some fail or pass at once.
Where `LIVE_RIG_TEST_TIMEOUT` cuts the driver short, the run ends `live rig smoke e2e: FAIL at teardown after <n>s (evidence: <dir>)` when processes the driver left are still running 10 s after it exited (a driver that `-test.timeout` ends runs none of its cleanups), which the teardown names and ends.
With none left, it ends `live rig smoke e2e: FAIL at proof after <n>s (evidence: <dir>)`.

## The teardown

Every process of a run carries its mark.
`lib/live-rig.sh` exports `LEGION_E2E_RUN`, its work directory, once its transcript runs and before it starts anything else (`run_marks`, `scripts/e2e/lib/process-tree.sh`), so the driver carries it, the nats-server inherits it, testenvoy passes it on to the listener, whose environment it builds from nothing, and every pane is told it through `localRuntime.environment`.
Once a pane's process group has ended, the rig ends what that generation left under the claim's state home (`endRoleProcesses`), Oh My Pi's worker-daemon broker among it, which a kill of the group does not reach, as the end of a generation's PID namespace does in a pod.
After the driver exits, whatever its status, the `teardown` check reads the run's processes by their mark (`marked_processes`), waiting up to 10 seconds for one the driver's cleanup has just signalled.
One still there fails the check, each named (`proc_describe`), and is ended (`stop_marked_processes`).
The run's EXIT trap ends every process of the run still alive the same way before it removes the work directory, so a run a signal ended leaves none either.
Both sweeps run with SIGHUP ignored, for the reason `live_rig_cleanup`'s comment in `scripts/e2e/lib/live-rig.sh` gives.

Step 10, `the-teardown-reader-names-the-rigs-processes`, is the teardown's positive read: run through bash from the driver, `marked_processes` names the listener, the nats-server, and each pane's shim and its Oh My Pi, each found apart from that read, so the teardown's read that no process is left is not blind.
Step 11, `a-killed-process-group-leaves-no-process`, ends the process group of the implementer's current launch with `killGroup` and reads that within 10 seconds `marked_processes` names neither its shim nor its Oh My Pi, each held to its pid and start time.
It reads nothing of how the daemon answers the death: each piece proves that for itself.

## The Sandbox checker-wait proof

`idleWakeRig` is the ordinary Go test rig for pod release, rather than the tagged local-runtime rig above.
It runs the real daemon, Envoy listener, JetStream, Sandbox runtime and launchers against isolated PostgreSQL and a Kubernetes API stand-in.
Its recording role processes receive actual relay payloads.
`TestAWaitingProductionCheckerReceivesMessagesAndReleasesItsPod` adds real scratch Dispatch comment routing to that stack.

```sh
go -C packages/daemon test -count=1 -v -timeout 30m ./internal/daemon \
  -run '^TestAWaitingProductionCheckerReceivesMessagesAndReleasesItsPod$'
go -C packages/daemon test -count=1 -v -timeout 15m ./internal/daemon \
  -run '^TestAWaitingCheckerKeepsUnpushedWorkAndAnotherActiveRolesPod$'
go -C packages/daemon test -count=1 -v -timeout 10m ./internal/daemon \
  -run '^(TestAnOpenCheckWakesOnlyItsWaitingClaimWithoutBypassingIndependentHolds|TestACheckerWakeQueuedBeforeAStopOrAFailureLeavesTheClaimAsItEnded)$'
```

Set `LEGION_TEST_PG_DSN` to an isolated test server.
Without Docker, also set `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` to a dedicated JetStream server.
Keep build output and caches under `TMPDIR`.
Run only one test command at a time.
A run longer than three minutes belongs in an external build Job, not an issue pod.
CI runs these tests in `//packages/daemon/internal/daemon:daemon_test`, under the race detector, in the `test-x86_64` legs of `.github/workflows/ci.yaml`.
A merge group, a train and the daily run each run it: it reads the job's Postgres, so it is `external` and never answered from the cache.
A pull request leaves it out, as its timeout is eternal and it is `external`.

The receiver trace must contain each distinct role-topic, direct-session and Dispatch-comment payload before and after release.
Every resumed launch must name the retained session file in its actual `--resume` argument.
The release trace must show stopped launcher processes and absence of both pod and Sandbox.
The check's saved identity and schedule must remain unchanged by every message.
Two checks of one role come due together while that role holds the turn of the first look it is sent: the other look waits as the claim's stored task, neither prompted nor delivered, and a message in that turn changes neither look's ownership.
The role process records worker-stream prompt arrivals independently of its serial turn handler, before it acknowledges them, along with the delivery whose turn was running at each read.
The queued look must have no wire arrival before the held turn ends and no arrival marked with another running turn, even if its send has not yet been acknowledged or persisted.
Once the held turn ends, each look's fresh id reaches the role in exactly one prompt after the ones it held before, and both confirmed turns must finish and retire their tasks before the competing-look stage returns.
Every other named look, and each last look at its bound, must reach the role in one prompt counted from a baseline taken before its timer was brought due, under a nonempty id of its own.
The schedule stage advances the workflow and supervision clocks, while the outbox still reads wall time.
It brings each named timer and newly queued immediate effect due through `next_at`, leaving timer payloads, saved check times, retry backoffs and live leases unchanged.
A message must leave the issue's phase, status, generation and exact linger deadline as they were stored before it.
The safety case keeps an active role's pod and an unpushed workspace until those conditions clear.
In a done issue and a lingering tree, where only the open check makes the pod the release's, it also keeps the pod for the operator's or the controller's suspension of another role, until that holder resumes the role.
The fence cases preserve independent holds, failed or retired claims, other roles and closed checks.
A checker's wake queued while its claim was `released` and run after the claim failed or was stopped, a wake a pause held among them, leaves the claim's state, budgets, failed launches, session and last start as that end left them.
An independent hold may keep the pod.
A release that retains an otherwise idle checker pod, or relabels its claim without teardown, fails the process, pod or Sandbox assertion.
A message that changes a check, or a scheduled look that is dropped, fails the saved-record or receiver assertion.
The tagged `scripts/e2e/production-check-look-id.sh` proof remains the separate check of report identity and ended-task retirement.

`TestAWaitingCheckerPreservesIndependentHoldsOnTheRealDaemon` also drives operator and controller suspensions, real failed launches, retirement, closed-check cleanup, another done-role, two new runs, an independent retro and project pause on the Sandbox rig.
It captures the real listener's wake report and waits for the daemon to commit it before inspecting blocked starts.
A retirement sends no clean stop of its session, so the listener would forward a message to the retired session as a live holder and report no wake; the retired and closed-check cases free that stale role claim through the listener's forced release first.
In the `running-again` case, the new run's checker may still hold its role live, and then the listener's 200 delivery, with no wake, ends the message's effects before its receipt is read.
The `retro` and `running-again` cases first message the role on its topic and its session while it holds the turn of the retro's task, or of a task of the new run: each payload reaches the saved session, and the claim's stored task, the look and the retro its turns serve, and its turn stay as they were.
The `running-again-open-look` case starts the new run while look 1 is still open.
The new run's idle pod must still go through ordinary idle release: its launchers stop and its pod and Sandbox go.
The earlier look's record and the new run's phase, status and generation must stay unchanged.
The pause case enables wake pacing before boot, because a daemon with pacing disabled cannot pause its project.
It then stops the released checker while the pause holds the message's wake, and resumes the project: the held row runs and finishes without acting, so the stop stands on the same session, no pod starts and no process takes the message.
The protected-pod observer reads durable hold rows independently of the protected claim's credential, so an erroneous retirement cannot hide pod loss behind an authentication failure.
It counts only a running streak of the one reason its stage names, and only the passes counted after the stage began.

```sh
go -C packages/daemon test -count=1 -v -timeout 30m ./internal/daemon \
  -run '^TestAWaitingCheckerPreservesIndependentHoldsOnTheRealDaemon$'
go -C packages/daemon test -count=1 -v -timeout 30m ./internal/daemon \
  -run '^TestAWaitingCheckerPreservesIndependentHoldsOnTheRealDaemon$/^running-again-open-look$'
```
