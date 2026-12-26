# Rolling out the release that requires a credential of each state read

Roll it out in this order:

1. **A read-only token per project.**
   Make one long random string per project (`openssl rand -hex 32`), never the operator's, and keep it in Secret Manager.
   Mount it into that project's daemon pod and name the file as `state_token_file` in its `legion.yaml`.
   A daemon of an earlier release refuses the unknown key, so write the key with the daemon release (step 4), and mount the file first.

2. **The Dispatch release, with `legionStateTokens`.**
   The `envoy-infra` Dispatch component's `legionStateTokens` mounts each project's token as the file of its key under `/var/run/secrets/legion-state-tokens`, the directory `DISPATCH_LEGION_STATE_TOKEN_DIR` names, and the intake's whole read presents it.
   Each entry's `stateUrl` is the project's daemon URL as its Legion daemon setting names it, and Dispatch presents the token to that URL alone (`DISPATCH_LEGION_STATE_TOKEN_URLS`), since callers who may not hold the token can write the setting; a read of a setting that names another URL fails, and its log line names both URLs.
   A daemon of an earlier release ignores the header, so this release reads it as before.
   The mount is written when a Dispatch pod starts, and the component's cluster turns on no Secret Manager rotation, so after a later rotation of a token restart that project's daemon and then Dispatch; between the two restarts, Dispatch's reads of that daemon answer the 403.

3. **Every other reader of the state sends a credential.**
   A script or dashboard that reads `GET /legion/v1/state` or an issue's record with `curl` sends a bearer, as `scripts/e2e/multi-repo-acceptance.sh` sends the file `LEGION_E2E_DAEMON_TOKEN_FILE` names.
   An operator runs this release's `legion`, whose `legion state` and `legion controller start` present the operator's bearer; a `legion controller start` of an earlier release stops at the 403 before it mints anything.
   A daemon of an earlier release ignores the bearer, so these readers can move first; until one moves, it answers the 403 from step 4 on.

4. **The daemon release, with the worker image built from it.**
   Pin the daemon's image and `runtime.kubernetes.image` to this release together: the image probe refuses a worker image whose `pi-legion` declares another daemon API contract, and the worker image's own claude-envoy is the plugin a Claude Code role runs.
   Add `state_token_file` to each project's `legion.yaml` in the same change, naming the file step 1 mounted.
   The daemon refuses a state read without a credential from its first request.
   A role on an earlier plugin reads its record with no credential, so until it runs this release's plugin it cannot complete a step: the record read that comes before each `handoff_complete` answers the 403, and so do its `read_record` and the controller's `read_state`.
   Such a role can still push its work and answer an update round, since the plugin's `ready_for_update` reads no state and sends its answer when its record read is refused, leaving out only the branch head.
   The stale-plugin lane relaunches an Oh My Pi role onto this release's plugin, because the role registered with a contract below this release's.
   No relaunch reaches a Claude Code role's plugin, which is the claude-envoy of the worker image its pod was made from, so this release raises the daemon API floor to its own contract entry (`DaemonAPIFloor`, [Contract discipline](contract-discipline.md#contract-discipline)).
   Every issue pod made before this release records a contract below the floor, or none, so its drift read gives it the floor kind, which breaks, and the pod-update walk opens an update round over it, whatever backend its roles run on.
   The two pod update limits, the project's pause, and repository cache readiness can hold an opening.
   Each round asks the pod's roles to push their work and answer, and decides the pod's replacement once every role it asks has answered, no turn runs and no role reports running background work, or at the round's effective bound, `pod_update_grace_minutes` (30 by default) after it opened, including time while the project is paused, whatever the roles did.
   The bound limits the wait for the roles, not the wait for the replacement's repository cache ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
   The floor kind breaks the pod, so work a role has not pushed by then goes with the pod's disk, unless that disk is a kept volume ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
   The pod that replaces it is made from `runtime.kubernetes.image` and records this release's contract, and its roles resume their sessions on this release's plugin, a Claude Code role on that image's claude-envoy.
   A Claude Code role therefore completes no step from the daemon release until its pod's round has replaced its pod.

**Rolling back.**
The daemon of the release before answers every caller, credential or none, and ignores `Legion-Claim`; it refuses `state_token_file` as an unknown key, so remove the key from `legion.yaml` before you roll the daemon back.
Dispatch's token mount can stay.
The pods this release made record a contract above the earlier daemon's, so its floor gives them no round.
