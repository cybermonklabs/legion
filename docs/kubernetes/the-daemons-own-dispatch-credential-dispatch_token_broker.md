# The daemon's own Dispatch credential: `dispatch_token_broker`

`dispatch_token_broker: true` in `legion.yaml` ends the one Dispatch token that the daemon and every role it starts share (dispatch://INFRA-4425).
The daemon trades its own pod identity at the secrets broker for a token of its own, and each role in a pod that carries the exchange identity trades that identity for a token of its own session, so a launch into such a pod carries no Dispatch token.
Under `runtime: tmux` each Oh My Pi pane trades for a token of its own session too, under a registration its daemon writes (below).
A daemon that configures `dispatch_url` needs the setting: Dispatch takes a step's handoff record only from the issue project's own daemon, proven by the token it trades here.
So a daemon without `dispatch_token_broker: true` refuses to boot, under `runtime: tmux` as under `runtime: kubernetes`, and `legion config check` and `legion probe-image`, which run the same boot reads (`readBoot`), refuse its file the same way:

```text
dispatch_url is set but dispatch_token_broker is not true: Dispatch takes a step's handoff record only from the issue project's own daemon, proven by the token it trades at the secrets broker, so a daemon on the shared dispatch_token_file bearer can finish no step; set dispatch_token_broker: true, beside dispatch_token_file under runtime tmux (the bearer each Claude Code pane presents, where each Oh My Pi pane trades a session of its own) and beside runtime.kubernetes.agent_secrets.exchange_audience under runtime kubernetes
```

The shared bearer `dispatch_token_file` names is never the daemon's own credential.
The setting changes the Dispatch credential alone: the daemon and every pod present the Envoy bearer `envoy_token_file` names, unless the file is left out ([The daemon's own Envoy credential](the-daemons-own-envoy-credential-no-envoy_token_file.md#the-daemons-own-envoy-credential-no-envoy_token_file)).

Under `runtime: kubernetes` the loader takes the setting beside `dispatch_url` and `runtime.kubernetes.agent_secrets.exchange_audience`, and never beside `dispatch_token_file`.
Under `runtime: tmux` it takes the setting beside `dispatch_url`, and beside `dispatch_token_file` too unless `worker_backends` names Codex and no Claude Code.
It needs no exchange audience there, and the daemon's own Dispatch calls present only its traded token.
Each refusal names the setting.
Each Oh My Pi pane trades for a token of its own Oh My Pi session, proved with a key of its own: before the pane opens, the daemon registers that session and the key at the secrets broker under the box's machine identity (`POST /v1/oauth/exchange/pane-sessions`), and the pane is told `DISPATCH_TOKEN_BROKER=1` and `AGENT_SECRETS_MACHINE_IDENTITY=pane` in place of `DISPATCH_TOKEN_FILE` ([deployment.md](../deployment.md), "What a pane's Dispatch credential is").
A Claude Code pane still presents the bearer `dispatch_token_file` names.
The loader also requires the file of a tmux deployment with Oh My Pi alone, though no Oh My Pi pane presents it.
A pane inherits none of the daemon's machine identity (`AGENT_SECRETS_MACHINE_IDENTITY` and the names beside it; [deployment.md](../deployment.md), the `runtime.tmux` table), and the broker admits a pane's trade only under the registration its daemon wrote.
The local Dispatches of the e2e harness, the skill-scenario rig and the daemon package's tests each run a broker that mints the daemon's token on such a trade (`packages/dispatch/e2e/fake-broker.ts`, `packages/daemon/internal/daemon/scratch_broker_test.go`).
A tmux daemon that writes the deployed Dispatch needs a broker entry that fixes `legion-daemon:<PROJECT>` for its machine's identity; the google provider sets no `legion-status` today (`resolveDispatchTokenBroker`, `packages/daemon/internal/config/stage3.go`).
Its panes need that entry to name a person and to be no job entry: each pane's token acts for that person, and the broker refuses a pane registration under any other entry `403 MACHINE_REFUSED`.
The broker's `BROKER_PANE_REGISTRARS` must list that machine identity too: the broker refuses a registration from any other `403 PANE_REGISTRAR_NOT_LISTED`, and the daemon fails the start of a pane whose registration is refused, so until the list names the machine no Oh My Pi pane starts.
`legion config check` reads the configuration file, and the transition token's file where one is named, and needs none of the variables below, because the trade is the boot's alone.

A deployment that sets it also gives the daemon these:

- **The daemon's own pod** carries a projected token of the daemon's ServiceAccount for the broker's exchange audience, `BROKER_EXCHANGE_K8S_AUDIENCE`, which is the audience `exchange_audience` names.
  The pod sets `AGENT_SECRETS_URL` to the secrets broker's URL, `AGENT_SECRETS_MACHINE_IDENTITY` to `kubernetes`, and `AGENT_SECRETS_MACHINE_TOKEN_FILE` to the path of that projected token.
  The daemon reads the three from its own environment, as every machine client of the broker reads them (`cipherclient.MachineIdentity`, `packages/envoy/internal/cipherclient/environment.go`), and does not read `runtime.kubernetes.agent_secrets.url` for its own trade.

- **The secrets broker** lists the daemon's ServiceAccount in `BROKER_EXCHANGE_ACCOUNTS` with an entry that names the daemon's project, a person and the fixed session `legion-daemon:<PROJECT>`:
  `<the daemon's ServiceAccount>=<PROJECT>=<person>=legion-daemon:<PROJECT>`.
  The person in the entry must have permission to read the project in Dispatch.
  Dispatch refuses a write to a target that resolves to no project or to nothing (`403 PROJECT_SCOPE`), and every write the daemon makes as `legion-daemon:<PROJECT>` with a token of another session (`403 ACTOR_SESSION_MISMATCH`).
  The project that the entry names does not limit the token's writes to that project.
  An entry that fixes its session needs no pod-session registration.

- **Dispatch** decides broker tokens (`DISPATCH_AGENT_SECRETS_URL`, [The Dispatch identity the broker can issue](the-dispatch-identity-the-broker-can-issue.md#the-dispatch-identity-the-broker-can-issue)), and its `DISPATCH_PROOF_ORIGINS` names the in-cluster address that every daemon and pod calls it at, where that address is not the origin of `DISPATCH_SERVER_URL`.
  A client with a broker login signs each DPoP proof for the URL it calls, and a client with token files signs the origin of `DISPATCH_PUBLIC_URL` where that is set ([For agents](https://cybermonklabs.github.io/legion/dispatch/for-agents/)); Dispatch refuses a proof for an origin that its settings do not name (`docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md`, "Bearer credentials").

- **No providers Secret key gives a pod a Dispatch token**: `provider_keys` names neither `DISPATCH_TOKEN` nor `DISPATCH_TOKEN_FILE`.
  A role in a pod that carries the exchange identity is told `DISPATCH_TOKEN_BROKER=1`, and its `legion worker-shim` then refuses to start, naming the key and its file, when its `--provider-env-dir` holds either key (`ReadProviderEnv`, `packages/daemon/internal/shim/config.go`).
  Without that refusal the shim would export the key into the agent's environment as the shared bearer the setting takes away.

- **A project at work keeps the shared token** mounted in the daemon's pod, and `dispatch_token_transition_file` names that file (below).

**The boot.**
The daemon makes its first trade at boot, before it opens its store, for a token of the session `legion-daemon:<PROJECT>` (`tradeBrokerCredential` and `dispatchCredential`, `packages/daemon/internal/daemon/daemon_credentials.go`).
Then it reads `GET /api/v1/whoami` with that token.
After checking the identity in that answer, the daemon checks project access with `GET /api/v1/projects/{key}/legion/daemon`.
Dispatch must return JSON `null` if the project has no daemon setting, or a daemon setting that names the requested project.
It waits out a broker or a Dispatch that does not answer, and no boot budget bounds that wait.
From then on every Dispatch call of the daemon carries `Authorization: DPoP <token>` and a proof of the call's URL.
Once the boot's credential checks pass (`settleCredentials`), the daemon renews its token in the background, with no restart (`renewBrokerCredential`): it trades again when the boot's token comes due, five minutes before it expires or halfway through the life of a token that lives less than five minutes, and likewise for each token after it.
It asks a broker that does not answer again from 15 s, doubling to 5 minutes, and meanwhile each Dispatch call presents the token in hand, without waiting on that trade, until 10 s before the token expires (`cipherclient.NewTokenTransport`).
Only a call that finds no token good for that long trades for one itself.
After a `503` with `Retry-After`, which the broker answers while it cannot read the discovery document or the key set of the token's issuer, no trade goes before that wait, read as at most a minute, has passed: the renewal waits the longer of its own step and the wait, and a call with no unexpired token in hand waits the wait out within its own deadline.
A refusal that no retry cures stops the renewal, logged at Error as `legion daemon's broker credential renewal stopped` with the `session` and the `error`, and each call then trades for itself.
After a Dispatch answer of `401 BROKER_TOKEN_NOT_ACTIVE` the daemon drops that token, so the next call trades again.
After the boot, a failed trade is a failed Dispatch call that sent nothing, and the outbox waits it out as it waits out a Dispatch outage.
The boot refuses, in words that name the cause:

- an identity variable that is missing: `AGENT_SECRETS_MACHINE_IDENTITY` unset, `AGENT_SECRETS_MACHINE_TOKEN_FILE` unset beside it, or `AGENT_SECRETS_URL` unset;

- a trade the broker refuses for good (`cipherclient.RefusedError.Permanent`), in the broker's words.
  The boot logs any other failed trade and tries it again, after a broker's `503` with `Retry-After` no sooner than that wait;

- a `whoami` answer whose session is not `legion-daemon:<PROJECT>`, whose project is not the daemon's, or whose owner is `null`.
  The session refusal names the `403 ACTOR_SESSION_MISMATCH` that Dispatch would answer every write of the daemon's with.
  The project refusal says that the token's project is not the daemon's, which is a fault of the exchange entry.
  The owner refusal says that an exchange entry that names a project names the person it acts for.
  Each refusal says to fix the daemon's `BROKER_EXCHANGE_ACCOUNTS` entry.

- a `404 PROJECT_NOT_FOUND` on the project read.
  The error names the project and the person from `BROKER_EXCHANGE_ACCOUNTS` before the daemon lists any issues.
  Check that the project exists and that this person can read it.

The boot logs one line that names the credential, and never a token: `legion daemon's Dispatch credential`, with `credential=broker`, the `session` and, where one is named, `transitionFile`.
A daemon without `dispatch_url` makes no Dispatch call, trades nothing for Dispatch and logs no such line.

**The launches.**
A launch into a pod that carries the exchange identity carries no Dispatch token: not in the launch's Secret, not in the start command its launcher gets, and not in the environment of a role or of the daemon-launched controller.
Its role is told `DISPATCH_TOKEN_BROKER=1` and no `DISPATCH_TOKEN_FILE`, and its `dispatch` command and plugins trade the pod's exchange identity at the broker for a token of the role's own session (`dispatchSettings`, `packages/envoy-client/src/dispatch-config.ts`).
The trade proves the role's own agent-secrets key, `$AGENT_SECRETS_KEY_DIR/key.pem`, which the role's pod-session registration names.
A key file that cannot be read, or that holds no P-256 key, fails the trade, naming the key's directory by `AGENT_SECRETS_KEY_DIR` and never its path, and no fresh key takes its place (`packages/cipher-client/src/environment.ts`).
An Oh My Pi role in such a pod runs under a session id the daemon chose, as a Claude Code role does ([Operator configuration](operator-configuration.md#operator-configuration), under `exchange_audience`).
The worker image's half of this is daemon API contract 275, so the boot gate and `legion probe-image` refuse a worker image built from an earlier contract.

**The transition file.**
A pod's volumes are fixed when the pod is created, so a pod built before the setting carries no exchange identity, and its roles have nothing to trade until the pod is replaced.
`dispatch_token_transition_file` names a file that holds the shared Dispatch token for those roles, and the loader takes it only beside `dispatch_token_broker: true`.
The daemon reads the file at boot and never calls Dispatch with it.
A launch into such a live pod carries the transition token as every launch carried the shared token before: as `DISPATCH_TOKEN` in its start command, which its role reads through `DISPATCH_TOKEN_FILE`, and with no `DISPATCH_TOKEN_BROKER`.
A launch into a pod that carries the exchange identity never carries it, with the file named or not.
A launch never replaces such a pod.
A launch that needs the exchange identity waits, and its wait opens the pod's update round (`awaitsPodRound`).
The drift breaks the pod (`exchange_identity`).
An update limit or an unready cache the replacement needs can hold back the round's opening.
When the round replaces the pod, ordinary workspace reads do not keep it.
With the transition file named, and with `envoy_token_file` named too, the exchange identity's drift is of a kind that drains (`exchange_identity_served`): the pod's roles keep working under the drift, no update round opens for it, and the pod keeps working until it is next made ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
A launch that needs the pod's own identity, a Codex role's or an Oh My Pi role's under `capture_session_evidence`, is still refused there, and it waits.
Its wait opens the pod's update round only where the pod also has a difference that breaks it, such as another enrollment (`movedEnrollment`), or one of a kind that a start waits on, such as a missing slot of the issue's plan ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
A daemon that holds no Envoy bearer (no `envoy_token_file`) refuses a launch into a pod that carries no exchange identity whatever transition file Dispatch has, since its role would hold no credential for the listener ([The daemon's own Envoy credential](the-daemons-own-envoy-credential-no-envoy_token_file.md#the-daemons-own-envoy-credential-no-envoy_token_file)), so there that pod's drift breaks (`exchange_identity`) and the round that such a launch opens replaces it.
A pod whose exchange token differs from the one a pod built now projects only in its lifetime still trades (`carriesExchangeIdentity`), and its drift drains too, with the file named or not.

With no transition file named, a launch into a live pod that carries no exchange identity is refused before anything of the pod is touched: `pod <name> carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it` (`runtime.ErrAwaitingPodRound`).
The supervisor charges the claim nothing.
It logs `supervise: this start waits for its pod's update round; trying it again every minute, charging nothing` at Warn at the first refusal, and starts the same launch again every minute until the pod it finds carries the identity.
An update round can take hours, so a project at work names the transition file for the move.

While the claim waits, it records no process, and its machine keeps the refused pod in the daemon's memory (`supervise.Claim.AwaitsPod`).
The pod-update sweep reads that pod as the claim's pod, as it reads the pod of a claim with a process (`podLocator`, `groupPod`).
So the update round opens over that pod even when no process of the issue runs in it.
Without that pod, a waiting claim that is its issue's only claim would get no round and would wait for ever.
The daemon records the round on the claim, with a session or without one (`postedClaims`).
The round asks the claim nothing and waits on no answer of it, because no process of the claim can answer (`waitingClaims`).
Where no claim records a process in the pod, the daemon replaces the pod through the waiting claim when the round ends (`podProcess`).
The claim's next try, within a minute, starts in the new pod, which carries the exchange identity.

A waiting claim's work may be on the pod's disk if one of its agents registered a session there, even if that process has since died or the claim has lost its session.
It may also be there if an earlier pod mounted the same kept volume and the claim has a session or a pod in its set ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), `workOnRoundPod`).
So where such a claim had not answered the round, the daemon names it as having lost what it did not push, with a session now or with none.
A waiting claim whose work cannot be on the pod's disk is named nothing: a role that never ran an agent and is refused for the pod with no session, one that a project's pause stopped and that never ran an agent, and, where the store does not mark the pod's disk as holding work from before the pod, one whose session an agent registered in another pod only.
The replacement's Info line, `supervise: the pod of this update round is replaced and the round is over`, names under `waitingOnThePodNotWaitedFor` each waiting claim that had not answered and whose work may be on the pod's disk, whether or not it records the round (`unwaitedOnThePod`).
The architect's `workspace-taken` notice names such a claim only where it records the round, and who reads the workspace before the replacement turns on whether a process of another claim runs in the pod (`lostWaitingClaims`):

- Where no claim records a process in the pod, the sweep replaces the pod through the waiting claim, or the claim's own next try replaces it first where nothing holds the pod (`roundPodEndsAtLaunch`).
  No role process runs in the pod, so the pod's launcher reads the workspace before either replacement (`readPodWorkspace`), and never the waiting claim.
  Where the replacement is made over a read that found work or failed, the notice names each member of the round that had not answered and whose work may be on the pod's disk, such a claim among them (`lostClaims`).
  That holds where a claim's own try replaced the pod, of that claim and of any other member: by the next sweep such a member can record a process in the new pod, and a session once its new agent registers there, and the notice names it only where its work may be on the disk of the pod that went.
  Where no member is left to name, as where the sweep replaces the pod through a waiting claim with no session that is its issue's only claim, the notice names no role.

- Where a process of another claim runs in the pod, the claim's next try cannot replace the pod, since a launch keeps a pod that a claim records a process in (`keepAtLaunch`).
  The sweep replaces the pod through that process, which reads the workspace first.
  Where the replacement is made over a read that found work or failed, the notice names that claim beside the claims the round did not wait for (`notAskedToPush`).

With no transition file named, the drift of a pod that carries no exchange identity breaks the pod (`awaitsPodRound`): every launch into it is refused, so a keep of the pod could leave a waiting claim that is its issue's only claim with no way to run again.
Its round replaces the pod after the read of its workspace whatever the read finds, but for an unused disk that a project's pause holds ([Pausing a project](pausing-a-project.md#pausing-a-project)), and tells the issue's architect what the read found ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).

Where the pod goes before its round is over, the daemon's comment on the issue that the pod went names such a claim by the same rule, with the other members that had not answered and whose work may be on the pod's disk (`lostClaims`).
That holds where the pod is recreated from the issue's Sandbox without the exchange identity, and the runtime refuses each claim's retry again for the pod in its place: a role that never ran an agent and is refused for the pod that went with no session is named for it nothing, whatever pod it waits on by then.
Where the work of no member that had not answered may be on the pod's disk, the end logs `supervise: the pod of this issue's update round is gone, and each member of the round that had not answered ran no worker in that pod; nothing was lost and the round is over`, naming those members under `ranNoWorkerInPod`, and writes nothing on the issue.

The set of pods each claim's agents registered in is in memory only ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
After a daemon restart, a claim's machine reads no pod of it from the stored claim.
Where the stored claim shows a session it held, now or abandoned (`supervise.Claim.Abandoned`), the set is unknown, and the ends name the claim where it had not answered, as an earlier release named every member that had not answered: with a session or with none, also while it waits on the round's pod and also where it records a process in the pod in its place by then.
A stored claim whose registered agent runs in a pod always shows the session that agent registered, so the ends name that claim for every pod where it had not answered.
So after a restart the daemon errs towards naming a role, never towards hiding a loss.
Where the stored claim shows no session, the machine knows the claim registered nowhere before the restart, and the ends name it for no pod it has not registered in since, unless that pod's disk holds work from before the pod and the claim has a session or a pod by the end.

The daemon keeps the waiting pod in memory only.
After a daemon restart, the claim gets the pod back only at its next refused launch (`startWaitsForPodRound`).
The restarted daemon starts that launch after the boot's orphan sweep, at the turn its wake pacing gives the claim (`relaunchUnfinished`).
In a restart of many pods, that launch can come more than a minute after the boot.
A sweep before it does not find the pod through that claim.

Each launch that carries the transition token logs `sandbox: a launch into a pod with no exchange identity carries the transition Dispatch token` at Warn, naming the claim, the pod, `transitionLaunches` and `liveLaunchesWithDispatchToken`.
Under the setting the daemon also logs `sandbox: live launches carrying a Dispatch token`, with its `count`, each time that number moves.
`legion state --json` carries the same numbers under `dispatchCredential`, which a daemon serves only under the setting:

- `session`, the session of the daemon's own Dispatch calls, `legion-daemon:<PROJECT>`;

- `transitionLaunches`, the launches since this boot that carried the transition token, and `lastTransitionLaunchAt`, when the latest of them was sent, `null` before the first;

- `liveLaunchesWithDispatchToken`, the live generations whose start carried a Dispatch token, whichever daemon started them;

- `liveLaunchesComplete`, whether that count holds the current generation of every claim.
  A restarted daemon learns the generations an earlier daemon started only as it reads each claim its reconciliation adopted, so until then it reports `false` and the count can read low.
  A claim whose generation it cannot read running, such as one whose launcher has not reconnected, keeps it `false`.
  It can read `true` for a short time while a process that its claim has let go still holds a token: between a relaunch's start and the earlier process's stop, or after a daemon stopped in the middle of a launch.
  The claim's next launch stops that process.
  Until then, a project whose proven sessions are on in Dispatch refuses the writes that process makes with the shared token.

Remove `dispatch_token_transition_file` once `liveLaunchesWithDispatchToken` is `0` and `liveLaunchesComplete` is `true`, and keep `dispatch_token_broker: true`.
A generation started with the shared token keeps it until the generation ends, whether or not a new launch goes into its pod, and the launcher deletes the token's file with the generation.

**The controller's status, P0 and settings writes.**
At each registration, capability mint and boot, a broker-enabled daemon publishes `status_session` on `PUT /api/v1/projects/<KEY>/controller`.
Dispatch uses that registered session to authorize the controller to reopen closed children where the parent status rule applies.
Unregistering the controller clears both bindings.

`controller_p0: true` in `legion.yaml` also publishes the session as `session`, which lets the controller make work in its own project priority zero without the `p0` scope.
The same binding lets it write one of its own project's four project settings (`default-assignee`, `proven-sessions`, and its architecture and spec sources) without the `settings` scope; it writes no deployment setting and no other project's setting this way.
With the setting off, its default, the daemon sends `session: null` and the controller can neither make work P0 nor write a setting without those scopes.
Turning the setting off takes effect at the next daemon boot without revoking the controller's status authority.
A daemon without `dispatch_token_broker` publishes neither binding.
A controller that presents the shared bearer `dispatch_token_file` names, as a Claude Code pane does under `runtime: tmux`, proves no session: Dispatch holds its settings and P0 writes to the scopes of its token.
Ticking `settings` and `p0` on that bearer lets every pane that presents it write the deployment's settings and make work P0, and where the file holds a shared agent token there is no box to tick.
So tick the two scopes only on a token that the controller alone holds, the `dispatch_token_file` of an operator-launched controller's own file ([Operator-launched controller](operator-launched-controller.md#operator-launched-controller)), never the panes' bearer.

Complete the Dispatch rollout before deploying daemons that publish `status_session`.
An older Dispatch server ignores `status_session` and does not grant P0 if `session` is null.
After rolling out Dispatch, boot the publishing daemon to send a fresh revision before listing the project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS` or enabling another rule that uses the status binding.
Before falling back to a daemon that does not publish either binding, stop its publisher and clear both with `PUT /api/v1/projects/<KEY>/controller` and `{"session":null}` as a person.
After a Dispatch image rollback and roll-forward, clear the controller as a person the same way, or restart the broker-enabled daemons, before listing a project.
The older image never updates `status_session`, and the newer image ignores a republish at the same revision, so the stored binding can name a session the daemon no longer publishes.
