# Probing a configuration before the daemon boots on it

`legion probe-boot --config <legion.yaml>` runs the part of a Kubernetes daemon's boot that the operator's worker pod can refuse, from that configuration (`packages/daemon/internal/daemon/probeboot.go`):
boot's reads of the configuration, the caller's environment and the files they name (the loader that runs neither App's `private_key_command`, then `readBoot`), then the cluster check (Agent Sandbox installed, no Sandbox of an older layout) and the image probe a booting daemon runs, one value for both (`sandboxBootOf`).
The probe Sandbox is built by the same code from the operator's pod
— its ServiceAccount, volumes, mounts and environment — and judged the same way (`sandbox.NewProber`).
It skips every boot stage that reads nothing of the worker pod:
the store, its legacy-claims fence, the migration and the GitHub App mint, which a booting daemon runs before the probe, and the NATS connection and the Dispatch listing, which it runs after.
On a pass it prints `probe-boot: OK project=<project> image=<image> model-fallback=<mark> capacity-waits=<n>` and exits 0;
a refusal is boot's own, on stderr, and exits 1.

- **Release.**
  Run the `legion` of the release the daemon will restart on.
  The probe's daemon API contract, the role prompts' references, the probe command, its reservation and its verdicts are compiled into the binary, so a CLI older than the daemon can pass a probe the daemon refuses.

- **Where to run it.**
  As a one-shot pod of the image of the release the daemon will restart on, under the daemon's ServiceAccount, with the daemon pod's environment and mounts:
  that matches the release above and the identity, the environment and the files below at once, and no credential leaves the cluster.
  Minting a token for the daemon's ServiceAccount onto a CI runner or any other host hands that host every grant the daemon holds, Secret writes and Sandbox patches included, not only the subset probe-boot uses, and the host must also hold every bearer file the configuration names.

- **Identity.**
  It acts as whoever `runtime.kubernetes` resolves to in its own process:
  the daemon's identity only with the daemon's kubeconfig and context, or in a pod under the daemon's ServiceAccount.
  It uses a subset of the daemon's grants in [RBAC the Go daemon needs](rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs):
  `sandboxes` create, get, list, watch and delete;
  `pods` list and watch; `services` list and watch; `pods/log` get; `events` list; the get on the CRD and on the controller's Deployment.
  It reads no `secrets` and patches no Sandbox.
  The probe pod itself is created by the agent-sandbox controller with the operator's ServiceAccount, so its result is the daemon's boot's own when it runs as the daemon's identity;
  under another, an RBAC or admission rule that depends on who creates the Sandbox can answer differently.

- **Environment.**
  Run it with the daemon's environment.
  With `nats_nkey_seed_file` unset, whether the caller's environment holds `NATS_NKEY_SEED_FILE` or `NATS_NKEY_SEED` decides both the probe container's providers pointer to the seed and the probe's check of the providers Secret's seed against the pane NATS user, so a caller without them runs another probe than the daemon would.
  It also reads every secret file the configuration names, as `legion config check` does, so the host it runs on holds all of them.
  Of their contents, only the pane NATS seed's enters the probe: it decides the pane NATS user the probe checks the providers Secret's seed against.
  Every other file only has to pass boot's reads.

- **Its own probe Sandbox.**
  A booting daemon names its probe Sandbox for the project and the image;
  probe-boot names its own for its run as well (`legion-probe-<project>-<digest>-<run>`).
  So it may run while that project's daemon boots, or beside another probe-boot, and none takes another's Sandbox for a leftover.
  It deletes its Sandbox when it ends, a SIGTERM or SIGINT included; after a SIGKILL, or one cut off mid-create, the Sandbox ends at its `shutdownTime`.

- **Capacity.**
  It waits on room on the cluster's nodes without limit, as the daemon's probe does (a waiting attempt counts against no retry), so the caller bounds it:
  a CI job's timeout, or `timeout <duration> legion probe-boot …`.
  The daemon's own probe runs at boot, before it launches any pod;
  probe-boot runs while the daemon serves, so its pod (`probeReservation`) competes with live issue pods for the nodes' capacity until it finishes, and on a pool with a hard cap it can delay an issue pod's launch or relaunch.

A change to the worker pod (a new projected token, a ConfigMap mount, a variable) is proven with it, run as the daemon's identity, on a cluster that admits Legion's pods before any daemon restarts on it:
a pod the cluster would not admit, mount or start fails here as it would fail the daemon's boot.
A pass holds only against the cluster's objects as they are at the run, since the probe mounts the ConfigMaps, Secrets, ServiceAccount, providers Secret and shares (claims and NFS exports) that exist then.
A change that adds one of them applies it first, and fails here at once until it does, naming the object
— the missing ConfigMap or Secret and the volume the pod block gives it to (`the probe pod <name> cannot mount
volume "<volume>", which runtime.kubernetes.pod.volumes gives it from ConfigMap "<name>": …`), as the daemon's boot would;
a change that removes or renames one the pod still names passes here and fails at the restart.

## Check the daemon's credentials before removing its shared bearer

Run `legion probe-credentials --config <legion.yaml>` in an isolated candidate pod with the replacement daemon's image, configuration, ServiceAccount, environment and mounts.
Keep the incumbent daemon running.
The command trades the daemon's pod identity for a broker token, calls Dispatch's `whoami` and project read, and reads the project's controller role from the Envoy listener.
If the projected token file named by `AGENT_SECRETS_MACHINE_TOKEN_FILE` cannot be read, the command exits 1 with `Local identity` before it contacts the broker.
It does not start a daemon or worker, renew its token, declare a Dispatch contract, take a claim or lease, or write to the listener's registry.
All credential checks share one 30-second limit; a full daemon start can keep retrying after the probe would stop.

A successful run prints two lines:

```text
probe-credentials: Dispatch credential=broker session="legion-daemon:EXAMPLE"
probe-credentials: Envoy listener credential=broker session="controller-session"
```

`credential=broker` names what the probe sent.
Dispatch's answer names the daemon session it authenticated, and the listener's authenticated role lookup shows that it accepted that credential for the read.
The listener line gives the controller session from that lookup, or `session=""` if there is no holder.
Each line prints `session=withheld` when the answer names a session or holder that is not printed: one that has no id's form, or that holds a credential the probe presented.
Its output prints no `Location` header, status line, header line or trailer from an answer, no bytes of an answer it could not read, and no credential the probe presented, raw or encoded; it does not follow a redirect to another origin.
A failed request prints only the kind of failure: a redirect it does not follow, a `Location` that does not parse, an answer it could not read, or no answer, such as a timeout, a host name that does not resolve, a certificate that does not verify or a refused connection, and not the network's error text.
The broker and Dispatch clients print no log lines of their own during the probe.
If the role lookup returns HTTP 500, the probe reports a lookup fault on stderr and exits 1 without printing credential results.
Startup can continue after a listener fault behind the credential check; the probe cannot verify a role read from a 500, which can also come from a proxy.
A credential refusal names the service on stderr and exits 1.
The refusal and each retry warning give the HTTP status number and the service's error code, but no text from the service's answer: a service can echo the credential that it refuses, and the pod's log keeps what the probe prints.
They print Dispatch's code only when Dispatch's API declares it, and a value from an answer (the session, project or owner that `whoami` names) only when it has an id's form and holds no credential the probe presented.
An answer that cannot be decoded keeps the decoder's reason, whether the answer is not JSON or JSON of another shape, with the byte where it stopped or the type it wanted, without the answer's bytes.
The broker, Dispatch and the listener each print a failed request and an answer that cannot be decoded in the same words.
If Dispatch returns HTTP 401 with `BROKER_TOKEN_NOT_ACTIVE`, the probe trades for a fresh token and tries the read again once.
Other Dispatch HTTP 401 or 403 responses stop the probe at once.
The probe also exits 1 if `envoy_token_file` selects the shared Envoy bearer, or if `dispatch_token_broker` is not enabled.
Before removing the bearer, check both services' request records for the candidate's authentication with its own Cipher credential.
The listener can answer the role lookup without verifying the presented token if its authentication is disabled, so the two stdout lines alone do not prove that deployment is checking the token.

## Reuse the probe verdict during a rollout

Run `legion probe-boot` while the incumbent daemon serves.
Set `LEGION_BOOT_PROBE_VERDICT_OUT` to a new file in the probe job's private work directory.
A successful probe writes its verdict there; a failed probe leaves no verdict.
Wait for the job to succeed before stopping the incumbent.
Mount that file read-only in the replacement and set `LEGION_BOOT_PROBE_VERDICT_FILE` to its path.
Only the trusted deployment job may write the mounted verdict.

The replacement checks the exact configuration bytes, daemon revision, worker image digest, cluster, namespace, contract, rendered probe inputs and expected pane NATS public user.
It accepts a verdict for at most 30 minutes.
If the file is absent, invalid, expired or belongs to another boot, the replacement must run and pass its own image probe before serving.
The verdict does not replace the daemon's other boot checks.

Keep database credentials and App private keys outside the YAML.
A preflight cannot write a verdict for a configuration with an inline database URL or App private key, or for a daemon binary that does not identify its source revision.

Run the job with the same environment and projected files as the replacement.
Do not reuse a verdict after changing a referenced ConfigMap, Secret or volume: the file binds the rendered probe inputs, not the contents the Kubernetes API serves under a mutable object name.
