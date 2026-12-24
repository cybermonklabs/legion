# v-callout-timeout: negative-control mutants

Snapshot: `$M/tree` at commit `b4c246ab615819600b5c66a0a0b1f39a15b66c95` (`$M/tree-commit`); `M=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants`.
Every run went through `$M/run-mutant.sh` (`go test -p 1 -count=1`, `GOMAXPROCS=2`, in `packages/envoy/infra`).
Each run's whole output is in `$M/v-callout-timeout/logs/<name>.log`.
The check's `run` names `bazel test --config=ci`; BRIEF.md allows only the runner here, so every result below is `go test`, not Bazel.
Scripts that made the runs: `queue.sh` (BU, BL and 01; it was stopped when the runner moved to fair-lock tickets) and `batch.sh` (02 to 06, s05 and the render run of 05, under one fair-lock ticket). `$M/v-patched-builds/mkpatch.sh` wrote each patch from `work/NN/` against the snapshot commit's blob.

Bazel labels: `//packages/envoy/infra/core:core_test` and `//packages/envoy/infra/gcp:gcp_test` for the render tests; `//packages/envoy/infra/core:core_natslive_test` (`go_tagged_test`, `tag = "natslive"`, `services = ["postgres"]`) for the live tests.
The live target sets `TESTNATS_SERVER_2_15_4` to `//bazel/tools:nats_server_2_15_4`; `coreFixturePath` takes an absolute path as given, so here it is the pod's `/usr/local/bin/nats-server` (`nats-server: v2.15.4`).
The natslive build's `TestMain` runs inside `storetest.RunProcesses`, so the live runs pass `DISPATCH_TEST_DATABASE_URL` (and `BROKER_TEST_DATABASE_URL`) set to `$LEGION_TEST_PG_DSN`.
No test here needs pulumi, helm or docker: the gcp render tests use `pulumitest.Mocks` in process.

Commands (the regexes, used by every run below):

- render: `$M/run-mutant.sh <patch|-> packages/envoy/infra -- ./core ./gcp -run "$render"`, where `render='^(TestCalloutTimeoutIsReloadableWithoutPodRoll|TestStepAnnotationDoesNotChangeANoneRender|TestAuthCalloutRendersTheCalloutBlock|TestAPrivateHubCarriesTheServerTag|TestTheHubsRenderTheCalloutBlock|TestAHubWithoutTheCalloutRendersNoCalloutLine|TestAHubBehindTheAuthServiceKeepsItsSeededListener|TestClusteredNatsHubRollsThePodsForACalloutChange|TestAClusteredHubsTokenListenerRollsTheHubOnTheSwitch|TestAClusteredHubsTokenListenerHasNoStaticUser)$'`.
  The plan's affected list also names `TestCalloutLinesAreTheRenderedCalloutLines`; no test of that name is in the snapshot.

- live: `$M/run-mutant.sh <patch|-> packages/envoy/infra TESTNATS_SERVER_2_15_4=/usr/local/bin/nats-server DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN -- -tags natslive ./core -run "$live" -v`, where `live='^(TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient|TestCalloutTimeoutReloadKeepsExistingConnection|TestCalloutTimeoutWithTLSKeepsTwoSeconds)$'`.

## Baselines

BU, render (`logs/BU-render.log`): every selected test PASS.
```
--- PASS: TestCalloutTimeoutIsReloadableWithoutPodRoll (0.00s)
    --- PASS: TestCalloutTimeoutIsReloadableWithoutPodRoll/private (0.01s)
    --- PASS: TestCalloutTimeoutIsReloadableWithoutPodRoll/public (0.01s)
--- PASS: TestStepAnnotationDoesNotChangeANoneRender (0.14s)
ok  	github.com/sjawhar/envoy/infra/core	0.155s
--- PASS: TestAHubWithoutTheCalloutRendersNoCalloutLine (0.03s)
--- PASS: TestTheHubsRenderTheCalloutBlock (0.01s)
--- PASS: TestClusteredNatsHubRollsThePodsForACalloutChange (0.06s)
--- PASS: TestAClusteredHubsTokenListenerRollsTheHubOnTheSwitch (0.08s)
--- PASS: TestAHubBehindTheAuthServiceKeepsItsSeededListener (0.07s)
ok  	github.com/sjawhar/envoy/infra/gcp	0.292s
run-mutant: patch=- status=0
```

BL, live (`logs/BL-live.log`):
```
testdb: took 5 of 52 test connection slots on 127.0.0.1:5433 after 1ms
--- PASS: TestCalloutTimeoutWithTLSKeepsTwoSeconds (0.07s)
    --- PASS: TestCalloutTimeoutWithTLSKeepsTwoSeconds/implicit (0.03s)
    --- PASS: TestCalloutTimeoutWithTLSKeepsTwoSeconds/explicit (0.03s)
--- PASS: TestCalloutTimeoutReloadKeepsExistingConnection (0.03s)
--- PASS: TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient (2.05s)
ok  	github.com/sjawhar/envoy/infra/core	2.126s
run-mutant: patch=- status=0
```

## Mutants

Six patches for the five controls: the deadline control ("write_deadline or write_timeout") is two patches, one key each.
Each patch compiles; each run below ends in a test failure, never a build error.

| patch | control | result |
| --- | --- | --- |
| 01-timeout-in-callout-lines | no-roll | killed |
| 02-timeout-without-callout | no-callout | killed |
| 03-render-write-deadline | deadline | killed, by the exact-render assertion that runs before the deadline lines (below) |
| 04-render-write-timeout | deadline | killed, likewise |
| 05-omit-timeout-line | TLS | killed; at the snapshot the TLS test's text guard fails before its server starts, and supplementary s05 shows the TLS varz assertion answers 3 |
| 06-reload-test-starts-new-server | reload | killed |

### 01-timeout-in-callout-lines: put the timeout line in CalloutLines (no-roll)

`CalloutLines` returns `block + timeout + tail` in place of `block + tail`.
```
$M/run-mutant.sh $M/v-callout-timeout/01-timeout-in-callout-lines.patch packages/envoy/infra -- ./core ./gcp -run "$render"
```
Exit status 1 (`logs/01-timeout-in-callout-lines.log`). The clustered hub's pod-template annotation is no longer the digest of the callout lines without the timeout:
```
--- FAIL: TestClusteredNatsHubRollsThePodsForACalloutChange (0.01s)
    natshub_callout_test.go:176:
        	Error:      	Not equal:
        	            	expected: "3f79d77d1c4c1eb614b092390dec3a9b16054202ea2b25378b6568dc304d2229"
        	            	actual  : "d6a7c50854d3acfd0f2a9f54a67a89173301f00eb103de1be4c0aacd2445fe6d"
```
The same digest fails `TestAHubBehindTheAuthServiceKeepsItsSeededListener/gcp:ClusteredNatsHub's_{tailnet.listener,own_listener}` (`natshub_callout_test.go:128`, "the pods' callout annotation is the digest of the callout's lines, the listener's key among them") and `TestAClusteredHubsTokenListenerRollsTheHubOnTheSwitch/...` (`clusteredhub_listener_token_test.go:97`).
In core, the annotation map of the hub against the pre-change golden:
```
--- FAIL: TestStepAnnotationDoesNotChangeANoneRender (0.00s)
    nats_timeout_test.go:89:
        	            	- (string) (len=36) "envoy-infra.sjawhar.dev/auth-callout": (string) (len=64) "9bfacd29929e914cdb06f3dd02a0b58a913083695308e74b00edcd5007864698",
        	            	+ (string) (len=36) "envoy-infra.sjawhar.dev/auth-callout": (string) (len=64) "5df331d6ffad5d6d46087e251e21ec71cc8263187facac52807ac0563abaf3e0",
```
and the plan's named test, on its CalloutLines assertion (line 55), which runs before its annotation assertion (line 66):
```
    --- FAIL: TestCalloutTimeoutIsReloadableWithoutPodRoll/public (0.17s)
        nats_timeout_test.go:55:
            	Error:      	"  auth_callout {\n ... }\n  timeout: 2\n# a replica of the auth service ...ping_max: 2\n" should not contain "timeout"
    --- FAIL: TestCalloutTimeoutIsReloadableWithoutPodRoll/private (0.08s)
        nats_timeout_test.go:55: ... should not contain "timeout"
```

### 02-timeout-without-callout: render the line without a callout (no-callout)

`calloutParts` answers `"", "", "  timeout: 2\n"` for an authorization without a callout.
```
$M/run-mutant.sh $M/v-callout-timeout/02-timeout-without-callout.patch packages/envoy/infra -- ./core ./gcp -run "$render"
```
Exit status 1 (`logs/02-timeout-without-callout.log`):
```
--- FAIL: TestCalloutTimeoutIsReloadableWithoutPodRoll (0.00s)
    nats_timeout_test.go:73:
        	Error:      	Not equal:
        	            	Diff:
        	            	@@ -13,2 +13,3 @@
        	            	   ]
        	            	+  timeout: 2
        	            	 }
--- FAIL: TestAHubWithoutTheCalloutRendersNoCalloutLine (0.01s)
    natshub_callout_test.go:78:
        	Error:      	"# Rendered by envoy-infra. Public keys only.\nauthorization {\n ... ]\n  timeout: 2\n}\n# example-sessions: ..." should not contain "timeout"
```

### 03-render-write-deadline and 04-render-write-timeout: render write_deadline or write_timeout (deadline)

The flat render (`Authorization.render`, the path of every hub at step `none`) writes `write_deadline: "10s"` (03) or `write_timeout: "default"` (04) after the authorization block of a hub with the callout.
Both values are the server's defaults, so the parsed options do not change and only a text assertion can see the line.
```
$M/run-mutant.sh $M/v-callout-timeout/03-render-write-deadline.patch packages/envoy/infra -- ./core ./gcp -run "$render"
$M/run-mutant.sh $M/v-callout-timeout/04-render-write-timeout.patch packages/envoy/infra -- ./core ./gcp -run "$render"
```
Each exits with status 1 (`logs/03-render-write-deadline.log`, `logs/04-render-write-timeout.log`); core fails, gcp passes (`ok  github.com/sjawhar/envoy/infra/gcp`). For 03:
```
    --- FAIL: TestCalloutTimeoutIsReloadableWithoutPodRoll/public (0.04s)
        nats_timeout_test.go:54:
            	Error:      	Not equal:
            	            	Diff:
            	            	@@ -21,2 +21,3 @@
            	            	 }
            	            	+write_deadline: "10s"
            	            	 # example-sessions: a client presenting no credential becomes this user
    --- FAIL: TestCalloutTimeoutIsReloadableWithoutPodRoll/private (0.02s)
        nats_timeout_test.go:54: ... +write_deadline: "10s"
--- FAIL: TestAuthCalloutRendersTheCalloutBlock (0.01s)
    nats_callout_test.go:50: the rendered text differs from the golden first at line 23:
          rendered: "write_deadline: \"10s\"\n"
--- FAIL: TestAPrivateHubCarriesTheServerTag (0.00s)
    nats_server_tags_test.go:34: the rendered text differs from the golden first at line 15:
          rendered: "write_deadline: \"10s\"\n"
```
04 fails the same four places with `+write_timeout: "default"` in each diff.

Which assertion kills them: the test's deadline assertions, `require.NotContains(t, text, "write_deadline")` and `"write_timeout"` (lines 67-68), are never reached.
Line 54, `require.Equal(t, before, strings.Replace(text, "  timeout: 2\n", "", 1))`, runs first and requires the render to be the pre-change golden plus only the timeout line, so any added line fails there.
For this reason lines 67-68 can fail only if line 54 passes, which no rendered `write_deadline` or `write_timeout` line allows: they add nothing to line 54 in this test.
The mutants are killed, by the test the plan names for the deadline clause, on line 54, whose diff names the added key.

### 05-omit-timeout-line: omit the timeout line (TLS)

`calloutParts` answers `""` as the timeout part of a hub with the callout.
```
$M/run-mutant.sh $M/v-callout-timeout/05-omit-timeout-line.patch packages/envoy/infra TESTNATS_SERVER_2_15_4=/usr/local/bin/nats-server DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN -- -tags natslive ./core -run "$live" -v
```
Exit status 1 (`logs/05-omit-timeout-line.log`). The TLS test fails on its guard that the render holds the line, which runs before it starts the TLS fixture server, and the reload test on its own guard:
```
=== CONT  TestCalloutTimeoutWithTLSKeepsTwoSeconds
    nats_callout_timeout_live_test.go:148:
        	Error:      	"# Rendered by envoy-infra from placeholder inputs.\n ..." does not contain "  timeout: 2\n"
--- FAIL: TestCalloutTimeoutWithTLSKeepsTwoSeconds (0.00s)
    nats_callout_timeout_live_test.go:79:
        	Error:      	"..." does not contain "  timeout: 2\n"
--- FAIL: TestCalloutTimeoutReloadKeepsExistingConnection (0.00s)
--- PASS: TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient (2.05s)
```
So at the snapshot the TLS fixture server never answers under this mutant: the guard at line 148 kills it first.

Supplementary s05 (not a control; `supplementary/s05-omit-timeout-line-tls-guard-removed.patch`): the same production change, with only the guard line 148 removed from the TLS test, to see whether the TLS assertion itself catches the omission.
```
$M/run-mutant.sh $M/v-callout-timeout/supplementary/s05-omit-timeout-line-tls-guard-removed.patch packages/envoy/infra TESTNATS_SERVER_2_15_4=/usr/local/bin/nats-server DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN -- -tags natslive ./core -run "$live" -v
```
Exit status 1 (`logs/s05-omit-timeout-line-tls-guard-removed.log`). The fixture server whose client port has TLS answers `auth_timeout` 3, and the TLS assertion (line 164 of the snapshot's file, 163 once the guard is removed) fails:
```
=== NAME  TestCalloutTimeoutWithTLSKeepsTwoSeconds/explicit
    nats_callout_timeout_live_test.go:163:
        	Error:      	Not equal:
        	            	expected: 2
        	            	actual  : 3
--- FAIL: TestCalloutTimeoutWithTLSKeepsTwoSeconds (0.07s)
    --- PASS: TestCalloutTimeoutWithTLSKeepsTwoSeconds/implicit (0.04s)
    --- FAIL: TestCalloutTimeoutWithTLSKeepsTwoSeconds/explicit (0.03s)
```

The same patch 05 under the render command also fails (`logs/05-omit-timeout-line-render.log`, status 1): `TestCalloutTimeoutIsReloadableWithoutPodRoll/{public,private}` at `nats_timeout_test.go:53` (`does not contain "  timeout: 2\n"`), the goldens of `TestAuthCalloutRendersTheCalloutBlock` and `TestAPrivateHubCarriesTheServerTag`, and gcp's `TestTheHubsRenderTheCalloutBlock` (`natshub_callout_test.go:64`), `TestAHubBehindTheAuthServiceKeepsItsSeededListener` (`:112`, `:123`) and `TestAClusteredHubsTokenListenerHasNoStaticUser` (`clusteredhub_listener_token_test.go:68`).

### 06-reload-test-starts-new-server: let the reload test start a new server in place of reloading the running one (reload)

A test-only mutant of `TestCalloutTimeoutReloadKeepsExistingConnection`: the config write and SIGHUP are replaced by `server = startRelease(t, rendered, "")`, and the unused `syscall` import is removed; every assertion stays.
```
$M/run-mutant.sh $M/v-callout-timeout/06-reload-test-starts-new-server.patch packages/envoy/infra TESTNATS_SERVER_2_15_4=/usr/local/bin/nats-server DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN -- -tags natslive ./core -run "$live" -v
```
Exit status 1 (`logs/06-reload-test-starts-new-server.log`). The new server's start time is not the first server's, so the reload assertion `require.Equal(t, initial.Start, reloaded.Start)` (line 114 of the snapshot's file, 104 in the patched file) fails:
```
    nats_callout_timeout_live_test.go:104:
        	Error:      	Not equal:
        	            	expected: time.Date(2026, time.December, 23, 22, 36, 4, 902752601, time.UTC)
        	            	actual  : time.Date(2026, time.December, 23, 22, 36, 4, 927126893, time.UTC)
--- FAIL: TestCalloutTimeoutReloadKeepsExistingConnection (0.07s)
--- PASS: TestCalloutTimeoutWithTLSKeepsTwoSeconds (0.10s)
```

## Count

6 mutants made for 5 controls; 6 killed, 0 survived, 0 not runnable here.
One supplementary patch (s05) ran beside them; it is evidence for control 5's TLS assertion, not a control.
No proposed tests: no mutant survived.

Two points for the reader to weigh, neither a surviving mutant:

- Deadline (03, 04): `nats_timeout_test.go` lines 67-68 can never be the failing assertion, since line 54's exact-text check fails first on any added line; the kill is line 54's.

- TLS (05): at the snapshot the TLS test's guard (line 148) kills the omission before the TLS server starts; s05 shows the TLS varz assertion (line 164) answers 3 and fails when that guard is absent.
