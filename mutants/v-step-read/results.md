# v-step-read negative controls

Tree: `$M/tree` at `b4c246ab615819600b5c66a0a0b1f39a15b66c95`.
Before the reader baseline ran, `packages/envoy/infra/provider/provider_test.go` in the tree was replaced by the live workspace's copy (type `schemaProperty`; MutCensusGate copied it under the build lock), and `cmp` with the workspace matched.
The first reader baseline, before that copy, failed to compile (`logs/baseline-read-first-snapshot.log`: `provider/provider_test.go:33:6: property already declared through import of package property`); it is not counted.
After the runs, `cmp` found the tree's copies of `layoutstep/{read,observe,read_test}.go`, `provider/{layout_functions,layout_functions_test,automation_test}.go`, `core/{deny_render,nats_timeout_test}.go`, `gcp/clusteredhub_layout_test.go` and `natslayout/step.go` equal to the live workspace's.
Every run went through `$M/run-mutant.sh`; each log under `logs/` begins with the exact runner command.
`M=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants`, `C=$M/v-step-read`.

## Summary

| # | Control (the Verification's words) | Patch | Result |
|---|---|---|---|
| 1 | let the reader take a refused or erring read as absent … unreadable assertion | `01a-configmap-error-read-as-absent.patch`, `01b-statefulset-error-read-as-absent.patch` | both killed, in layoutstep and in provider |
| 2 | let it read an absent ConfigMap as no layout whatever the StatefulSet carries … absent-ConfigMap assertion | `02-absent-configmap-ignores-statefulset.patch` | killed, in layoutstep and in provider |
| 3 | let it take a StatefulSet answered not found as unreadable … new-hub assertion | `03-statefulset-not-found-unreadable.patch` | killed, in layoutstep and in provider |
| 4 | let it check hold only in a preview … in-flight assertion | `04-hold-checked-only-in-preview.patch` | killed, in layoutstep and in provider |
| 5 | let it ignore the last applied step … recovery assertion | `05-ignore-last-applied-step.patch` | killed, in layoutstep and in provider |
| 6 | let the hub render set StepAnnotation at step none … no-roll assertion | `06-step-annotation-at-none.patch` | killed, in core and in gcp |
| 7 | let the self-reference test read the reference after its update ends … during-update assertion | `07-self-reference-read-after-update.patch` | not runnable here: `//packages/envoy/infra/provider:provider_automation_test` (needs the pulumi CLI and the prebuilt plugin runfiles). The mutant compiles (`-c`, status 0). [INFERENCE] it would survive; proposed test `proposed-tests/automation_test.go.snippet` |

## Baselines

Reader command (mutants 01a to 05):

```
$M/run-mutant.sh - packages/envoy/infra -- ./layoutstep ./provider -run '^(TestReadLayoutStepUsesLiveObjectsAndLastOutput|TestLayoutInvokesUseTheServedSchema)$'
ok  	github.com/sjawhar/envoy/infra/layoutstep	0.312s
ok  	github.com/sjawhar/envoy/infra/provider	2.856s
run-mutant: patch=- status=0
```

Render command (mutant 06):

```
$M/run-mutant.sh - packages/envoy/infra -- ./core ./gcp -run '^(TestStepAnnotationDoesNotChangeANoneRender|TestTheClusteredHubRendersTheLayoutStep)$'
ok  	github.com/sjawhar/envoy/infra/core	0.197s
ok  	github.com/sjawhar/envoy/infra/gcp	0.148s
run-mutant: patch=- status=0
```

Automation test, compile only (mutant 07 cannot run here):

```
$M/run-mutant.sh - packages/envoy/infra -- -c -o $C/work/provider-automation.test -tags censusautomation ./provider
run-mutant: patch=- status=0
```

## Mutants

Each reader mutant ran the reader command with its patch: `$M/run-mutant.sh $C/<patch> packages/envoy/infra -- ./layoutstep ./provider -run '^(TestReadLayoutStepUsesLiveObjectsAndLastOutput|TestLayoutInvokesUseTheServedSchema)$'`.
All six ran in one fair-lock batch (`batch-reader.sh`); each compiled and failed on an assertion, never on a build error.

### 01a ConfigMap read error read as absent

`layoutstep.Observe` answers a ConfigMap that is absent for any read error (forbidden, server error, malformed body, transport).

```
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/ConfigMap_status_403 (0.00s)
    read_test.go:185:
        Error:      	An error is expected but got nil.
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/ConfigMap_status_500 (0.00s)
    read_test.go:185: … An error is expected but got nil.
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/ConfigMap_malformed_response (0.00s)
    read_test.go:196: … An error is expected but got nil.
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/ConfigMap_transport_error (0.00s)
    read_test.go:206: … An error is expected but got nil.
FAIL	github.com/sjawhar/envoy/infra/layoutstep	0.216s
--- FAIL: TestLayoutInvokesUseTheServedSchema/refused_and_malformed_reads_never_become_absence/configmaps-403 (0.00s)
    layout_functions_test.go:164:
        Error:      	An error is expected but got nil.
(and configmaps-500, configmaps-200: the same line)
FAIL	github.com/sjawhar/envoy/infra/provider	0.778s
run-mutant: patch=$C/01a-configmap-error-read-as-absent.patch status=1
```

Killed. Full output: `logs/01a.log`.

### 01b StatefulSet read error read as absent

`layoutstep.Read` takes any StatefulSet read error as absence.

```
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/StatefulSet_status_403 (0.00s)
    read_test.go:185:
        Error:      	An error is expected but got nil.
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/StatefulSet_status_500 (0.00s)
    read_test.go:185: … An error is expected but got nil.
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/StatefulSet_malformed_response (0.00s)
    read_test.go:196: … An error is expected but got nil.
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/StatefulSet_transport_error (0.00s)
    read_test.go:206: … An error is expected but got nil.
FAIL	github.com/sjawhar/envoy/infra/layoutstep	0.108s
--- FAIL: TestLayoutInvokesUseTheServedSchema/refused_and_malformed_reads_never_become_absence/statefulsets-403 (0.00s)
    layout_functions_test.go:164:
        Error:      	An error is expected but got nil.
(and statefulsets-500, statefulsets-200: the same line)
FAIL	github.com/sjawhar/envoy/infra/provider	0.643s
run-mutant: patch=$C/01b-statefulset-error-read-as-absent.patch status=1
```

Killed. Full output: `logs/01b.log`.

### 02 absent ConfigMap ignores the StatefulSet

`layoutstep.Read` checks the StatefulSet's step annotation only when the ConfigMap exists, so an absent ConfigMap with a StatefulSet on a step answers no layout.

```
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/missing_CM_annotated_hub (0.00s)
    read_test.go:167:
        Error:      	An error is expected but got nil.
FAIL	github.com/sjawhar/envoy/infra/layoutstep	0.115s
--- FAIL: TestLayoutInvokesUseTheServedSchema/live_Kubernetes_reads_on_every_invoke/missing_CM_live_step (0.00s)
    layout_functions_test.go:136:
        Error:      	An error is expected but got nil.
FAIL	github.com/sjawhar/envoy/infra/provider	1.411s
run-mutant: patch=$C/02-absent-configmap-ignores-statefulset.patch status=1
```

Killed. Full output: `logs/02.log`.

### 03 StatefulSet not found read as unreadable

`layoutstep.Read` refuses every StatefulSet read error, NotFound included.

```
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/new_hub (0.00s)
    read_test.go:170:
        Error:      	Received unexpected error:
                    	layout StatefulSet read failed
(also both_absent_retains_last_output, both_absent_external_none, declared_step_absent_hub, opaque_own_hold, own_hold_step_*: read_test.go:170; invalid_prior_step: read_test.go:167)
FAIL	github.com/sjawhar/envoy/infra/layoutstep	0.132s
--- FAIL: TestLayoutInvokesUseTheServedSchema/live_Kubernetes_reads_on_every_invoke/new_hub (0.00s)
    layout_functions_test.go:140:
        Error:      	Received unexpected error:
                    	layout StatefulSet read failed
(also last_applied_recovery and live_step_absent_hub: layout_functions_test.go:140)
FAIL	github.com/sjawhar/envoy/infra/provider	0.468s
run-mutant: patch=$C/03-statefulset-not-found-unreadable.patch status=1
```

Killed. Full output: `logs/03.log`.

### 04 hold checked only in a preview

`layoutstep.Read` calls `MatchHold` only when the context carries a preview flag; no update sets it (see "Choices that are mine").

```
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/hold_before_return_step=""_caller="" (0.00s)
    read_test.go:167:
        Error:      	An error is expected but got nil.
(also step="none" and step="first-hold" with caller="", and all three with caller="foreign": read_test.go:167)
FAIL	github.com/sjawhar/envoy/infra/layoutstep	0.075s
--- FAIL: TestLayoutInvokesUseTheServedSchema/live_Kubernetes_reads_on_every_invoke/missing_hold (0.00s)
    layout_functions_test.go:136:
        Error:      	An error is expected but got nil.
--- FAIL: TestLayoutInvokesUseTheServedSchema/live_Kubernetes_reads_on_every_invoke/foreign_hold (0.00s)
    layout_functions_test.go:136: … An error is expected but got nil.
FAIL	github.com/sjawhar/envoy/infra/provider	0.519s
run-mutant: patch=$C/04-hold-checked-only-in-preview.patch status=1
```

Killed. Full output: `logs/04.log`.

### 05 last applied step ignored

`layoutstep.Read` still validates `lastAppliedStep` but answers no layout in its place when both objects are absent.

```
--- FAIL: TestReadLayoutStepUsesLiveObjectsAndLastOutput/both_absent_retains_last_output (0.00s)
    read_test.go:171:
        Error:      	Not equal:
                    	expected: "containment"
                    	actual  : ""
FAIL	github.com/sjawhar/envoy/infra/layoutstep	0.094s
--- FAIL: TestLayoutInvokesUseTheServedSchema/live_Kubernetes_reads_on_every_invoke/last_applied_recovery (0.00s)
    layout_functions_test.go:142:
        Error:      	Not equal:
                    	expected: "containment"
                    	actual  : "none"
FAIL	github.com/sjawhar/envoy/infra/provider	0.434s
run-mutant: patch=$C/05-ignore-last-applied-step.patch status=1
```

Killed. Full output: `logs/05.log`.
The self-reference test (`TestLayoutStepReadsItsOwnPriorStackOutput`, line 111) also depends on the last applied step, but it is not runnable here.

### 06 step annotation at step none

`core.PodTemplateAnnotations` sets `natslayout.StepAnnotation` for every step, `none` included (value `""`).

```
$M/run-mutant.sh $C/06-step-annotation-at-none.patch packages/envoy/infra -- ./core ./gcp -run '^(TestStepAnnotationDoesNotChangeANoneRender|TestTheClusteredHubRendersTheLayoutStep)$'
--- FAIL: TestStepAnnotationDoesNotChangeANoneRender (0.00s)
    nats_timeout_test.go:89:
        	Error:      	Not equal:
        	            	+ (string) (len=35) "envoy-infra.sjawhar.dev/layout-step": (string) "",
FAIL	github.com/sjawhar/envoy/infra/core	0.022s
--- FAIL: TestTheClusteredHubRendersTheLayoutStep (0.01s)
    clusteredhub_layout_test.go:35:
        	Error:      	map[string]string{… "envoy-infra.sjawhar.dev/layout-step":"", …} should not contain "envoy-infra.sjawhar.dev/layout-step"
FAIL	github.com/sjawhar/envoy/infra/gcp	0.125s
run-mutant: patch=$C/06-step-annotation-at-none.patch status=1
```

Killed.
The core assertion compares the `none` render's annotations with the three that the head without this child's change renders (deny-render digest, callout digest, no-auth-user key).
Full output: `logs/06.log`.

### 07 self-reference read after the update

The test mutant reads `step` from the first update's outputs after that update has ended (`first.Outputs["step"]`), and passes it into the second update's program as a constant.
The second update makes no `pulumi.NewStackReference` to itself, so the test no longer depends on what the reference answers during the update.

Not runnable here: the test is `TestLayoutStepReadsItsOwnPriorStackOutput` in `packages/envoy/infra/provider/automation_test.go` (build tag `censusautomation`), and it needs the pulumi CLI and the prebuilt plugin (`ENVOY_CENSUS_UNTAGGED_PLUGIN`), which the pod lacks.
Bazel label: `//packages/envoy/infra/provider:provider_automation_test`.
Command for a runner that has the tools: `go test -count=1 -tags censusautomation ./provider -run '^TestLayoutStepReadsItsOwnPriorStackOutput$'` from `packages/envoy/infra`, with the patch applied, under the target's environment.

The mutant compiles:

```
$M/run-mutant.sh $C/07-self-reference-read-after-update.patch packages/envoy/infra -- -c -o $C/work/provider-automation-07.test -tags censusautomation ./provider
run-mutant: patch=$C/07-self-reference-read-after-update.patch status=0
```

[INFERENCE, from reading the test; not run] The mutant would survive.
The test's assertions after the second update are: `require.Equal(t, "containment", second.Outputs["step"].Value)` (line 111), `require.Equal(t, referenceName, second.Outputs["referenceName"].Value)` (line 112), and that the fixture saw the ConfigMap and StatefulSet GETs (lines 116 and 117).
Under the mutant, the second update still invokes `readLayoutStep` with `lastAppliedStep: "containment"`, both objects answer NotFound, so the invoke answers `containment`; the exports and the fixture reads are unchanged.
No assertion ties the answer to a stack reference read during the second update.

Missing assertion: the second update reads its own stack through a `pulumi:pulumi:StackReference` whose URN names the stack itself, and that read answers the prior `step`.
Proposed test: `proposed-tests/automation_test.go.snippet`, the full replacement of `TestLayoutStepReadsItsOwnPriorStackOutput` in `packages/envoy/infra/provider/automation_test.go`, with the import `github.com/pulumi/pulumi/sdk/v3/go/auto/events`.
It collects the second update's engine events through `optup.EventStreams` and requires exactly one `ResOutputsEvent` of type `pulumi:pulumi:StackReference` whose URN ends in `::<referenceName>` and whose `outputs.step` is `containment`.
Under the mutant, the second update registers no StackReference, so `require.Len(t, referenceSteps, 1, ...)` fails.
The Bazel target `provider_automation_test` would need the dep `@com_github_pulumi_pulumi_sdk_v3//go/auto/events` (Gazelle writes it).
The proposed test compiles against the tree (`proposed-tests/automation_test.go.patch` applies it):

```
$M/run-mutant.sh $C/proposed-tests/automation_test.go.patch packages/envoy/infra -- -c -o $C/work/provider-automation-proposed.test -tags censusautomation ./provider
run-mutant: patch=$C/proposed-tests/automation_test.go.patch status=0
```

[INFERENCE] Not run: that a StackReference read emits a `ResOutputsEvent` whose `Metadata.New.Outputs["outputs"]` holds the referenced stack's outputs is how the engine reports read steps, but no run here confirmed it.

## Choices that are mine

- Control 1 names both reads, so it has two patches: 01a turns every ConfigMap read error into absence (`Observe`), 01b every StatefulSet read error (`Read`).
  Each is minimal and each is checked on its own, so a gap in one resource's refusal tests cannot hide behind the other's.
- Control 4: the reader has no preview signal.
  `infer.FunctionRequest` carries only `Input` (pulumi-go-provider v1.7.0 `infer/function.go:36-39`), and the provider's gRPC `Invoke` passes only `Token` and `Args` (`provider.go:939-942`), dropping `rpc.InvokeRequest.Preview`.
  So the mutant gates the hold check on a context flag that only a preview would set, and that no update sets: in every run that reaches the reader, the hold goes unchecked.
- Control 5 keeps the validation of `lastAppliedStep` and ignores only its value, so the invalid-prior-step row stays a refusal.
- Control 7 is a test mutant, not a product mutant; see its section.

## Files

- Patches: `01a-…` to `07-…` in `$C`.
- `manifest.tsv`: one line per mutant.
- `logs/`: each run's full output, headed by its runner command; `baseline-read-first-snapshot.log` is the uncounted run before the provider_test.go fix.
- `run-one.sh` (one runner call, logged), `batch-reader.sh` and `batch-compile.sh` (one fair-lock ticket each).
- `proposed-tests/automation_test.go.snippet`, `proposed-tests/automation_test.go.patch`.
- `work/`: the edited copies each patch was made from.
