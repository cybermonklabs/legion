# Operator-launched controller

Under `controller: operator` the daemon launches no controller, under either runtime:
it has no process of the controller to start or resume, and it stops at boot the claim of one an earlier boot under `controller: daemon` launched ([Switching back](daemon-launched-controller.md#daemon-launched-controller)).
It holds the controller's record and reads the session's liveness from the Envoy role registry, and says when no controller is registered ([Controller liveness](the-controller.md#controller-liveness)).

**The operator token.**
`operator_token_file` in `legion.yaml` names a file holding one long random string (`openssl rand -hex 32`).
The Go daemon requires it under every runtime, because the operator routes that spawn and drive claims authenticate against it as well as the controller's (`operator_token_file is required: the operator routes that spawn and drive claims authenticate
against the bearer it names`).
It is also one of the credentials `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record` admit, which answer no caller without one ([Who reads the state](who-reads-the-state.md#who-reads-the-state)).
It is read once at boot, and is never an environment variable or a flag.

**The operator-side file.**
`legion controller start` reads a small file of its own, never the daemon's `legion.yaml`, whose loader would run both GitHub Apps' `private_key_command` on your machine and demand keys the controller never uses.
`deploy/kubernetes/daemon/controller.yaml.example` is the complete shape:
the same key names as `legion.yaml`, only the fourteen the controller needs (`project`, `daemon_url`, `operator_token_file`, `envoy_url`, `envoy_token_file`, `nats_urls`, `nats_nkey_seed_file`, `dispatch_url`, `dispatch_token_file`, `dispatch_token_broker`, `instructions`, `omp_invocation`, `omp_launch_prefix`, `state_dir`;
`nats_nkey_seed_file` is the Go CLI's alone, which the TypeScript CLI refuses as unknown).
Any other key is refused naming it and the example (`unknown key "runtime" in the
controller configuration; legion controller start reads only … — see
deploy/kubernetes/daemon/controller.yaml.example`);
`nats_urls` is required;
`dispatch_url` goes with exactly one Dispatch credential — `dispatch_token_file`, the bearer a file holds, or `dispatch_token_broker: true`, this machine's own identity traded at the secrets broker — and the load refuses the two together and either with no `dispatch_url`, while a `dispatch_url` naming neither is the start's refusal, since the loader reads no environment and only a trade proves the broker route (`dispatch_url is configured with no Dispatch credential: …`);
and relative paths resolve against the file's own directory, with no `~`.
The operator token and the NATS nkey seed each sit in a file only you can read (mode 0600):
a group- or world-readable one is refused naming the path and mode (`… is readable by its group or
others (mode 0640); chmod 0600 it`).
The daemon's read of either of its seeds holds a file it owns to the same rule, and lets the group read only a root-owned file, as a pod's kubelet-mounted Secret is ([Configuration](configuration.md#configuration)).

**Starting it.**
Run `legion controller start --config controller.yaml`, where `daemon_url` (or `--daemon-url <url>`, which replaces it) is the daemon's API as your machine reaches it.
In order, and keeping nothing until the daemon has answered, the command:

1. reads the file and refuses as above, the operator token file others can read included;
   then refuses a stdin that is not a terminal (``stdin is not a terminal: Oh My Pi would run headless
   print mode, …; run `legion controller start` at a terminal``), since given step 6's positional word with no terminal Oh My Pi runs headless print mode, which would run the start command only after step 3's mint had revoked the running controller;
   then a `dispatch_url` whose file names neither Dispatch credential, a blank or unreadable Envoy or Dispatch token file, a secrets broker that refuses this machine under `dispatch_token_broker` (which also refuses a machine proving no identity and a deployment naming no broker), a `nats_nkey_seed_file` that is blank, unreadable, readable by its group or others, or holds no nkey user seed, a missing or blank instructions file, and an Oh My Pi invocation that does not resolve;

2. reads the `repositories` block of the daemon's `GET /legion/v1/state` with the operator's bearer, and refuses a daemon that does not answer, a body with no `repositories` object, and a `live` entry that is not `owner/name`;
   an empty `live` list, or one whose every repository a role App is missing from, launches the controller all the same, its addressing naming the owners the review App is installed on, or saying it is installed on no owner, so the controller has no GitHub owner, while `legion state` names each repository a role App cannot work and why.
   Then it probes that Oh My Pi as the controller will run it, with `omp models`, which starts no session, and refuses a pi-legion it does not load, or one speaking another daemon API contract, loaded without pi-envoy or with a pi-envoy at another plugin interface version, or loaded beside the pre-split package;

3. asks `POST /legion/v1/controller/secret` with the operator token as `Authorization: Bearer` and the contract step 2 held the plugin to (`{"pluginContract": <N>}`).
   The daemon compares the token in constant time, then refuses a contract that is not its own with 409, naming both, before it mints anything, so a `legion` and a daemon from different releases never cut the running controller off.
   Otherwise it mints a fresh controller capability, which replaces the previous one and its registration and ends every controller grant: the last start wins.
   The answer also carries the daemon's `gates.design` as the list of steps it gates (`designGateSteps`, empty for a deployment that gates none), and an answer that names no list, or one naming a step that is not `criteria` or `spec`, is refused with a request to upgrade the daemon.
   It carries `watchedWorkflows`, an empty list because the daemon handles failed runs itself.
   A nonempty list from an older daemon still appears in the controller's prompt.
   If the daemon omits the field, the command asks for a daemon upgrade.

4. writes the secret 0600 under the local state directory (`state_dir`, by default `$XDG_STATE_HOME/legion/<project>-controller`), beside the `legion` launcher and the deployment instructions;

5. asks `POST /legion/v1/controller/github-credential` with the capability step 3 minted (`{"secret": <capability>}`).
   The daemon compares the capability's hash in constant time under its controller lock and answers the review App's read-only token for every owner that App is installed on that a repository of the project's live issues is of, each naming the project's live repositories of that owner and no other, and rendered as gh's two files (`owners`, each owner's `hosts` and `config`, `default`, the first owner, `app`, `expiresAt`, the soonest expiry, `renames`, the configured pairs the bundle routes a moved repository by, each `<owner>/<name>` as GitHub spells it, which a project configuring none answers without, and `installed`, the owner accounts the review App is installed on, lowercased and sorted, read with the bundle, which the first fetch names in the controller's addressing because `owners` cannot say it: a bundle also holds a directory for an owner a configured rename moved a repository away from, and none for an installed owner that no live repository of the project is of or whose lease GitHub refused), which the command writes as a gh bundle under `<state_dir>/gh`, one 0700 directory per owner and the pairs in the root's `renames.txt` (`hosts.yml` 0600 through a temp file and rename), printing `[legion] the controller's gh acts as the review App for owners
   <owners> (read-only) from <dir>; this process refreshes the tokens before they expire
   (<expiresAt>)`.
   While Oh My Pi runs, a goroutine re-fetches every minute, asking for the default the first answer named (`"default"` in the request), and rewrites only the owners whose `hosts.yml` changed, logging each change, failure and stop to `<state_dir>/github-credential.log` (never to the terminal, never a token);
   a 403 `INVALID_CONTROLLER_CAPABILITY` (a later start replaced the capability) or 409 `CONTROLLER_LAUNCHED` ends the loop, and the files last until the tokens' expiry
   — the loop's lifetime is Oh My Pi's, not the command's signal context.
   Against a daemon with no GitHub App (500 `GITHUB_TOKEN_SOURCE_UNAVAILABLE`) or whose review App is installed on no account (500 `GITHUB_OWNER_UNCONFIGURED`, `the review App is installed on no account, so the controller has no GitHub owner`; the code keeps its name for the clients already deployed), the command empties the 0700 `gh` directory, prints the line of that code, and runs no loop:
   `[legion] the daemon has no GitHub App to act as; the controller's gh acts as nobody` for the first, and `[legion] the review App is installed on no account, so the controller has no GitHub owner; the controller's gh acts as nobody` for the second, where the App exists.
   Any other failure of this fetch (unreachable, 403, 409, 502) exits 1 naming the route and the daemon's sentence, and Oh My Pi never starts:
   the mint in step 3 has already replaced the incumbent, as every post-mint failure does.
   Before step 3 the command finds the real gh its session's `gh` wrapper runs:
   the operator's `LEGION_GH_PATH`, or the first `gh` on its PATH that is not the state directory's own wrapper, and refuses to start with neither (`gh is not on PATH`) or when that first `gh` is a script, a `gh` wrapper of the operator's machine that would answer in place of the review App;

6. runs Oh My Pi interactive in the foreground (`omp_launch_prefix` and `omp_invocation`, one `--append-system-prompt` naming the file `<state_dir>/secrets/<controller claim>-<run>-system-prompt.md`, this run's own, which the command writes first and removes when Oh My Pi exits, and which holds the controller prompt, the daemon's `Design gate steps:` line, the project's repositories sentence and the deployment instructions, then the one positional word `/legion-controller-start`, no `--resume`, no `--mode rpc`) with the controller's environment (`LEGION_CONTROLLER=1`, `LEGION_ROLE=controller`, `LEGION_DAEMON_URL`, `LEGION_PROJECT`, `LEGION_STATE_DIR`, `LEGION_CONTROLLER_START_MESSAGE` (Oh My Pi runs the positional word once its startup is over and its TUI listens, and pi-legion's command of that name claims the controller and sends the message as the session's first turn, which the operator sees, can type during and can interrupt with Esc;
   it sends it once the controller is registered, right before the role claim and the live wake subscription, so the controller's first turn runs its start procedure deterministically, with nothing typed, rather than racing a card or a wake for the session's one first-turn slot
   — LEGION-392), its grant and secret files, `LEGION_GH_OWNERS_DIR` naming `<state_dir>/gh` (the bundle step 5 wrote), `GH_CONFIG_DIR` its default owner's directory (the bundle's root, empty, when the daemon has no GitHub App), `LEGION_GH_PATH` the real gh, with `GH_TOKEN`, `GITHUB_TOKEN` and `GH_HOST` emptied, so nothing inherited outranks the files, the Envoy and Dispatch endpoints, `PERSON_SIGNIN_TRADE=off` (the controller's own broker credentials trade this machine, never its operator's sign-in), and `NATS_NKEY_SEED_FILE` naming `nats_nkey_seed_file` when the file sets it) on top of the operator's own environment, less `NATS_DAEMON_NKEY_SEED`, `NATS_DAEMON_NKEY_SEED_FILE` and `NATS_DAEMON_SERVICE_TOKEN_FILE` (the controller is pane-side, and never gets the daemon's seed or its service token) and less `LEGION_BOOT_TOKEN` and `LEGION_BOOT_TOKEN_FILE` (a start from inside a Legion pane inherits that pane's, and the plugin takes a controller carrying one for a daemon-launched controller), and exits with Oh My Pi's exit code.

A refusal before the secret is written removes the directories made for the probe, so the state directory is as it was.

**How the daemon sees it.**
The session's pi-legion extension registers on `POST /legion/v1/claims/register` with the capability and takes the controller role.
The daemon records `controllerLocator: {runtime, external: true, sessionId, registeredAt}` (`legion state
--json`, `GET /legion/v1/state`), `runtime` being the daemon's own.
On every orphan sweep it reads `GET /v1/roles/legion-<project>-controller` from the Envoy listener with its bearer.
The controller is alive while the listener names the recorded session as the role's holder, which it does only for a session inside its own live window (`ENVOY_SESSION_LIVE_WINDOW`, 5 minutes by default); the daemon keeps no staleness window of its own to drift from it.
It is gone when the listener answers 404 for a role nobody claimed or for a holder it reports `gone`, when another session holds the role, and when a listener of an earlier release answers 404 naming no `holder_state` at all.
It is unknown, never gone, when the listener reports the holder `unresponsive` — past the live window but inside the gone horizon, its claim kept, which a session stalled under load reads as — and when the listener is unreachable, refuses with anything but a 404, or answers a body the probe cannot read.

**Re-running and failing.**
Running the command again mints a new capability and takes the role.
Closing the terminal leaves the project without a controller until you run it again.
Failures name what to fix:

- a wrong token: `<daemon_url>/legion/v1/state: the daemon answered 403: {"error":"Invalid state read credential: …"} — the
  operator token does not match the daemon's operator_token_file`, from the state read that comes before the mint, so nothing is minted;

- an unreachable daemon: `could not reach the Legion daemon at <daemon_url>: …; is the port-forward
  running? (never falls back to another address)`.
