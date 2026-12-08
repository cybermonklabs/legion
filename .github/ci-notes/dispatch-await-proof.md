# Dispatch Deployment await proof

This manual experiment runs the real Dispatch Kubernetes constructor against a disposable kind cluster.
It does not deploy a released component binary or establish a production fix.
Under listener-first ordering, Apply 2 has been observed to return false success with `4.34.2` and to time out with `4.35.0`.
The source-based explanation below remains a hypothesis; the exact production event sequence is not proved.
The `4.35.1` iteration failed before Apply: at `9e861fb9`, Pulumi `pkg/v3` 3.265.0 did not compile with `sdk/v3` 3.279.0.
At `408fbc8f`, the matched 3.279.0 pair still failed in `pulumi-go-provider` 1.7.0's `internal/putil`, which cannot range over the iterator functions returned by `AsArray().All` and `AsMap().All`.
No `4.35.1` Apply result or healthy-template control result is recorded here.

Run `47999145634` at `773a12986e0a4299c8210577a5f0ab7b96d070a5` compiled the real-component binary with `4.34.2`.
Apply 1 failed with `namespaces "dispatch-await-proof" not found` before workloads existed.
This attempt establishes neither readiness behavior nor a result for the healthy-template control.
No run with the corrected namespace setup is recorded here.

## Dispatch inputs

The workflow is `.github/workflows/dispatch-await-proof.yaml`.
Its only trigger is `workflow_dispatch`.
Its inputs are `kubernetes-sdk`, with choices `4.34.2` and `4.35.0`, and `app-update-delay-seconds`, a whole number from 0 to 120 with default 15.
The chosen `4.35.0` SDK requires Pulumi `sdk/v3` 3.268.0, so the manifests retain the original `sdk/v3` 3.268.0, `pkg/v3` 3.265.0 and `pulumi-go-provider` 1.7.0 pairing.
Run the selected versions at the same fixture ref and delay:

```sh
gh workflow run dispatch-await-proof.yaml --repo cybermonklabs/legion --ref <fixture-ref> -f kubernetes-sdk=4.34.2 -f app-update-delay-seconds=15
gh workflow run dispatch-await-proof.yaml --repo cybermonklabs/legion --ref <fixture-ref> -f kubernetes-sdk=4.35.0 -f app-update-delay-seconds=15
```

GitHub must first know the workflow on the default branch before it accepts a manual dispatch.
The operator owns that registration, the runs, their interpretation and any later dependency change.
No production credential, cloud sign-in, database, NATS server or tailnet connection is an input.
The fixture processes answer probes; they do not run Dispatch, its listener or the Cloud SQL proxy.

## The program and the real component

`packages/envoy/infra/gcp/clusteredhub_kube_test.go` selects program mode only when both `PULUMI_MONITOR` and `ENVOY_DISPATCH_AWAIT_PROOF=1` are present.
Otherwise its existing `TestMain` path is unchanged.
The `export_test.go` entry reaches `dispatch_await_proof_test.go`, which calls the existing unexported `newDispatchKubernetes` directly.
No public component input or production source changes.

The Go language host runs the prebuilt `gcp` test binary configured in `packages/envoy/infra/gcp/awaitproof/Pulumi.yaml`.
That project lives inside `packages/envoy/infra`, so discovery reads this module's `go.mod` and `go.work`, not the repository root workspace.
The driver changes this disposable checkout's Kubernetes SDK requirement, downloads it and compiles from the module directory:

```sh
go mod edit -require="github.com/pulumi/pulumi-kubernetes/sdk/v4@v$SDK_VERSION"
go mod download github.com/pulumi/pulumi-kubernetes/sdk/v4
go test -c -o "$fixture/dispatch-await-proof.test" ./gcp
CGO_ENABLED=0 go build -o "$work/image/fixture" "$fixture/image/main.go"
```

The workflow installs only the selected Kubernetes provider into its private `PULUMI_HOME`.
Automatic provider acquisition is disabled: cloud SDK dependencies do not authorize or require cloud resources here.
The artifacts record the SDK selected by `go list -m`, the binary's build information, installed plugins and the Kubernetes provider version from stack state.
The requested input or a cache entry is not evidence of the provider that ran.
The committed dependency pin stays unchanged.
On the chosen `4.35.0` arm, the workflow runs the named component checks and exports `production-render.golden` and `component-tests.log` for the operator to integrate the golden.

The constructor creates its own Kubernetes provider from a secret kind kubeconfig, with server-side apply and mutable ConfigMaps enabled.

The fixture driver creates `dispatch-await-proof` before the first history step and Apply 1, as `kind_sandbox_create` creates its namespace.
The create command uses only the fixture kubeconfig and context.
A failed namespace create fails setup and prevents the history and Apply steps.
It is not an observation or readiness verdict.
`dispatchAwaitProofProgram` sets `ExistingNamespace: true`, so the constructor uses the fixture-owned namespace.

The constructor creates the actual accounts, Secrets, Services, NetworkPolicies, Deployments and pod specifications for this sandbox.
No workload declaration is filtered out.
With `NatsAudience` and without any other mounted cloud secret, the constructor declares no `SecretProviderClass` or other custom resource, so this fixture needs no CRD.
It creates no ConfigMap in this no-front-door mode; the provider's mutable-ConfigMap setting is retained, but ConfigMap update behavior is not exercised.

The injected cluster half supplies plain kubeconfig, name and issuer values.
The database half supplies literal secret outputs for only the fields the constructor reads, including the shared agent token.
No RandomPassword resource, cloud lookup, IAM grant or database connection is made.
The issuer and service addresses are fixture values, not authentication or connectivity proofs.

## Workload and field ownership settings

The app is `example-dispatch` in namespace `dispatch-await-proof`, with two replicas and the constructor's RollingUpdate strategy: `maxSurge: 1`, `maxUnavailable: 0`.
The listener is `example-dispatch-listener`, with one replica and the constructor's Recreate strategy.
Their replica fields remain declared by the component; no scale command, DeploymentPatch, ignoreChanges or second field manager writes them.
Managed fields are included in the Kubernetes observations so actual `spec.replicas` ownership can be read.

A test-only stack transform expresses generic consumer settings independently of any deployment repository:

- Both Deployments carry `pulumi.com/patchForce: "true"`, the active reconciliation behavior that allows SSA to take fields from another manager.

- The same ownership rule matches the front-door name, but no front door exists here, so its force-replica behavior is inert for the two workloads.

- The app carries `minReadySeconds: 60` to exercise the additional availability delay used by an entrance that waits for new endpoints.
There is no load balancer in this fixture.

- Both pod templates carry `await-proof/step`, set to the Apply's phase (`apply-1`, `apply-2` or `apply-3`).

- The listener's `envoy-listener` container runs the healthy image at all three Applies, through the program's `listenerImage` setting.
The constructor's `envoyImage` still sets the app's container.

- At Apply 2 the app's `await-proof/step` value resolves only after `app-update-delay-seconds`.
The transform's result is marshaled after that value resolves, so the app Deployment's registration reaches the engine after the delay while the listener's registration is not held.

The transform does not change `spec.replicas`, strategies, probes, sidecars, checksums, anti-affinity, topology spread or `skipAwait`.
Its pod-template changes are the step annotation and the listener's image.
The fixture uses the real resource-size resolver with smaller app and proxy requests, totaling `500m` CPU and `512Mi` per app pod.
The listener keeps its constructor sizes.

This is not a reproduction of a historical ownership conflict.
The fixture has no competing manager, front-door stop Patch, stack-output migration sentinel, cloud admission controller or live cloud field defaulting.
It exercises active patch-force settings, not their retirement after a completed reconciliation.
`ReplaceUnderHold` stays unset, and its intentional `skipAwait` behavior is unchanged and untested by this experiment.
The optional merge-window Deployment is not declared.

## The images and the cluster

The image contains `curl`, `sleep`, the `/usr/local/bin/envoy-dispatch` command and the listener's default entrypoint.
The app serves `:8766` and the listener `:9020`.
Both images answer `/livez`; the healthy image returns success at `/healthz`, and the replacement image always returns HTTP 503 there.
Their processes stay alive, so startup and liveness can pass while readiness never does.
The unchanged numeric-non-root proxy fixture answers `:9801/startup` and `/liveness`, accepts the component's actual proxy arguments and opens no database socket.
The constructor's native sidecar, commands and probes remain intact.

The workflow uses the repository's pinned Go setup and Docker build action, the runtime base already listed in `.github/ci-images.yaml`, and `scripts/e2e/lib/kind-sandbox.sh#kind_sandbox_install_kind`.
That helper selects the repository's current pinned kind/node pair rather than the hosted runner's defaults.
The four-node configuration has one control plane and three workers with distinct `topology.kubernetes.io/zone` labels.
The real hard per-host anti-affinity and zone spread stay in place, leaving a third worker for the app's surge pod.
The driver copies kubectl from the pinned node image.
Every kubectl call names only the generated kubeconfig and the fixture cluster's context.

The three local images are loaded by kind.
The driver reads each imported containerd manifest digest, then gives that manifest a digest-qualified reference on every node.
This satisfies the component's digest-only image input without a registry or a synthetic digest.
The digest references and Docker image IDs are saved in the artifacts.

## The three Apply steps

`Apply 1 - healthy image` runs an actual `pulumi up` for both workloads.
It must succeed before the normal workflow sequence reaches Apply 2.
The provider alone decides when that Apply is complete.

`Apply 2 - app pods never Ready after the listener update` changes the app's image to the never-Ready image and runs a second actual `pulumi up`.
The listener keeps the healthy image, and its changed step annotation rolls it through Recreate to a new healthy pod.
The app's RollingUpdate keeps its old Ready ReplicaSet while its replacement never becomes Ready.
The observed listener-first baseline is false success with `4.34.2` and a provider timeout with `4.35.0`.
A provider readiness wait that rejects the never-Ready update is expected to time out.

The delay is only a fixture-ordering input.
It holds the app's registration without waiting for the listener to reach any condition.
The source-based hypothesis is that the listener's await subscribes the provider's shared Deployment informer while the app is still at its Apply 1 generation, with every old pod Ready.
The app's update then raises its generation and subscribes the same informer.
The targeted provider source checks that the cached generation equals the cached `observedGeneration`, rather than that it reaches the generation of the update the provider sent.
Accepting that earlier cached object could explain the `4.34.2` false success.
The observed version difference does not prove that exact cache-event sequence or the event sequence of a production Apply.
Read the raw Deployment history and resource diagnostics before attributing a verdict to that mechanism.
A whole-Apply failure can also prevent a separate conclusion about a concurrently updating resource.
A delay of 0 sends both registrations without the added hold, as a comparison of the same shape; it does not change the listener to the never-Ready image.
Do not change the two-replica fixture or turn a failed Apply into a passing test to obtain a particular result.

`Apply 3 - healthy-template update control` runs a third actual `pulumi up` after Apply 2 has either succeeded or failed, unless the workflow was cancelled.
It restores the app's healthy image and changes `await-proof/step` to `apply-3` on both pod templates.
That annotation makes the app template new even though its image returns to the Apply 1 image; this is not reuse of the Apply 1 template.
This control adds no app-registration delay.
It is expected to succeed through the provider's own readiness wait and three-minute resource timeout.
A timeout or premature completion is evidence to interpret, not something an observer corrects.

The control's history setup and Apply step explicitly run after either Apply 2 outcome.
Apply 2 has no `continue-on-error`, and running the control does not change its exit status or step conclusion.
An Apply 2 failure therefore still makes the workflow fail, even if the healthy control succeeds.
If Apply 2 was skipped, the control's setup and Apply are skipped too.

Each Apply returns `pulumi up`'s own exit status, also saved in `apply-1.exit`, `apply-2.exit` or `apply-3.exit`.
None has an expected-failure assertion, `continue-on-error`, custom readiness poll, post-Apply guard or extra rollout gate.
The observer steps alone use `continue-on-error`; they save command failures beside their output rather than affecting an Apply verdict.
No observer delay, readiness predicate or post-Apply check decides when an Apply succeeds.
The provider's resource timeout and readiness wait are unchanged for all three Applies.
None of these version arms proves what a released component or a production Apply does.

## Deployment, ReplicaSet and pod history

Before each Apply, a separate observer setup step reads one bounded List each of pods, ReplicaSets and Deployments from the Kubernetes API, then starts each watch from its own List's resourceVersion.
Each List is `kubectl get --raw` of the namespaced collection, with a five-second request timeout:

- `/api/v1/namespaces/dispatch-await-proof/pods`

- `/apis/apps/v1/namespaces/dispatch-await-proof/replicasets`

- `/apis/apps/v1/namespaces/dispatch-await-proof/deployments`

Each watch is `kubectl get --raw` of the same collection with `watch=true` and that List's `resourceVersion`, with no request timeout.
The Lists retain their resourceVersions and initial objects; the watches continue from those versions even while each observer process starts.
A List that returns no resourceVersion starts no watch and records `LIST_ERROR`.
The observer has no readiness predicate, retry, sleep or wait for a pod condition.
A List error records `LIST_ERROR` and its exit status without suppressing the subsequent Apply.
A watch error, premature exit or missing stream is an observation coverage gap, not a successful rollout.

`gcp/awaitproof/observe.py` records the initial objects and every decoded `ADDED`, `MODIFIED` and `DELETED` event as JSON Lines.
Each record has a local receipt time as integer Unix nanoseconds and a UTC display time.
Workload records retain UIDs, owner UIDs, images, resourceVersions, metadata generation, deletion timestamps, an explicit `terminating` flag, conditions and container state.
They also retain status `observedGeneration`, `replicas`, `updatedReplicas`, `readyReplicas` and `availableReplicas` where those fields exist.
They omit environment values, Secret data and tokens.
The Apply start and finish markers also retain fractional-second timestamps, so an event received after an Apply's return cannot be mistaken for an event observed before it.

An old pod with `deletionTimestamp` set still has an API object, even when its Ready condition is false or rollout counters no longer count it.
Use the initial List and subsequent `DELETED` events to distinguish API-object presence, termination marking and observed deletion before an Apply's finish clock.
An API object that remains is not proof its process is still running, and an API deletion is not proof the process has retired.
The histories do not establish process retirement.
Events first received after the Apply, an incomplete event or a coverage gap leave the corresponding API ordering unproved.
These distinctions are the operator's reading of evidence, never workflow success conditions.

Separate `always()` steps stop the observers after each Apply, including a failed one.
The Python supervisor terminates and reaps its own kubectl child.
Cleanup also addresses each saved supervisor and kubectl PID directly, using its process start identity and a Linux pidfd so it does not signal an unrelated reused PID.
An additional `always()` cleanup and the final local-file cleanup repeat that idempotent operation for all three Apply histories.
The only process wait is observer shutdown outside the Apply step; no observer waits for workload readiness or changes `pulumi up`'s status.

## Cleanup and artifacts

After the Apply sequence, including a failed Apply 2 or control, separate `always()` steps stop any remaining observers, destroy Pulumi resources, remove the stack, delete the kind cluster and upload evidence.
A final `always()` step stops any remaining observers and deletes the file backend, private Pulumi home, kubeconfig, generated stack config, image build context and test binary.
The destroy, stack-remove and cluster-delete exit statuses remain visible; cleanup failure is not turned into a passing proof.
If Pulumi destroy fails, deletion of the entire disposable cluster still runs in the next step.
The namespace belongs to the disposable cluster and is removed by kind cleanup, not `pulumi destroy`.
As with any hosted-runner workflow, a hard VM loss or the job's outer timeout can prevent cleanup steps from executing; no external cluster or persistent backend is used.

The artifact name is `dispatch-await-proof-kubernetes-<version>-<run_id>-<run_attempt>`, retained for seven days.
It contains:

- `apply-1.log`, `apply-2.log`, `apply-3.log`, their `.exit` files, and start/finish timestamps for steps that ran; `inputs.txt` records the Apply 2 delay.

- `kubernetes-sdk.json`, `pulumi-sdk.txt`, `program-go.mod`, `program-build.txt`, `program-sha256.txt`, `pulumi-cli.txt` and `installed-plugins.json`.

- `inputs.txt`, `kind.yaml`, kind/node and Kubernetes versions, node topology, and the three image IDs and immutable references.

- `after-apply-1/`, `after-apply-2/` and `after-apply-3/`: Deployments, ReplicaSets and pods with managed fields, descriptions, events, bounded container logs, and allowlisted stack/provider metadata.
Each observation has an adjacent `.exit` file, so an absent fact is not a successful read.

- `history-apply-1/`, `history-apply-2/` and `history-apply-3/`: `deployments.jsonl`, `replicasets.jsonl`, `pods.jsonl`, setup/cleanup logs and exit statuses, watcher stderr, exact process identities and timestamped shutdown records in `stop.jsonl`.
`WATCH_STARTED` means the local watch process started, not a readiness result or a server-connection acknowledgement.
`WATCH_EXIT`, Kubernetes error events and incomplete events remain in the history for coverage classification.

- `destroy.log`, `stack-remove.log`, `kind-delete.log` and their `.exit` files when their commands ran.

Raw stack exports, Secret data, projected tokens, kubeconfig, backend and Pulumi home are not uploaded.
The metadata filter keeps provider versions and settings, resource identities, Deployment strategies, replica declarations, pod placement, commands and probes, without environment values or credentials.

## Bounds and cost

No push, pull-request, merge-group or scheduled event starts this workflow.
It adds zero automatic runs per day and no required merge check.
Each manual version selection uses one standard `ubuntu-24.04` hosted runner; comparing versions is an operator choice, not a daily schedule.
No duration, hosted-runner charge or pass rate has been measured for this fixture.

The 45-minute job limit leaves room for a cold component test-binary compile, image preparation, cluster creation, three Applies and cleanup.
Go package compilation is capped at two packages concurrently.
The kind create command has its standard 180-second setup bound.
Each observer List has a five-second API request bound; that bound does not test or wait for readiness.
The fixture sets create, update and delete resource timeouts to three minutes on its Deployments, which the Kubernetes provider owns.
The Apply 2 delay, at most 120 seconds, holds the app's registration before the provider receives it and is outside that resource timeout.
There is no new component timeout input or production timeout policy.
Those bounds are configured limits, not timing or cost results.

All formatting, workflow and shell checks, compilation and real Apply runs belong to the operator of this change.
Remaining factual questions include the exact shared-informer event sequence and the new healthy-template control's readiness, availability and cleanup on each supported version.
