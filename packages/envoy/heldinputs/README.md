# Trusted maintenance inputs

`github.com/sjawhar/envoy/heldinputs` owns the nonsecret report declaration shared by the deployment producer and the maintenance image.
It imports only the standard library.
The infrastructure module's `heldinputs` package performs Kubernetes reads; this package opens no client and reads no environment.

## Report declaration

`ReportKeys` and `envoy-infra maintenance --list-report-keys` expose the same JSON declaration.
Each key states its encoding, required operations, unset behavior and validation.
`ParseReport` validates every supplied declared key, even when the selected operation does not use it.
It refuses missing always-required keys, malformed values, duplicate JSON keys and unknown fields inside declared JSON.
Unknown top-level metadata is non-executable; `IgnoredKeys` returns only its names for logging.
`Project` gives an operation only its declared values.
`Typed` decodes that projection and preserves absent versus explicitly empty scalars.
Desired `session-max-age` must be a positive duration when present; empty or whitespace-only values refuse.
An unset desired age is omitted, unlike the recorded effective provisioning age described below.

`hub-services` is a required, nonempty JSON array of unique Kubernetes Service names.
It contains no endpoint or turn policy.
The hold consumer must pass the complete union unchanged to its Service guard.
A Service not yet applied can remain declared; a live selecting Service absent from the union must refuse at that guard.
Offline recovery and account move supply their own explicit turn/protect partitions with exact union coverage.
Neither operation's partition is a default for the other.

`ArgumentArrays` receives canonical maintenance-image store rows with explicit `copied` presence and the stack's whole committed lane key.
It emits complete arrays, not prefixes or arbitrary operands.
`streams update --lanes` preserves that committed key's order; an agent cannot choose a subset or reorder it.
Staging restore targets come from copied bucket rows except roles, plus declared mark rows.
A backup mark does not declare a copied bucket.

The wire name `ENVOY_NATIVE_SENDS` is distinct from topology's `ENVOY_TOPOLOGY_NATIVE_SENDS` environment name and is required for `streams update --lanes` (`StreamsUpdateLanes`).
`TopologyEnvironment` maps actual addresses and returns the programs whose evidence address is unavailable without inventing defaults.
Before claim or pause, `streams update --lanes` refuses the whole command (naming the program and lane) if `ENVOY_NATIVE_SENDS`, either object, or either `lanes-applied` key is absent, if a read is refused, or if either list lacks any lane in `LANES`.
Only what the pause itself observes (a deny not in force or a reader hearing the lane) leaves a lane owed while adding lanes that can proceed.

## Original fixed-run inputs

`SnapshotSpec.ValidateOriginal` validates inputs before the commands' report is claimed.
`NewSnapshot` then binds those inputs to the accepted hold and prepare generation.
The snapshot retains complete original report and commands-report maps, literal template inputs, exact argv, binary and verified Job identities, and both source objects' namespace/name/UID/resourceVersion/digest.
A digest identifies retained values; it does not replace them.

The first journal record must contain this snapshot after broker prepare and before `hold set` or any store/server mutation.
`SameOriginal` refuses a changed later header.
`CheckFence` checks the first insertion's hold and prepare generation locally; it does not enforce broker write admission.
The broker and shared hold client own generation fencing and durable journal writes.

A replacement reads the original journal before loading current deployment inputs.
`Resume` retains original operation inputs, endpoints and signing-secret references.
It takes verification keys only from the current committed template, never from journal-supplied trust anchors.
Same-Job replacement retains the verified Job UID, image and binary identity.
Explicit recovery can use a newer compatible build and does not compare a current deploy report's release.
The execution engine must prove compatibility for every older release it supports.

## Effective administrator provisioning

`ProvisioningSnapshot` is separate from a desired deploy report and imposes no Job or hold prerequisite.
After a successful named commands-report read, recorded `session-max-age` wins, including explicit empty or whitespace values.
Only an absent recorded key may use an explicitly captured committed value and presence.
A read error permits no fallback.
The administrator caller captures `ENVOY_SESSION_MAX_AGE_COMMITTED` once, not `ENVOY_SESSION_MAX_AGE`, whose meaning is recorded effective age.
An unused malformed captured value does not invalidate a valid recorded value.
The full original source and captured input survive serialization; resume reads no current environment.

The recovery consumer parses the selected raw value with `bus.ParseSessionMaxAge`, resolves its topology inputs and persists their digest.
The existing original journal always takes precedence over new source or environment values.
