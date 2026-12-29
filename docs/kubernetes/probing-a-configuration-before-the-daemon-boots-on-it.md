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
If the projected token file named by `AGENT_SECRETS_MACHINE_TOKEN_FILE` cannot be read, the command refuses with `service=local-identity kind=unreadable` before it contacts the broker.
If the metadata server answers an identity token request with a readable HTTP 4xx response, the command stops with `service=local-identity kind=refused` and the metadata server's status.
It does not start a daemon or worker, renew its token, declare a Dispatch contract, take a claim or lease, or write to the listener's registry.
All credential checks share one 30-second limit; a full daemon start can keep retrying after the probe would stop.

A successful run prints two lines:

```text
probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE
probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live
```

- `credential=broker` names what the probe sent.

- `status` is the HTTP status of Dispatch's `whoami` answer or the listener's role lookup answer.
  An unclaimed role prints `status=404 holder=none`.

- `session` is the daemon's own session for the configured project.
  The probe prints it only after Dispatch's `whoami` answered that session for the broker token.
  It prints `session=withheld` when that session shares 8 bytes with a credential the probe presented.

- `holder=held` says that the listener's authenticated role lookup named a holder of the project's controller role.
  `state` is that holder's state: `live`, `unresponsive` or `gone`, the states the listener sends.
  The probe refuses a lookup that names a holder with an empty, missing or unrecognized state.
  `holder=none` says that the role is unclaimed.
  The probe does not print the holder's session: the listener chose that word, and it can hold a credential.

The probe prints refusals and failures it retries on stderr.
A refusal ends the run with exit 1.

```text
legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE
legion probe-credentials: refused service=secrets-broker step=whoami kind=refused status=403 code=access_denied
```

Each field comes from a fixed set or is a number:

- `service`: `legion-config`, `local-identity`, `secrets-broker`, `dispatch`, `envoy-listener` or `unknown`.
  A trade that the token transport makes during a Dispatch or listener request names `secrets-broker`, at the step of that request.

- `step`: `config`, `trade`, `whoami`, `project-read`, `role-lookup` or `unknown`.
  A stop or deadline before any check starts can leave both `service` and `step` unknown.

- `kind`:

  - for a setting: `unset`, `shared-bearer`, `unreadable` or `invalid`, with `setting=` the setting of legion.yaml or of the pod's environment;

  - for an answer: `refused`, `outage` or `unexpected-status`; `not-json`, with `offset=` the byte where Go's JSON decoder stopped; `wrong-shape`, with `wanted=` the Go type it wanted; `wrong-member`, with `member=` the member of the broker's token answer;

  - Dispatch reports `session-mismatch` or `owner-missing` for `whoami`, `project-mismatch` for `whoami` or the project read, and `stored-file`.

  - for the listener: `no-holder`, `unexpected-reason` (a 404 whose reason is not `unclaimed`), `unexpected-answer`, or `unexpected-state` (a holder in a state the listener does not send);

  - Request failures include `redirected-elsewhere`, `location-unparsed`, `unread` for a body or trailer that could not be read while the request was active, `header-unread` for a malformed or incomplete header, `answer-unread` for a response the HTTP client could not read, `answer-interrupted` for a network failure after a response started, and `unanswered` when no response arrived.
    `unanswered` includes `network=` with the value `dns`, `tls-certificate`, `connection-refused`, `dial` or `other`.
    `answer-interrupted` includes `network=` with the value `reset` (the service reset the connection), `closed` (the connection was closed on the probe's side) or `other`.

  - When the request's deadline expires, a header or body failure is `timed-out`.
    When the request is cancelled, it is `stopped`.
    `other` is a failure of no kind above.

- A line carries `status=` whenever the service answered in that attempt, even if the latest complete answer was informational.
  A new request clears the service's previous status, including on a redirect.
  When the broker's requested wait suppresses another trade, its last outage status still applies.
  Setting faults and requests with no complete HTTP status have no `status`.

- `code`: the broker's OAuth error where a specification registers it, or Dispatch's code where Dispatch's API declares it; `code=(not-printed)` says that the answer named another code.

- `retries`: how many times the probe ran the failing step again before its deadline or a stop.
  If a request in progress received headers, the refusal uses the service, step and status recorded for that attempt.
  If it received no status, or the probe was waiting to retry, the refusal reports the last failure of the same step if one exists.

The probe prints no other text: no word of an answer, an error or a library.
A service can echo the credential that it refuses, and the pod's log keeps what the probe prints.
When `service=legion-config`, `legion config check --config <legion.yaml>` says why the file did not load; for a service's own words, read its request records.
The probe's requests do not follow a redirect to another origin, and each closes its connection after the answer.
The clients it runs log nothing, it installs no TLS-timeout recorder, and Go's process-wide loggers print nothing while it runs.
Both streams also withhold each credential the probe presented, raw or encoded.
A line whose replacement still contains a credential becomes `legion: probe output withheld`.
If that sentence also contains a credential the probe presented, it omits the line.

If the role lookup returns HTTP 500 and its body can be read, the probe refuses with `service=envoy-listener kind=refused status=500` and prints no credential results.
Startup can continue after a listener fault behind the credential check; the probe cannot verify a role read from a 500, which can also come from a proxy.
If Dispatch returns HTTP 401 with `BROKER_TOKEN_NOT_ACTIVE`, the probe trades for a fresh token and tries the read again once.
Other Dispatch HTTP 401 or 403 responses stop the probe at once.
The probe also refuses with `kind=shared-bearer` if `envoy_token_file` selects the shared Envoy bearer, or if `dispatch_token_broker` is not enabled.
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
