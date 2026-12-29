# In-cluster maintenance input loader

The loader opens Kubernetes only through an injected client or `InCluster`, which has no kubeconfig fallback.
It never reads a mounted input file or accepts a caller-selected deployment-report address.

`LoadNew` reads `envoy-topology-report` first, retaining its UID and resourceVersion.
An existing `hold` or `runner` requires journal resolution before any fresh deploy inputs.
It checks the named administrator flag, reads exactly one `envoy-deploy-report`, validates all declared values and operation inputs, checks stack/release and whole argv, and verifies the named Job and current controller-owned pod.
It gets the Job and lists pods by controller UID; it does not get pods individually.
The immutable image comes from that verified Job and the build identity comes from the running binary.

For `streams update --lanes`, the loader reads Dispatch's native-sends ConfigMap at the report's explicit `ENVOY_NATIVE_SENDS` address.
Both programs' `lanes-applied` lists must include every requested lane before `LoadNew` returns prepared inputs.
A missing address, object, key or lane, a malformed list, or a failed read refuses the whole command and names the program and lane.
The loader opens no pause and writes nothing on that path.

`Prepared.Inputs` returns detached operation values and the full Service names union.
`Prepared.Claim` consumes its prepared version once, including on conflict or unknown write outcome.
Its callback receives a copy of the original commands-report object; the shared claim writes that exact UID/resourceVersion without refreshing or retrying.
On success, `Claimed.Snapshot` binds retained inputs to broker prepare before the first journal insertion.
The caller owns claim, broker transition, journal, Service guard and execution ordering.
This package supplies only the version-bound claim callback and input snapshot.

`ReadProvisioning` is the administrator recovery input read.
Its explicit namespace/name is the report selected by that administrator's adapter.
It requires a successful Get and forwards the original data, identity and captured committed value to the public `ProvisioningSnapshot` parser.
It does not infer absence from a failed read, choose a default report name, or read deployment inputs.

## Kubernetes calls

| Function | Object | Verbs |
| --- | --- | --- |
| `LoadNew` | hub namespace `envoy-topology-report` | get |
| `LoadNew` | hub namespace `envoy-administrator-run` | get |
| `LoadNew` | hub namespace `envoy-deploy-report` | get |
| `LoadNew` (`streams update --lanes`) | explicit `ENVOY_NATIVE_SENDS` address | get |
| `VerifyJob` | named maintenance Job in its pod namespace | get |
| `VerifyJob` | pods selected by that Job's controller UID in the same namespace | list |
| `ReadProvisioning` | explicitly named administrator commands-report ConfigMap | get |

The callback's report update belongs to the shared claim implementation, not this loader.
Every deployed right needs its caller-backed allowed and adjacent-refused API proof.
The JSON-only HTTP unit fixture explicitly configures client-go to send JSON and exercises request paths and source-version handling.
It is not a Kubernetes authorization or deployed-producer proof.
