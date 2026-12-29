# The Dispatch browser suite

In this file, "this package" is `packages/dispatch`, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## Checking planted faults

From `packages/dispatch`, run `bun e2e/tools/planted-fault.ts --patch <file> --expect <json>`.
The command applies the patch without fuzz in a scratch worktree and runs the Bazel targets named
in `--expect`. It fails if an expected row passes or fails with a different assertion.

## End-to-end tests

`bun run e2e` builds `@legion/contracts` and the SPA and drives Playwright
against the real Go Dispatch
server and Postgres. Playwright starts the harness itself: `e2e/global-setup.ts`,
its `globalSetup`, starts one stack per worker (`e2e/harness-pool.ts`:
the fakes, then `e2e/run-server.sh`, then the
plain-HTTP proxy) unless `PLAYWRIGHT_BASE_URL` selects a deployed server, and
`e2e/global-teardown.ts` stops them.

`bun run e2e` and the other local e2e scripts run `build:contracts` first.
Before running Playwright directly, run `bun run build:contracts` once.

`CODEX_BROWSER_HOST_FRAMES`, the absolute path of the evidence a run of `packages/claude-envoy/tests/codex-conversation-kinds.test.ts` wrote with `CODEX_KIND_FRAME_EVIDENCE` (`packages/claude-envoy/README.md`, "Codex conversation frames"), runs the row of `e2e/agent-codex-kinds.e2e.ts` on that host's own frames instead of the committed ones.

Run the local harness with its isolated database available:

```bash
cd packages/dispatch
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  bun run e2e
```

One spec is `bun run e2e -- e2e/claim.e2e.ts --project=chromium`, which builds the contracts and
the SPA first, or the Playwright command itself, as in
`bunx playwright test --config e2e/playwright.config.ts --project=chromium e2e/broadcast.e2e.ts`,
which builds nothing. Playwright stops the harness
when the run ends, a Ctrl-C included, and exits with its own status.

For a spec you add or change, run the Bazel target that owns it at the proposed head.

`bazel test //packages/dispatch:e2e_full_suite` runs the numbered real and stub groups.
Their assignments are in `browser-groups.bzl`; standalone targets such as
`//packages/dispatch:e2e_chromium_bus` are declared separately in `BUILD.bazel`.

Two-process mode runs two Dispatch servers against the one database, behind a round-robin proxy, the way a rolling release serves a browser from two builds at once:

```bash
cd packages/dispatch
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  bun run e2e:multiprocess
```

<<<<<<< 7e88b86073e3345cd42889689480e4c545a67dc1
From the repository root, run the multiprocess suite with:

```bash
bazel test //packages/dispatch:e2e_multiprocess
```

To list the executable test targets in the suite:

```bash
bazel query 'tests(//packages/dispatch:e2e_multiprocess)'
```

The previous-release web targets `e2e_multiprocess_two_builds_1` and
`e2e_multiprocess_two_builds_2` run the two route walks. The
`e2e_multiprocess_two_builds_3` suite selects `e2e_multiprocess_two_builds_3_roll_to_a`
and `e2e_multiprocess_two_builds_3_roll_to_b`. The latter also tests tab focus and the
404 response for a missing asset.
Each target uses Bazel's declared Chromium and starts its own PostgreSQL from Bazel's declared binaries.
Bazel builds the library their Chromium preloads (`:cross-build-chromium-netlink.so`) once, for these targets and the cross-build targets below.
`//packages/dispatch:e2e_multiprocess_disk_stall` alone runs the read-mark test, whose disk stall needs a second library that the harness compiles at each start.

To run the disk-stall case outside Bazel, point the harness at a local PostgreSQL installation:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/path/to/postgres/bin \
  DISPATCH_E2E_PG_STALL_DIR="$(mktemp -d)" bun run e2e:multiprocess -- read-marker-disk-stall.multiprocess
```

The local command builds the contracts and the dashboard (`web/dist`), then runs Playwright with `DISPATCH_E2E_PROCESSES=2`.
`bun run e2e:multiprocess:run` runs only the Playwright step. Bazel supplies the prebuilt
`//packages/dispatch:web_dist` through `DISPATCH_E2E_WEB_DIST`. The previous-release web
launcher starts its private stack while Playwright loads.
The run is: Dispatch A on `DISPATCH_E2E_PORT_A` serving this tree's web dist (`DISPATCH_E2E_WEB_DIST`, else `web/dist`), Dispatch B on `DISPATCH_E2E_PORT_B` serving `DISPATCH_E2E_WEB_DIST_B` (A's dist where it is unset), and `e2e/round-robin-proxy.ts` on `DISPATCH_E2E_PORT`, which alternates requests and websockets between them.
As every harness port, each is used as given when set and chosen by the OS when unset.
The proxy starts before the servers, since both serve its origin, so A's and B's ports are held first (a `held-port.py keep` each) and each server serves on its keeper's port.
Both servers sign cookies with one key the run generates, so a person stays signed in whichever answers.
`DISPATCH_E2E_SERVER_BIN` runs a prebuilt Dispatch server instead of the `dispatchd-test` that `run-server.sh` builds from this checkout, and `DISPATCH_E2E_BINARY_B` gives Dispatch B one of its own (the harness hands it on as B's `DISPATCH_E2E_SERVER_BIN`), so a run can put two builds of the server against the one database.
`boot_server` in `e2e/acceptance/lib-processes.sh` sets `DISPATCH_E2E_SERVER_BIN` to the binary an acceptance driver boots: this head's build or a base build.
The cross-build spec below uses it to put two builds against one database.
It runs the `*.multiprocess.e2e.ts` specs but the sign-in spec below, in Chromium, which the default run leaves out; arguments after `--` reach Playwright (`bun run e2e:multiprocess -- <name>.multiprocess.e2e.ts`).
Of those, `e2e/two-builds.multiprocess.e2e.ts` runs only in a run that names a B of its own, with `DISPATCH_E2E_WEB_DIST_B` or `DISPATCH_E2E_BINARY_B`, the way the sign-in spec runs only under `oidc`: without one, B serves A's dist, and there is no pair to test.
`e2e/concurrent-witness.multiprocess.e2e.ts` runs only with `DISPATCH_E2E_TWO_PROCESS_WITNESS=1`; the Bazel witness target sets it.
The same-build dashboard shards run `e2e/newer-content.multiprocess.e2e.ts` and `e2e/rum.multiprocess.e2e.ts` against each process.
The first checks that a page refuses to replace a document containing a newer element and leaves its stored tree and update head unchanged. The second checks that each server forwards the Inbox view to the loopback browser-monitoring intake and returns its receipt.
A spec pins a request to one process with the `X-Dispatch-E2E-Process: a|b` header or a whole browser context with the `dispatch-e2e-process` cookie, or splits a context with the `dispatch-e2e-page` and `dispatch-e2e-api` cookies (its page from one process, its API, sockets and `/auth` from the other).
It reads which process served what from the proxy's `/_proxy/requests` and `/_proxy/sockets`; `e2e/harness-processes.ts` and `e2e/round-robin-proxy.ts` hold the whole contract.
Each relayed HTTP response also carries `X-Dispatch-E2E-Response`: JSON containing its `process`, upstream `origin` and unique request `id`.
That id appears on the matching `/_proxy/requests` entry.
The proxy sets this test-only header after the upstream answers; neither a proxy-owned response nor an unreachable upstream gets one.
A row that must read every Dispatch answer whole, also one the browser drops unread, arms the proxy's answer capture (`POST /_proxy/answers/start`), reads it from `GET /_proxy/answers` and disarms it when it ends (`POST /_proxy/answers/stop`): the token scans of `e2e/github-account-link.multiprocess.e2e.ts` do, since the GitHub link's relay page leaves without reading the completion's answer.
While armed, the proxy answers each request only once its upstream has ended the answer, so an event stream does not stream; each answer it captures carries the same header, and its record the same `id`.
The proxy accepts a browser's websocket upgrade before it opens the upstream, so an upgrade the upstream refuses reaches the page as a socket that opened and then closed.
Each `/_proxy/sockets` record also names the close the upstream sent the page (`closed`, its code and reason), where the upstream closed first.
A row stops, kills and starts one process through its stack's control: `stopProcess`, `killProcess`, `startProcess` and `restoreProcesses` (`e2e/process-control.ts`) call the control server the harness pool runs beside each stack (`e2e/harness-pool.ts`), at `POST /stop/{a|b}`, `/kill/{a|b}`, `/start/{a|b}` and `/restore`.
The control server closes no idle connection: after a stall of the machine it would find its limit passed, and close the connection before it read the request that waited there.
While a process is stopped, the proxy sends every request and websocket meant for it to the one still serving, as a load balancer does for a pod that has gone.
`startProcess` can start a process on another web dist (the `/start` body's `webDist`) or on another envoy-dispatch (its `binary`, which run-server.sh runs as `DISPATCH_E2E_SERVER_BIN`), each an absolute path.
It can also start a process with its own `settleDelayMs`, a whole number of milliseconds from 1 to 9223372036854 (the longest whole-millisecond Go duration).
The harness passes it to run-server.sh as `DISPATCH_TEST_SETTLE_DELAY`, overriding the run's delay (250ms by default), so a row can keep that process's settlement from storing what its rooms hold: with `holdPersistenceOn` (`e2e/process-hooks.ts`), a long delay keeps that process's updates unstored.
That holds only while a page stays connected to the room: when the room's last page leaves, the server runs the room's armed settlement at once (`settleLastPeer`, which `packages/envoy/internal/dispatch/docs/service.go` sets as ygo's `OnLastPeer` and `websocket.go` defines), whatever the hold and the delay say.
The reset before each row (`resetDatabase`, `e2e/reset.ts`) restores both processes with the builds and settle delays the run gave them, so a row that failed leaves the next row the run's own pair.
`stopProcess` sends SIGTERM, and SIGKILL 10 s later if the process still runs, and lets in-flight answers drain, so the server stores what it holds; `killProcess` uses `POST /kill/{a|b}`, marks the exit as expected, sends SIGKILL to that exact process group and waits for its exit without draining, as a crash ends a process, so a row can end a process before it stores an edit it applied and relayed.
Both tell the proxy to route around the process before signaling it, and both leave its kept socket available for `startProcess` or the next reset's restore.
A SIGKILLed process runs no deregister, so its registry row would stay for the prune loop's ten minutes; a row that kills a process deletes its registry rows as its own deregister would, so the next multiprocess row finds two registered live processes: `deregisterKilledProcess` (`e2e/process-control.ts`) names the killed process from its last registration line, and the Define row's `forgetKilledProcess` (`e2e/define-faults.ts`) from the heartbeat that stopped.
`e2e/define-lost-answer.multiprocess.e2e.ts` pins a Define to one of two processes and stops it before the POST answer or while the model call is held. A surviving process can finish the same definition; a third stopped attempt produces a saved failure. Neither case records a second Define use.
`//packages/dispatch:e2e_multiprocess_define_recovery_committed_answer` runs the committed-answer case, and `//packages/dispatch:e2e_multiprocess_define_recovery_single_loss` runs the single-loss case, each on a stack of its own.
Both start from the prebuilt, migrated cluster (`:layout_postgres_template`), so each server's boot finds every migration recorded and its build already published.
In the single-loss case the stand-in model holds the rest of the second reply until the case has seen the unfinished draft.
`//packages/dispatch:e2e_multiprocess_define_repeated_recovery` runs the three-loss case under its own 60-second guard.
Only the three-loss case ages the dead process's model run. It advances the browser clock by the same 17 seconds after each kill and charges all advanced time to its end-to-end bound.
Right after each kill that case moves the run's heartbeat ahead, so no process takes the run or ends it while the page reconnects. It takes that time back when it ages the run.
Before each kill, both cases move the page's pin to the surviving process, so a new completion read goes there.
Then they wait until no completion read is out at the process they kill: a read left at a killed process stays open until the page's own 30-second deadline, because the proxy sends it again to the process's kept socket.
To run the file over an already-built dashboard outside Bazel: `bun run e2e:multiprocess:run -- --project=chromium --workers=1 --retries=0 define-lost-answer.multiprocess`.
The committed-answer case attaches a timeline and final screenshot, and observes the same 150-second answer bound and post-answer send window as the one-process rows.
The harness also copies each server's output, every restart appended, to `dispatch-a.log` and `dispatch-b.log` in the directory the stack record names as `DISPATCH_E2E_PROCESS_LOG_DIR`, beside wherever the output goes; `processLogLines(target)` reads one process's lines, so a row asserts what that process logged.
The proxy sends every `/_test/` request to both processes and answers with A's, so a row that reads one process's room or holds one process's appends calls that process's test hook at its own port with the dashboard's `Host` (`e2e/process-hooks.ts`: `yjsStateOn`, `holdPersistenceOn`, `injectOutsideSchemaOn`, `processRequest`).
`e2e/ordinary-edits-checked.multiprocess.e2e.ts` checks two concurrent body-row deletions both through test hooks and through document sockets. Its socket row restarts both processes, then on each reads the yjs-state store (which holds the merge though it is outside the schema) and the API text, so it reads the merge that stays applied without a separate build of main.
Any `DISPATCH_E2E_PROCESSES` other than `1`, `2` or unset is refused.

A B of its own comes from `packages/envoy/scripts/build-dispatch-build.sh`, which builds a release of this repository into one directory: the server as `envoy-dispatch`, its web dist as `web/`, and the commit it built as `COMMIT`.
For a local comparison, `--previous-release` builds the newest public `legion-envoy-v*` release in the history of `git merge-base HEAD origin/main`, and `--commit <sha|tag>` builds any release from `legion-envoy-v56.2.3` on.
It skips tags with absent releases, drafts and prereleases, so bare reservation tags are never comparison builds.
It needs `gh` access to this repository and stops on any other failed release read.
It reads `origin/main` and the release tags, which a clone may have to fetch first, from the repository root:

```bash
git fetch origin '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
packages/envoy/scripts/build-dispatch-build.sh --previous-release --out "$TMPDIR/dispatch-previous"
```

`e2e/live-socket.e2e.ts` also exercises a real historical web bundle that predates build attribution.
The pinned commit, `03f954138111f057bddf7dec881eeadbc4a57966`, opens `/ws/live` without `web_build`.
By default the test unpacks `packages/dispatch/legacy-web-dist.tgz` into a temporary directory. It does not fetch or build the old app during a test.
To use an existing build instead, set `DISPATCH_E2E_LEGACY_WEB_DIST=<dir>/web`. Its sibling `COMMIT` must hold the pinned commit above.
`packages/dispatch/scripts/build-legacy-web-dist.sh` rebuilds the checked-in archive and checks its digest. It uses Bun 1.4.4.

The cross-build comparison runs in these targets under `//packages/dispatch`:

| Target | Rows |
| --- | --- |
| `e2e_cross_build_previous` | Rollback and the unknown event type |
| `e2e_cross_build_previous_compatibility` | Lazy loads, a kept comment edit, a comment's mentions, and references |
| `e2e_cross_build_previous_safe_delete` | This tree's page and a request with no page build writing to a restored document |
| `e2e_cross_build_previous_reload` | Kept writes and the retired tab |
| `e2e_cross_build_previous_transport` | Both cross-build page and server walks |
| `e2e_cross_build_previous_store` | A lock held during a write and the cross-process store ordering rows |

All take the earlier server and web app from
`//packages/envoy/scripts:dispatch_previous_release` and check its `COMMIT` before starting Playwright.
Bazel uses `PREVIOUS_RELEASE_COMMIT` from `packages/envoy/scripts/dispatch-build-pins.txt` unless
you pass `--repo_env=TWO_BUILDS_PREVIOUS=<full-commit-id>`.
To supply B yourself outside Bazel:

```bash
DISPATCH_E2E_BINARY_B=<dir>/envoy-dispatch DISPATCH_E2E_WEB_DIST_B=<dir>/web \
  bun run e2e:multiprocess -- cross-build.multiprocess
```

B then runs that envoy-dispatch and serves that web dist (both paths absolute or from `packages/envoy`).
That build must be `legion-envoy-v56.2.3` or later, the rollback floor, and `build-dispatch-build.sh` builds no earlier release.
It serves on the port the harness holds for it, as A does, and signs cookies with the run's shared key, so no run names a port for B and the run's global setup checks it like any other B.
A build from before the Go tag `testhooks` mounts its hooks and takes the `DISPATCH_TEST_*` settings, but for `DISPATCH_TEST_RUM_INTAKE_ORIGIN`, only with `DISPATCH_TEST_HOOKS=1`.
`run-server.sh` reads each server's `settings` once and gives it `DISPATCH_TEST_HOOKS=1` and each `DISPATCH_TEST_*` setting it lists: such an earlier build and `dispatchd-test` list them, and a release's production build lists none and starts with none.
The RUM fixture and the fake model are given whole only to a server that lists their own setting (`DISPATCH_TEST_RUM_INTAKE_ORIGIN`, `DISPATCH_TEST_MODEL_URL`), so a production build neither sends RUM batches to Datadog nor fails the model's preflight.
A production build has no hook that quiets its document rooms, so a reset of its database under it is not safe.
`acceptance/release-smoke.sh` therefore sets `DISPATCH_E2E_NO_TEST_HOOKS=1`, with which each reset stops the servers, empties the database and starts them again.
The IAP pair's server is the `cmd/dispatch` test binary, which is not asked and takes every setting.
`dispatchd-test` takes `DISPATCH_TEST_HOOKS` and ignores it.
When the last pin to a build from before the tag moves to a tagged build, remove the setting from the launchers and remove its row from `dispatchd-test`'s settings table.
`e2e/cross-build.multiprocess.e2e.ts` splits each browser context, its page from one build and its API, sockets and `/auth` from the other.
It refuses a `DISPATCH_E2E_WEB_DIST_B` other than A's dist without `DISPATCH_E2E_BINARY_B`, since it reads a page of B only from the build beside that binary.
The Bazel release comparisons preload the compiled Chromium network shim and load
the built contracts without transforming them again. Playwright loads while the
launcher starts a private stack, then checks that stack before the first test.
The launcher stops the stack if startup fails or when Playwright exits.
After startup, the pool logs unexpected service exits.
Both release comparisons use `/dev/shm` for Playwright's private transform cache.
Each private PostgreSQL cluster goes on `/dev/shm` where that is a tmpfs with
1 GiB free, else in the test's own directory, and the harness logs why.

For the binary comparison, a build action boots the selected B release on an empty
PostgreSQL database, stops both processes, and archives the database. Each target
restores its own copy and starts B on that schema. Do not run A's migrations on
the restored copy before B serves: that would skip the upgrade while B is live.
Runs outside Bazel start from an empty database instead.

The `e2e_multiprocess_two_builds_*` targets require a lazy file unique to each
declared web build before running Playwright. They then run two current server
executables with different web distributions and a fresh database. The web
comparison does not use the earlier-binary archive. Both the direct walk and the
open tab kept across a rollout check the search bar's answer with the stand-in
model enabled by `DISPATCH_E2E_MODELS=fake`. If the web build emits separate
chunks for the inherited priority tooltip or the Delivery list, the walk hovers
the Inbox priority tag or opens the list to load them.

Outside Bazel, supply B's web app with this command.

```bash
DISPATCH_E2E_MODELS=fake DISPATCH_E2E_WEB_DIST_B=<dir>/web \
  bun run e2e:multiprocess -- two-builds.multiprocess
```

Before any row, the spec reads the pair file by file (`e2e/two-builds-pair.ts`) and says what it is, in the log and in an annotation of each row.
It is one build where B's web dist holds the same files with the same bytes as A's, and two builds otherwise, with each direction's witnesses: the lazily loaded files only the outgoing build of a roll holds.
The walk and focus rows run either kind.
The roll rows stop every process of one build under a tab of that build, and the tab then loads each of its lazy files from the process left.
Outside Bazel, where the pair lacks a witness in either direction, the retention rows use
`DISPATCH_E2E_RETENTION_BUILD` or run `e2e/tools/retention-pair.ts` to find an earlier release with witnesses both ways.
The tool prints the pair's verdict and builds candidate public releases from newest to oldest with `build-dispatch-build.sh`.
It stops when `gh` cannot establish whether a candidate is public.
Its last line is the selected build directory, or empty when the supplied pair already qualifies.

The walk rows also check browser RUM where the run serves it.
While B runs this tree's server (no `DISPATCH_E2E_BINARY_B`), the harness gives both servers fixture RUM settings that forward to the loopback round-robin proxy's `POST /api/v2/rum` receiver, never Datadog.
On each walk whose page build loads the RUM SDK (A's always, B's once its release holds the SDK's chunk), the walk waits for the real SDK to start the Inbox view, triggers a flush while the page is still open, and checks that its own Dispatch returned the receiver's acknowledgement for that view.
The receiver refuses a direct browser POST.
The harness does not enable RUM for the OIDC sign-in test or when B runs a release's server binary.

`DISPATCH_E2E_SIGNIN=oidc` signs people in as a deployment does instead of through dev sign-in:
the harness also starts `packages/envoy/cmd/dev-oidc-issuer` (`e2e/run-signin-issuer.sh`), and
both servers take it as their sign-in issuer, under one `DISPATCH_SIGNING_KEY` per run. Only
`e2e/signin.multiprocess.e2e.ts` and the verified GitHub specs run then.
The sign-in spec starts a sign-in at `/auth/start` on Dispatch A and completes it at `/auth/callback` on B.
The command names it alone, since the verified GitHub specs also need the inputs of [The verified GitHub profile](#the-verified-github-profile):

```bash
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  DISPATCH_E2E_SIGNIN=oidc bun run e2e:multiprocess e2e/signin.multiprocess.e2e.ts
```

It needs `DISPATCH_E2E_PROCESSES=2`, which `e2e:multiprocess:run` sets and `e2e:multiprocess`
reaches through it; any value other than `oidc` or unset is refused.

The Inbox tests compute their expected order with `sortedIds` (`e2e/inbox-view.ts`).
It compares server timestamps with `newestTimeFirst` (`web/src/lib/timestamps.ts`), not as text.
The server writes them through Go's `time.RFC3339Nano`, which drops a fraction's trailing zeros, so as text `…00.12Z` sorts after the later `…00.123456Z`.

`table-controls.stub.e2e.ts` checks that opening an Inbox item opens its reading pane and that filtering, opening menus, or selecting rows does not move the first row out of the reader's place.

`e2e/settled.ts` keeps Playwright's normal actionability wait with a trial click before it bounds the real click.
While the trial click waits, the helper asks the page to answer `page.evaluate(() => 1 + 1)` after each second.
A probe normally waits for the suite's expect timeout (`e2e/expect-timeout.ts`, 15 s) before reporting that the renderer stopped answering.
Before the trial passes, that full silence bound applies to the first state read and to probes during actionability.

When the trial passes, the helper takes one deadline 40 s later.
Every real click, retry, renderer probe and expected-state wait is capped by its own bound and the time remaining before that deadline.
A probe or a retry with less than one 1 s probe window left does not start, and that time counts as spent: a probe with a few milliseconds measures no silence, so it may not report a stopped renderer.
An expected-state read measures what it reads in any time, so it takes whatever time is left, down to 1 ms: a control that reaches its state in the last second passes.
At the deadline it reports the cause the newest probe with a full window measured, leaving 5 s under the suite's 45 s action timeout (`actionTimeout` in `e2e/playwright.config.ts`) to report the failure.

The real click also gets 15 s, with 250 ms for Playwright to report its own timeout before the watchdog ends the wait; a click capped by the deadline keeps those 250 ms.
A click that finishes inside that bound passes even if its renderer was busy for several seconds.
`clickExpandedControl` judges a click that may have sent its input by its expected `aria-expanded` state.
It starts its 15 s state-judgment budget after the bounded click attempt and any post-click probe return, and reads the state in windows of 1 s, the last one cut to the time left before the deadline.
After each window that misses the state, it probes the renderer again while a full probe window is left, so the last window and its probe can end after that judgment budget, but never beyond the shared 40 s deadline.

`setExpanded` clicks only when the control does not already show the requested state.
Its first read of that state uses the same windows and silence bound as the trial click.
Both click helpers retry once, and only when Playwright's call log confirms that no input was dispatched.
The normal actionability trial runs only before the first attempt.
The retry uses the real click's 15 s bound, capped by the remaining shared time, instead of starting another 45 s trial wait.
`clickWithRendererDiagnosis` checks click completion alone, so callers keep their own waits for results.

The bounds above are `clickBounds` in `e2e/settled.ts`, which every caller of the helpers takes unless it passes its own `ClickBounds`, as `openIssueDetails` passes on whatever it is given.
The 250 ms watchdog margins are Playwright's time to report, not bounds, so no `ClickBounds` changes them.

### The verified GitHub profile

The verified GitHub specs (`verifiedGithubSpecs` in `e2e/configurations.ts`) run in the `DISPATCH_E2E_SIGNIN=oidc` two-process run above alone: `e2e/github-line-snippets.e2e.ts` (UI), `e2e/github-account-link.multiprocess.e2e.ts` (ACCOUNT), `e2e/github-snippet-cache.multiprocess.e2e.ts` (CACHE), `e2e/github-bodies.multiprocess.e2e.ts` (BODIES) and `e2e/verification-ci.multiprocess.e2e.ts` (the Verification tab's rows of a check CI proves).
Each person signs in as a verified issuer and subject of their own (`e2e/verified-identity.ts`), queued at the issuer's loopback `POST /_dev/sign-in-as`; no subject is derived from an email.
The claims come from `e2e/testdata/identity/`, decoded and verified by the existing issuer and verifiers in a remote build job, never a live provider's answer.
The fake GitHub (`e2e/fake-github.ts`, `e2e/fake-github-oauth.ts`) serves the OAuth web flow with ONE registered callback, `<DISPATCH_SERVER_URL>/auth/github/callback`, for both trusted Dispatch origins (`127.0.0.1` and `localhost` on the proxy's port), with per-user repository authority, visibility, rate buckets keyed by the numeric GitHub user, and holds; every answer's shape comes from `e2e/testdata/github-provider/`, whose READMEs say which bodies are live captures and which are provider examples.
It records every repository read as it arrives, before it checks the credential or charges a bucket, so a read with an expired, revoked or unknown token, or one a quota refused, is counted too; each credential is named by its numeric user, token sequence and state, never by its value.
Rows move authority through time with `ageGithubState` (`e2e/github-account.ts`), the test hook `POST /api/v1/github/_test/age` of the `dispatchd-test` that `run-server.sh` starts, never by sleeping.

`DISPATCH_E2E_GITHUB_EVENTS=1` adds the real webhook listener for CACHE's event rows and the Verification CI rows. The pool gives the stack its bus (`e2e/harness-bus.ts`) and a throwaway webhook secret. Before Dispatch A and B start, `e2e/run-github-listener.sh` starts this head's `envoy-listener` with per-message expiry enabled on the fixture stream (`ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true`) and CI copies on (`ENVOY_GITHUB_CI_COPIES=on`).
The Verification CI rows seed an already-serving CI generation, post signed deliveries to the listener, and wait until Dispatch's CI intake applies them (`waitForCIApplied`, `e2e/github-events.ts`). They check the results reader, not the operator switch or full backfill.
No listener creates a key-value bucket it copies, so the script first provisions the stack's bus with the `fixturebuckets` that must stand beside that listener: the Bazel targets below take both from one directory, and a run outside Bazel builds it from packages/envoy with `go build -o <build>/ ./internal/testnats/cmd/fixturebuckets`.
The same run puts the Postgres notification relay (`e2e/pg-notify-relay.ts`) between both Dispatch processes and Postgres: it passes every byte, and while a row turns its blackout on it withholds each notification, so a row can guarantee that no process hears one while both still serve reads.
The relay connects upstream to the TCP host or unix socket directory and port the stack's libpq URL names; each Dispatch process connects to the relay's loopback TCP port, with no query `host`, `port` or `hostaddr` left to override it.
It is refused outside the OIDC two-process run, without that binary or the `fixturebuckets` beside it, and for any value but `1`; the harness builds no listener.

`DISPATCH_E2E_GITHUB_BODIES=1` starts the listener with `ENVOY_GITHUB_BODIES=on`.
BODIES posts signed deliveries and reads the envelopes from JetStream. With the setting on, it
checks that only pull requests, reviews and pushes keep a projection, or a marker if it does not fit.
With the setting off, it checks that no delivery adds a `github_*` field.
`//packages/dispatch:e2e_github_bodies` runs both cases and saves their reports under `on` and `off`.

ACCOUNT's signed-IAP rows start an isolated pair of their own (`e2e/iap-pair.ts`) with `DISPATCH_E2E_IDENTITY=iap` behind `e2e/iap-fixture-proxy.ts`, which signs a fresh ES256 assertion per request with a throwaway key and strips every incoming `X-Goog-*` header.
The pair's server is the test-only entry `DISPATCH_E2E_IAP_SERVER_BIN` names, cmd/dispatch's test binary: the Bazel targets below take Bazel's build of `//packages/envoy/cmd/dispatch:dispatch_test_inner`, the Go test binary under `dispatch_test`'s deadline wrapper, and a run outside Bazel builds it with `go test -c -tags testhooks -o <build>/dispatch-iap-e2e ./cmd/dispatch` in packages/envoy; production's issuer, audience, signature and expiry checks stay, and only the key set address is the fixture's.
A pair started on the stack's database shares its signing key too, so one row can hold a link made under the OIDC issuer and read it under IAP's.
An isolated pair changes only the URL's database name (including any query `dbname` override), leaving encoded credentials, socket or TCP routing and other options intact; only its own database is created and dropped, never the stack's.

Bazel builds the web app and every Go program the profile runs: `//packages/dispatch:web_dist`; `//packages/envoy:dispatch_e2e_binaries` with the server, the dev OIDC issuer and natsd; and `//packages/envoy:dispatch_e2e_verified_github_binaries` with the listener, its `fixturebuckets` and the IAP server.
`//packages/dispatch:e2e_verified_github` is the suite of the targets that run the profile over them, all but BODIES.
Each target runs one shard: one stack with its own PostgreSQL, and one Chromium worker.
Its `cpu:2` tag reserves two CPUs only where Bazel runs the test locally, and reserves nothing on a remote executor (`bazel/remote/README.md`).
The `e2e_verified_github_ui_*` targets split UI and ACCOUNT between them.
The `e2e_verified_github_events_*` targets split CACHE and the Verification CI rows, and they alone start JetStream, the PostgreSQL notification relay and the real webhook listener (`DISPATCH_E2E_GITHUB_EVENTS=1`).
They also set `DISPATCH_TEST_DELIVERY_SHORT_HOLDS=1`, so the row that restarts both processes ends within its target's 60 s: a restarted Dispatch waits half as long before it takes over a delivery intake, and an event whose write failed is delivered again after 1 s instead of 10.
`e2e/verified-github-ui-shard-weights.json` and `e2e/verified-github-events-shard-weights.json` list every row of their lane with its time, and `e2e/shard-reporter.ts` places each row on one shard by those times.
A target fails when the rows it selects differ from its lane's list, so a spec that leaves the configuration or a target turns the lane red, and a new, renamed or deleted row needs its line in the list.
It also fails when a row placed on its shard ends in any way but passed, a skip included: the profile runs one browser, and none of its specs declares a skip.
It keeps the names of the rows it selected and passed under `rows/` in its undeclared outputs, and `e2e/tools/leg-rows.ts` checks from the lists of a lane's targets that each row passed on exactly one.
When a target comes near its 60 s, read the row times again from the targets' `playwright-report.json` files, or raise the lane's `shards` in `_VERIFIED_GITHUB_LANES` (`packages/dispatch/BUILD.bazel`).
The specs and the modules they import come from the lane's `:e2e_verified_github_<lane>_closure`, as for a spec group, so an edit of a file the lane never reads leaves its results cached.
A program that the harness starts by path is no import: name it in the lane's `programs`, or in the targets' `data` when both lanes start it.

Each command starts with `packages/dispatch/e2e/tools/dispatch-browser-built-inputs.sh`, which exports the paths of the built programs in the target's runfiles, and then runs `e2e/multiprocess-run.sh`.
Each target runs in a copy of the files it declares with the declared install (`bazel/bun/runner.sh`), takes `//packages/contracts:dist` as a built input, and declares what its stack runs beside those programs (`_HOST_BROWSER_TOOLS` in `packages/dispatch/BUILD.bazel`): Playwright's Chromium as `playwright install chromium` lays it out, at the revisions this Playwright names (`bazel/chromium.bzl`), and the PostgreSQL 18 tree of `//bazel/postgres`, with pgvector and pg_textsearch, which `e2e/multiprocess-run.sh` hands the harness as `DISPATCH_E2E_PG_BIN`.
Run the suite on a Linux x86_64 build machine. Bazel supplies Node, Chromium with its libraries and fonts, and PostgreSQL; Chromium uses the machine's glibc runtime:

```bash
bazel test //packages/dispatch:e2e_verified_github
```

Pass no `DISPATCH_E2E_PG_IMAGE` (`--test_env`): the command names `DISPATCH_E2E_PG_BIN`, and the harness refuses a run that names both.
`//packages/dispatch:e2e_multiprocess_sign_in` runs the sign-in spec alone.


### The alone and embedder targets

All five targets use Bazel's PostgreSQL and the browser each profile launches: Chromium, Firefox or WebKit.
`e2e/name-files.sh` uses unprivileged user namespaces to bind declared files over `/etc/hosts` and `/etc/resolv.conf`.
Bazel runs these targets on the job runner rather than a remote executor. If a bind fails, the script stops before launching Playwright.
Bazel stores the Playwright report and traces in the target's `test.outputs`, not in the checkout or the workflow's temporary directory.
The four alone and bus targets also write the blob report and row count the browser row reader reads (`blob-report/report-alone-<project>.zip`, `rows/alone-<project>.txt`, `e2e/sealed-browser-run.sh`).
Their `dispatch-e2e-record/workers/worker-0/dispatch.log` holds the Dispatch server and Playwright output, and `dispatch-e2e-record/workers/worker-0/postgres.log` holds the stack's PostgreSQL log.
The three stub engine targets write the same files through `e2e/stub-browser-run.sh`. They start no Dispatch or PostgreSQL server.

### Served browser component records

`e2e/browser-consumption.ts` measures the first document and entry-chunk responses of each tested page/build side in the cross-build and two-build specs.
It installs its response waits before navigation and hashes `Response.body()`, not a second fetch, a DOM filename or bytes read from the dist.
Each response must answer 200, match the expected dist's component digest, and carry a fresh proxy request id for its URL and answering process.
A missing body, wrong bytes under the right filename, old request id, missing attribution or service-worker response fails the row.
`readDist` supplies the existing index and asset digests, and `entryChunkIn` reads the entry named by the actual document.
The legacy `/ws/live` cutover row still uses `routeLegacyDist`'s locally fulfilled historical bytes and its existing byte comparisons.
Those bytes are not a response from the Dispatch server and produce no served-component claim.

Every measurement writes `browser-consumption-<uuid>.json` and attaches that file to its Playwright row.
Under Bazel it lives in `$TEST_UNDECLARED_OUTPUTS_DIR/browser-consumption/`; elsewhere it uses that row's `testInfo.outputPath()`, like the suite's other retained evidence.
Unique filenames keep separate Playwright calls in one Bazel action from overwriting one another.
The schema is `dispatch-browser-consumption/v1`:

| Field | Contents |
| --- | --- |
| `id`, `measured_at` | Measurement UUID and timestamp. |
| `invocation` | Worker-invocation UUID, PID, working directory, the base directory for envoy-relative inputs, and an allowlisted `environment` object preserving original variable names and values, including `null` for unset values. |
| `test` | Playwright `id`, `file`, `title_path`, `project`, `retry`, `repeat_each_index`, `worker_index`, `parallel_index` and `output_directory`. |
| `page` | Browser-page UUID, named `side`, proxy `origin`, and the requested `page_process`, `asset_process` and `api_process`. Actual document and entry answerers are recorded separately below. |
| `artifact` | Original and resolved web-dist directory, absolute index and entry paths, and `source_binding`, what ties that dist to a build (`sourceBindingOf`): `native-test-spawn-declared-input-digests` for this tree's dist, in a Bazel browser target `//packages/dispatch:web_dist`, a build output and a declared input of the test spawn whose file digests Bazel records; `build-dispatch-build-directory-commit-file` for a `build-dispatch-build.sh` directory, known only by the `COMMIT` beside its `web/`, a label that claims no build spawn and no receipt; and `none` for any other dist. |
| `document`, `entry` | Response `url`, `status`, `body_bytes`, raw `sha256`, `component_sha256`, `expected_component_sha256`, receipt-relative `receipt_component_path`, proxy `attribution` (`id`, `origin`, `process`) and the matching `proxy_request`. The document also retains `body_base64` and `named_entry`. These document-only fields are `null` on the entry. |
| `document.runtime_insertion` | `null`, or the exact RUM insertion's `format`, byte `offset` and `bytes_base64`, as described below. The entry's insertion is always `null`. |
| `valid`, `problems` | Whether every required measurement passed, and each refusal. A failed or absent response remains visible in an invalid record; a missing response object is `null`. |

The environment object keeps `DISPATCH_PREVIOUS_BUILD`, `DISPATCH_E2E_BINARY_B`, `DISPATCH_E2E_SERVER_BIN`, `DISPATCH_E2E_WEB_DIST`, `DISPATCH_E2E_WEB_DIST_B` and `DISPATCH_E2E_RETENTION_BUILD`.
It also keeps the available Bazel test target/run/attempt/shard/output identifiers and GitHub run/attempt/job/SHA.
It never copies the stack manifest, which contains database credentials.
Directory and component paths are join keys for the native expectation, not permission for a downstream reader to open them.
Receipt component paths are `web/index.html` and `web/assets/<entry>.js`.

The two-build harness enables fixture RUM when B runs this tree's server.
Dispatch then inserts one inert `<script id="dispatch-rum-config" type="application/json">` element into the served document.
Its generated application id and public client token make the raw document differ from the compiled index.
The record keeps the raw bytes and their hash unchanged.
For this case alone, the helper checks the fixture's exact fields and JSON encoding, removes that one insertion at the last `</head>` or at the document's end when no closer exists, and hashes the remaining compiled bytes for the receipt comparison.
Its format is `dispatch-rum-config/application-json-v1`.
It refuses duplicate, missing or unexpected insertion forms and any other document edit.
A native reader can decode `document.body_base64`, verify `sha256`, check the insertion's exact bytes at its byte offset, remove only those bytes, and recompute `component_sha256` before comparing it to the receipt's `web/index.html` digest.
Without an insertion, `component_sha256` equals the raw response hash.
The entry chunk always uses its raw response hash.

The recording points cover the following browser sides.

| Row | First served-body measurement |
| --- | --- |
| Cross-build main direction, both directions | Initial project-list page on its page/API split, then the opposite build's read-back context on its first spec page. |
| Kept write, both directions | Initial page and the first reload into the other build in the same tab. |
| Retired tab | Initial B tab and the notice's reload into A. |
| Two-build route walks, both directions | First visit: document from the page process, entry bytes of that document's build from the asset process. |
| Both focus rows | First page of the focused A or B tab. |
| Given-pair rolls and applicable retention-pair rolls, both directions | Outgoing tab before the stop, plus a fresh survivor tab after it. The outgoing tab stays in its original document for every lazy-file and route assertion. |

Later same-side navigations do not replace a first served measurement with a cached entry.
The measured same-tab switches already install HTTP routes for their fault scenarios, including the retired tab's held label save before its reload.
[Playwright's existing routing behavior disables HTTP cache](https://playwright.dev/docs/api/class-page#page-route); the measurement helper adds no route or cache override.
The missing-asset row remains a negative routing control: it opens a JSON 404, not an app document with an entry chunk.
Skipped rows produce no required measurement.
A downstream proof must require the expected row/side coverage from a freshly executed, passing native test invocation; records from a failed, skipped or cached test result cannot fill that requirement.

These records identify consumed component bytes, not a source commit or equivalence to a fresh build.
For a build-directory side, the native consumer must still match the original test-spawn input names/directories to the captured build spawn and its receipt, preserve the existing build/cache source-identity evidence, and check each component hash.
This tree's dist is `//packages/dispatch:web_dist` in a Bazel browser target, a build output the target declares as input, so one execution log holds both the build spawn that wrote it and the test spawn that read it.
For that side, the native consumer compares each component hash with the digest of the same file among that test spawn's declared inputs, and follows that file to the build spawn that wrote it, whose inputs are the sources it was built from.
No browser target inherits `GITHUB_SHA`, so no expected commit comes from the test spawn's environment.
A side whose binding is `none` fills no required side.
A role label, `GITHUB_SHA`, a sibling `COMMIT` file or equal hashes alone supplies no such source binding.
This measurement adds no cache rule, restore change or fresh-compilation requirement.

With dependencies, dashboard builds, browsers and the isolated Postgres provider already prepared, these are the narrow checks from `packages/dispatch`:

```bash
DISPATCH_E2E_BINARY_B="$DISPATCH_PREVIOUS_BUILD/envoy-dispatch" \
DISPATCH_E2E_WEB_DIST_B="$DISPATCH_PREVIOUS_BUILD/web" \
  bun run e2e:multiprocess:run -- --workers=1 \
  --output e2e/test-results/consumption-previous cross-build.multiprocess

env -u DISPATCH_E2E_BINARY_B \
  DISPATCH_E2E_MODELS=fake \
  DISPATCH_E2E_WEB_DIST_B="$DISPATCH_PREVIOUS_BUILD/web" \
  bun run e2e:multiprocess:run -- --workers=1 \
  --output e2e/test-results/consumption-two-builds two-builds.multiprocess
```

The last command takes an existing `DISPATCH_E2E_RETENTION_BUILD` when the pair needs one; without it, the unchanged retention tool may build its candidates.

For a Bazel run, inspect each retained row/side without following a path from the record:

```bash
find "$TEST_UNDECLARED_OUTPUTS_DIR/browser-consumption" -name '*.json' -exec \
  jq -c '{test: .test.title_path, retry: .test.retry, side: .page.side,
          document: .document.attribution, entry: .entry.attribution,
          index: .document.component_sha256, chunk: .entry.sha256,
          valid, problems}' {} +
```

### Attribution-move event views

`e2e/attribution-move.e2e.ts` seeds two neutral issues in the same project, a move of `acme/widgets#42` with its deciding body trailer, and an older `#41` event without `reason`.
It checks both issues' payloads through the real events API, then reads each issue's Activity rows and pins both events through their Pin buttons.
The margin's Pinned tab exercises `PinnedTab` → `EventBody` → `eventDescription`; Activity uses `activityDescription`, so the row reaches both existing renderers without a new page.
It checks the PR, both issue keys and source on old and new events, and the full trailer on new events, and saves `departed-activity.png`, `reached-activity.png`, `departed-pinned.png` and `reached-pinned.png` under `testInfo.outputPath()`.

An attribution reason quotes the deciding input, so Markdown punctuation and reference-looking text remain literal characters.
The recording contract follows `attribution-move-reason` in `packages/contracts/src/dispatch-reading-surfaces.ts` and exempts only that event's top-level `payload.reason`, not its other Markdown fields or nested reasons.

The full lane runs the row; to run it alone, select it explicitly:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium \
  e2e/attribution-move.e2e.ts --workers=1
```

Build the contracts once with `bun run build:contracts` and install Chromium before this command; it builds no web bundle.
Give the harness a prebuilt `web/dist`, or set `DISPATCH_E2E_WEB_DIST` to the web build to prove, an absolute path or one from `packages/envoy`, which the server and the specs then both read.
Run this same test unchanged against the pre-change build and the head build.
Its selectors use the existing PR identity, not the new reason, so the pre-change failure must be the missing explanation after fixture, navigation and pin assertions have passed.
Use the PostgreSQL 18 provider above with `DATABASE_URL` unset, or replace that provider with an isolated loopback `DATABASE_URL`; the harness empties its database.
Run neither variant against production.

### Subject and literal-paint extents

`e2e/subject-extent.e2e.ts` reads real comment-thread subjects in the Inbox list and reading pane, and comment titles on a person's page.
It records summary GETs separately for a key after a leading U+FEFF in a whole text and in a line cut from inside a text, and checks the references each surface draws.
Its live-turn row holds the parse worker's chunk and requires the whole text's leading key to be linked while the body still carries `data-markdown-pending`.
Its unavailable-engine row refuses the headless-engine chunk, lets the page spend its normal reload budget, and checks both extents in the literal fallback.
The piece's leading occurrence stays text while a later occurrence of the same key links.

Run all four rows against an already-built dashboard and the real stack:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium \
  --workers=1 --retries=0 e2e/subject-extent.e2e.ts
```

### Lists of options

`e2e/table-controls-interactions.e2e.ts` generates five independent tests under the title prefix `every list of options a reader picks from holds a text box that narrows it, at 1440 and 390`: Search, Issues and Inbox, Agents, Documents, and Issue properties and Settings.
Each test keeps `@webkit` and the file's Chromium selection; its narrow viewport is part of the test, not an `iphone` project row.
The 22 single-pick descriptors and the Edit priorities multi-pick body run at both widths, giving 46 case-viewport combinations per browser.
Each test seeds once through `seedPickLists(group)`, which writes only what that group's lists read, then reads its group at 1440x900 and 390x664, with `step` 0 and 1.
Each viewport starts with `page.goto("/")`, because an in-app route change keeps the shell's open dialogs, including Search.
Reaches within a viewport retain in-app route changes to avoid extra page loads.
Each group keeps descriptor order and state dependencies.
The List, Board and Inbox pick P3 to P1 to P2 to P0.
The two Snoozes grow Snoozed to 1 then 2 at 1440 and 3 then 4 at 390.
The assignee, repository, document comparison and saved multi-pick changes stay in their group across both widths.
Only Issue properties and Settings runs Edit priorities, after its single-pick lists.
Each viewport asserts the group's expected single-pick descriptor count before reading its lists.
Each test has its own 360000 ms guard and its own final assertions that no list or closed-trigger keyboard defect was recorded.

With the Postgres provider available as described above, run the complete targeted set on Chromium and WebKit:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bun run e2e -- e2e/table-controls-interactions.e2e.ts \
  --project=chromium --project=webkit --workers=4 --retries=0 \
  --grep='every list of options a reader picks from holds a text box that narrows it, at 1440 and 390'
```
=======
### Supplied server builds

Set `DISPATCH_E2E_SERVER_BIN` to a prebuilt server, or `DISPATCH_E2E_BINARY_B` to the second server in two-process mode.
The previous-release floor remains `legion-envoy-v56.2.3`.
`run-server.sh` passes only the `DISPATCH_TEST_*` settings the server lists, retaining `DISPATCH_TEST_HOOKS=1` while a supported build needs that runtime switch, whether or not it has the Go tag `testhooks`.
The IAP test executable is not probed because asking it for settings would run its tests.
Only the known exit-2 unknown-`settings` response permits the legacy fallback; other probe failures stop the launch with their diagnostic.
The launcher passes the extracted test-setting names to its final filter, not the full settings document, which can exceed the kernel's limit on one argument.
The launcher supplies RUM and generated model settings as complete groups and preserves a complete caller-owned Rewrite model group when it omits unsupported generated settings.

For a build that lists no test-hook settings, select `DISPATCH_E2E_NO_TEST_HOOKS=1` and an explicit safe embedder mode: `DISPATCH_E2E_EMBEDDER=1` with dev sign-in, or `DISPATCH_E2E_EMBEDDER=fake` with its local stand-in.
OIDC and IAP do not gain dev sign-in from the embedder setting.
Managed listeners refuse a hooks-reset expectation for a build that lists no hooks; a standalone shell launch has no managed expectation unless its caller supplies one.
The hookless reset stops the server before SQL and restarts it on its held port with its signing key, rather than ignoring a missing quiesce hook.
Stopping first prevents a document room from writing into emptied tables; keeping the signing key preserves cookies cached across resets.
`acceptance/release-smoke.sh` already selects this mode and the local development embedder.
The one-server control refuses a `binary` override before stopping the running server; ordinary restart retains its original executable, and two-server replacement remains available.
>>>>>>> d13d4984341f11b79e952beb5146c1363e478625

### The c-doc-links driver

From `packages/dispatch`:

```bash
mkdir -p "$TMPDIR/doc-links/base" &&
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DOC_LINKS_MODE=base \
  DOC_LINKS_OUT="$TMPDIR/doc-links/base" \
  bun run e2e -- --project=chromium --workers=1 --retries=0 \
  --output="$TMPDIR/doc-links/base/playwright" e2e/doc-links.e2e.ts \
  2>"$TMPDIR/doc-links/base/run.stderr"
mkdir -p "$TMPDIR/doc-links/head" &&
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DOC_LINKS_MODE=head \
  DOC_LINKS_OUT="$TMPDIR/doc-links/head" DOC_LINKS_BASE="$TMPDIR/doc-links/base/doc-links-base.json" \
  bun run e2e -- --project=chromium --workers=1 --retries=0 \
  --output="$TMPDIR/doc-links/head/playwright" e2e/doc-links.e2e.ts \
  2>"$TMPDIR/doc-links/head/run.stderr"
```

The base checkout needs copies of `doc-links.e2e.ts`, `doc-links-network.ts`, `doc-links-seed.ts`, `doc-links-page.ts` and `doc-links-focus.ts` under `e2e/` before it runs.
`DOC_LINKS_OUT` is an absolute output directory; `DOC_LINKS_BASE` names the base ledger in head mode.

## Projects

`e2e/playwright.config.ts` declares the projects.
In a one-process run, `chromium` leaves out the plain-HTTP, multiprocess, wall-clock, bus, nesting-layout, visual, and stubbed specs. The `stub` and `stub-phone` projects use recorded responses.
Within the specs it selects, `chromium` leaves out the `@phone-only` rows.

`iphone` runs, from those same specs, only the tests tagged `@phone` (written at the end of the
test's or its `test.describe`'s title). A phone width is one under 768 px. A test takes the tag
only where the phone can change what it asserts: its layout, touch (`e2e/touch.ts`), a surface
only a phone has, a row only a phone runs, or a request count `iphone` got wrong; not where it
only reaches the same control by another route. `iphone` does not replace the check on a real
phone (packages/dispatch/README.md, "Phone check"). `iphone`, `webkit` and `firefox` pick rows by title tag, so a test
that loses its tag drops out of them with no failure: read a project's rows with
`bunx playwright test --config e2e/playwright.config.ts --project=<name> --list`. The iPhone
project uses Chromium with iPhone 13 viewport, touch, and user-agent emulation.

`bun run e2e:install` installs all three browsers.

## The Playwright configuration

Each paragraph below holds the record of one setting of `e2e/playwright.config.ts`, named by the setting.

`stub-phone`:
`stub-phone` selects `@phone` and `@phone-only`; `stub` excludes `@phone-only`. Both exclude `@engine-only`.

`stub-webkit`, `stub-webkit-iphone` and `stub-firefox`:
The stubbed layer in the engines that are not Chromium, each the twin of a real-stack project
and selecting its rows by that project's own `grep`: `stub-webkit` is Desktop Safari with
`webkit`'s `@webkit`, `stub-firefox` Desktop Firefox with `firefox`'s `@firefox`, and
`stub-webkit-iphone` WebKit on an iPhone 13 with `webkit-iphone`'s titles, `webkitPhoneRows`,
the one list both projects read.
A row only the twins run carries `@engine-only`, which the Chromium stub projects exclude.
The Bazel group runs `//packages/dispatch:e2e_stub_webkit`, `:e2e_stub_webkit_iphone` and `:e2e_stub_firefox` separately from the Chromium shards.
