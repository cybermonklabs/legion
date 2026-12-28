package api

func DaemonAPIFloor() int { return entryNumber(oneCallCompletionContract) }

const DaemonAPIFirstFloor = 293

// 8: secrets broker enrollment -- AGENT_SECRETS_URL and AGENT_SECRETS_KEY_DIR on an enrolled pod's worker
// container, and the shim's hello2.
//
// 9: secrets broker machine login -- the daemon's own agent-secrets machine login state
// (agentSecretsLogin) on GET /legion/v1/state.
//
// 10: LEGION-208 -- POST /legion/v1/roots/close, the Go legion tool's close_root.
//
// 11: LEGION-208 -- legionAppLogins on POST /legion/v1/gh-token, each Legion role App's login keyed by
// its App role.
//
// 12: LEGION-223 -- one daemon: the manifest field is renamed `legion.daemonApiVersion`, `legion
// probe-image` takes `--daemon-api-version` and its OK line ends `daemon-api-version=<N>`, and no
// pane or pod carries the variable that chose between two daemons' clients. `POST
//
// 13: LEGION-583 -- the claim form of `POST /legion/v1/grants` takes an optional `push` bool,
// true only for a bash command the plugin judges to run `legion push`: such a grant lives
// `credential.pushTTL` (5 minutes) rather than the ordinary `ttl` (60 seconds), since jj's own
//
// 14: LEGION-592 -- the daemon-launched controller (`controller: daemon`): a Sandbox pod's worker
// container may carry `LEGION_CONTROLLER=1` beside `LEGION_BOOT_TOKEN_FILE`, which the plugin must
// answer by registering on `POST /legion/v1/claims/register` with the launch's boot token and
//
// 15: LEGION-462 -- a Sandbox locator on GET /legion/v1/state addresses one role process in its
// issue's shared pod: the issue Sandbox's name, the pod's uid, the role container and the process
// generation, with the incarnation `<pod uid>/<generation>`.
//
// 16: LEGION-578 -- api.State gains `capabilities`, the deployment's capability report
// (capabilities.Deployment.Report): one row per capability of the table, each `present`,
// `installed`, `unchecked`, `live`, `withheld`, `decided` or `open`, an open row carrying the
//
// 17: LEGION-588 -- the role prompts the daemon embeds name the `dispatch` command an agent runs in
// its shell, which the Envoy plugin puts on the pane's PATH, rather than the `dispatch_*` tools it
// no longer registers: a daemon and a plugin from either side of that change would hand agents
//
// 18: LEGION-632 -- each issue's pod is independent, on a volume of its own, so the pod's
// `workspace-init provision` container no longer carries `LEGION_REMOVABLE_WORKSPACES` (the
// removable-workspaces pass is gone with the shared tree volume), nor
//
// 19: LEGION-631 -- each role's GitHub App token is a file its plain `gh` and `git` read, never a
// grant the plugin redeems: the three credential routes, `POST /legion/v1/gh-token`,
// `POST /legion/v1/git-credential` and `POST /legion/v1/provisioning-credential`, and
//
// 20: LEGION-668 -- the controller holds the review App's GitHub token like every role: `POST
// /legion/v1/controller/github-credential` is the route `legion controller start` fetches the
// controller's gh files from and refreshes them over, with the controller capability. The
//
// 21: LEGION-663 -- every Legion session reports the six live capability rows with its ready, and
// the daemon renders them from those reports. `claim.RegisterResponse` gains `promptAgents`, the
// sorted names of the task agents the role's prompts dispatch, which the session's subagents check
//
// 22: LEGION-618 -- the daemon logs in to the secrets broker with its own Kubernetes ServiceAccount
// token, which no person approves, so GET /legion/v1/state's `agentSecretsLogin` loses `code` (no
// confirmation code exists any more) and its `state` is `none`, `issued` or `failed`. A 21 plugin's
//
// 23: LEGION-670 -- api.State gains `strandedClaims`, every claim nothing will wake
// (workflow.Stranded): a suspended or failed worker of its issue's phase, or tree architect, in a
// tree that runs, each named by its issue, role and state. Never null, so a plugin built before it
//
// 24: LEGION-164 -- pluginContract on the claim views (api.ClaimView, api.OperatorClaim) and the
// controller locator (api.ControllerLocator), always emitted, 0 meaning no contract recorded; the
// stale-caller refusals (409 naming both contracts). A 23 plugin's strict reader refuses a state
//
// 25: LEGION-636 -- `source` on a deployment row of `api.State.capabilities`, "configuration"
// (what legion.yaml alone decides) or "boot" (what boot measured), always emitted there; absent on
// every other row. `installed` leaves the status set: no row has awaited a pod launch since
//
// 26: reserved for sjawhar/legion#1999 (LEGION-694) by 27 below while that branch was open; no
// release declares it, since that branch landed at 28 once releases had declared 27 without its
// field. A gap, left so the history reads as it happened.
//
// 27: sjawhar/legion#1986 -- a pod's `workspace-init provision` command names the repository's
// default branch, `--default-branch <name>`, which it requires: an image whose `legion` was built
// before 27 exits 2 on the unknown flag in every new issue pod's init container, so the daemon's
//
// 28: LEGION-694 (sjawhar/legion#1999) -- api.State gains `heldOutboxRows`, every due lifecycle
// outbox row held behind its issue's running lifecycle row (record.Store.HeldRows), each with its
// id, kind, issue, how long it has waited and the row it waits on. Never null, so a plugin built
//
// 29: sjawhar/legion#1998 -- under runtime.kubernetes.agent_secrets the daemon-launched
// controller's pod carries AGENT_SECRETS_URL and AGENT_SECRETS_KEY_DIR and its shim the three
// agent-secrets flags, as every workflow role's does, so its `slack_post` is granted the Legion
//
// 30: sjawhar/legion#1986 (per-owner credentials) -- every pane and pod holds a gh bundle, one
// directory per GitHub owner of the project under LEGION_GH_OWNERS_DIR, GH_CONFIG_DIR its issue's
// owner's (write) and every other owner's read-only, with LEGION_GH_PATH the real gh the `gh`
//
// 31: sjawhar/legion#1986 (the issue's repository) -- an issue's record carries the repository it
// targets and that repository's default branch, taken from Dispatch's resolved_repo and GitHub
// when the daemon first records it: `GET /legion/v1/state` and `read_record` answer `repo` and
//
// 32: sjawhar/legion#1986 (the repository cache) -- the daemon runs one repository cache pod per
// served repository, whose one container is the image's `legion workspace-init cache`, and every
// issue pod's `workspace-init fetch` is told its repository's cache (`LEGION_REPOSITORY_CACHE_URL`)
//
// 33: LEGION-781 -- the architect accepts before the merge, the merge closes the issue, and the
// production check is work after the close. The phase enum gains `accepting` (between `reviewing`
// and `retro`, the architect's `sign_off` phase, a backward target too) and loses
//
// 34: cybermonklabs/legion INFRA-31 -- the roles of an issue share one scratch on the issue's volume,
// `/legion/scratch` (scratchRoot), and the values `mainEnvironment` sets name its directories:
// every role container of a pod, a workflow role's and the controller's, is told the same
//
// 35: LEGION-791 -- api.State gains `settings`, the daemon's resolved legion.yaml with every
// credential, credential source and credential file path left out and a URL's userinfo masked as
// `xxxxx@`, keyed as the file is. Required, so a plugin built before it refuses the state and the
//
// 36: INFRA-229 (cybermonklabs/legion) -- `api.PullRequestView` gains `state`, the pull request's
// `open`, `merged` or `closed`, always emitted: an architect's acceptance is now refused while an
// issue beneath it is still in the workflow and a merged root's close waits for the rest of its
//
// 37: cybermonklabs/legion INFRA-80 -- an issue's disk dies with its pod: the pod's one volume is a
// generic ephemeral volume the pod itself owns (issuePod.disk), which the kubelet creates
// with the pod and deletes with it, so an issue's Sandbox owns no volume claim template and a
//
// 38: cybermonklabs/legion INFRA-225 -- Legion starts no issue that waits on an unfinished Dispatch
// issue, and says what it is waiting for. `api.Admission` gains `blocked`, required: every root
// and every child Legion is waiting to start, by issue key, each `{issue, blockedBy}` with the
//
// 39: INFRA-208 -- an issue pod is one container, `roles`, whose PID 1 is one `legion launcher`
// serving every workflow role (`--roles-dir /var/run/legion/roles` and one `--role` per role), each
// role's generation started in namespaces of its own by `legion launcher role-init`; each role's
//
// 40: a root whose architect asked a person a question and handed the turn back gives its
// admission slot up in the new phase `awaiting_person`, and its strict state issue view gains
// `waitingOn`: `kind` `ask` with the question's `ask`, or `gate` with `gateVersion` and
//
// 41: `legion controller start` passes `/legion-controller-start`
// (daemon.ControllerStartCommand) on the operator's Oh My Pi command line, and pi-legion sends the
// controller's start message from that extension command rather than from session_start: Oh My Pi
//
// 42: a worker's environment gains the four LEGION_STALL_* numbers under both
// runtimes (`internal/daemon/specs.go` merges each one the daemon holds into `spec.Env`, which a
// pane's `-e` pairs and a pod launcher's start command carry verbatim), and a Claude Code role
//
// 43: api.State gains `consumers`, the lag of the daemon's three durable consumers
// (api.ConsumerLagView), read from NATS after the state's transaction commits: each consumer's
// `name`, `waiting` (JetStream's NumPending plus NumAckPending), `oldestAt` and
//
// 44: a Claude Code role's start command and pane no longer carry
// CLAUDE_CODE_DISABLE_BACKGROUND_TASKS; CLAUDE_CONFIG_DIR and CLAUDE_CODE_DISABLE_CRON stay, and
// the name is no longer the runtime's, so an operator's `runtime.kubernetes.pod.env` and
//
// 45: sjawhar/legion#2354 -- a phase's handoff is a record on its Dispatch issue, which the
// worker writes with `dispatch handoff-write` under its own session, rather than a committed
// `.legion/<KEY>/<phase>.json`. `api.HandoffCompleteRequest` gains `handoffId` and
//
// 46: INFRA-484 -- the update round, which replaces a pod only once the work on it is pushed.
// `POST /legion/v1/claims/ready-for-update` is a new claim route in the shape of `claims/ready`
// (`claim.ReadyForUpdateRequest`: `claimToken`, `sessionId`, `secret`, `generation`, `round`, and
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 48: an idle issue pod is released, so a plugin tells the daemon what its session is doing and a
// released claim is a new suspension source. Each session reports its activity to the daemon on
// POST /legion/v1/claims/activity, authenticated by its claim as `claims/ready` is: whether it
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 49: INFRA-1101 -- the memory group of an issue's tree on `GET /legion/v1/state`. Every issue
// record of the state gains `memoryGroup` (`memory` or `none`), `memoryDrawMode` (the project's
// `projects.<KEY>.memory.mode` in force at the draw) and `memoryDrawnAt`, the three absent
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 51: dispatch://INFRA-980 -- the admission cap counts the issues at work rather than the trees,
// so `api.Admission` on GET /legion/v1/state changes shape with it. `active` and `waiting` name
// issues, a child as much as a root: a tree with three working children holds three slots, and a
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 52: INFRA-1307 -- a pane is told the issue key it stamps into its commits, LEGION_ISSUE_TRAILER:
// the claim's own issue when `projects.<KEY>.commit_issue_trailer_repos` names the repository the
// launch works, among the repositories Dispatch maps to the project, and set on no other pane, so
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 53: INFRA-976 -- the daemon spreads the wakes it causes at the pace its operator set
// (`legion.yaml`'s `worker_wakes_per_minute`, default 8, and `worker_wake_burst`, default 1, which
// the settings carry as the two numbers they are), and `api.State` gains `wakesWaiting`, the wakes
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 54: INFRA-809 -- the project decides whether a merge that closes an issue opens a production
// check and who works it (`projects.<KEY>.production_check`, `off` or `tester`), and the checking
// agent names its own next look. `api.CheckView` gains `role`, the role the check records as the
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 55: INFRA-1272 -- the design gate is a list of steps a deployment declares, and the issue
// record of `GET /legion/v1/state` gains `gatedSteps`, one entry for each step the deployment
// gates, in the order it gates them (`api.GatedStepView`): the `step` (`decisions`, `criteria` or
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 56: dispatch://INFRA-1480 -- `api.StrandedClaim.state` on `GET /legion/v1/state` may now be
// `retired` as well as `suspended` and `failed`, because `workflow.Stranded` now reports a retired
// claim that owns the phase its issue's worker works: only a start of that phase relaunches such a
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 57: dispatch://INFRA-1274 -- every claim view carries `step`, what the daemon last saw that
// claim's agent do: `at`, when the daemon received that step, `turnStartedAt`, when the turn it
// belongs to began, the `tool` and `callId` of the call the agent is in, that call's `argsBytes`
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 58: INFRA-1100 -- the issue record of `GET /legion/v1/state` gains `waitingLine`, where the
// issue stands in `admission.waiting`: its `place`, 1 being first in the line, and the `length`
// of that list at this read (`api.WaitingLineView`). It is present only for an issue the list
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 59: INFRA-956 (sjawhar/legion#2780) -- fix-attempt counting gone. `legion.yaml` no
// longer takes `max_fix_attempts`, and a file carrying it loads with a warning naming the
// removal, which boot logs and `legion start --check-config` prints, rather than a refusal, so
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 62: INFRA-2551 (cybermonklabs/legion) -- the daemon counts every move back of an issue by its
// `<from>-<to>` pair (internal/phase's BackwardPairs), and each worker of `GET /legion/v1/state`
// carries those counts as `backwardMoves`, the pair to its count (`api.PhaseView`). The key is
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 64: INFRA-312 -- every Legion launch says which issue its dollars were spent on: the pane
// environment and a pod's worker container now carry `legion.issue`, the issue the launch serves,
// and `legion.role`, the role it runs, in `OTEL_RESOURCE_ATTRIBUTES`, written after the attributes
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 68: INFRA-1282 -- a person may decline to answer an ask, and `answeredBy` on the `waitingOn` of
// an `awaiting_person` root in `GET /legion/v1/state` takes a ninth value, `declined`
// (`record.AnsweredByDecline`): the person closed an ask of the root — the one the wait names or
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 73: INFRA-2712 -- the stale-plugin lane asks its worker nothing, and what it has left to do is
// readable. `api.State` gains `claimsToRefresh`, how many claims the lane still has to relaunch
// onto this daemon's plugin: a claim with a recorded session, whose process holds a capability,
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, and `issues.*.architect.updateRound` in the state
// answer at this contract and the record left them out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 75: INFRA-3083 -- a claim says why it failed, and a held issue says which phase its hold
// stopped. A claim view of `GET /legion/v1/state` — a worker's, an architect's — carries
// `failure` once the daemon holds a cause and a sentence for that claim: `cause`, one of the
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 85: INFRA-2554 (cybermonklabs/legion) -- every issue of `GET /legion/v1/state` that is not
// working now carries one rendered answer, `why` (`api.WhyView`): its `state` —
// `claim_stopped`, `waiting`, `blocked` or `unlisted` — and the `reason`, the sentence a person
// line or outside it — such a member carries both keys, and reads `claim_stopped`, the state
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 86: dispatch://INFRA-714 -- the daemon is an event-driven state machine, and its strictly parsed
// shapes change with it. The phase enum loses `awaiting_merge` (both places it is spelled: the
// issue's phase and a backward move's target), since the merger merges in `merging` and the daemon
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 87: INFRA-3219 (cybermonklabs/legion) -- a claim whose launch the runtime refused because the
// shared public leak check could not be installed in the role's pod says so in a field of its
// own: `leakCheckCause` on `api.ClaimView` (every claim view of `GET /legion/v1/state`, and so
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 94: INFRA-2800 (cybermonklabs/legion) -- a phase entry is a numbered fact of the record, and
// each issue of `GET /legion/v1/state` carries the two numbers that say whether its role holds
// the work that entry names: `phaseEntry`, the entry the role of the issue's current phase
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 98: INFRA-3107 -- `GET /legion/v1/state` carries `admission.held`, every issue the daemon's
// record holds in the workflow that stands in neither `admission.active` nor `admission.waiting`:
// the issue's key, the one word for why nothing of it runs (`record.HeldReason`, a closed list of
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 104: INFRA-3161 -- the two claim recoveries read the claim's process, and `fresh_session`
// reaches a claim stored working that no process stands behind. Such a claim was refused
// `CLAIM_IN_A_TURN` by both recoveries, which left a project controller no recovery at all for a
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 111: dispatch://INFRA-2560 -- every issue record of `GET /legion/v1/state` that stands in a
// live tree gains that tree's quiet time: `treeMovedAt`, the newest movement the daemon has
// seen anywhere in the tree, and `quietHours`, how long the tree has been still at this read,
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 123: INFRA-3146 (cybermonklabs/legion) -- a phase completion names the head its evidence is
// about, and the completion route judges that head rather than which phase entry the turn began
// under. Every file-backed handoff record now carries `head`, the commit the work it reports was
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 132: INFRA-3036 (cybermonklabs/legion) -- the waiting line's `kind` (`api.WaitingLineView`) on
// `GET /legion/v1/state` gains a fifth word, `waiting_on_issue`: an issue the daemon has started
// that gave its admission slot back to wait on another issue — a Dispatch blocker of it that is
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 133: dispatch://INFRA-3027 -- the issue record of `GET /legion/v1/state` gains `mergeWait`, what
// the issue's review round waits on from GitHub (api.MergeWaitView, which projection's
// mergeWaitView builds for exactly the rounds classify.RoundWaitsOnMergeState names — the one rule
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 137: INFRA-3621 (cybermonklabs/legion) -- a pod's `legion launcher` may be told
// `--session-impersonate-service-account <email>`, a fourth session flag after the three that name
// the Cloud SQL session database (`sessionProxyAccountFlag` after `sessionProxyFlagNames`,
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 141: INFRA-2566 -- the experiments each issue was drawn for on `GET /legion/v1/state`. Every
// issue record of the state gains `assignments`, the experiment answers that apply to it: one
// `{experiment, variant, mode, drawnAt}` per answer, in the order the project's file declares
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 144: dispatch://INFRA-3557 -- the memory guard in an issue pod's launcher, which is two shapes of
// the launcher wire. The daemon's answer to a launcher's hello carries the settings the guard runs
// by, as one optional member of `shimwire.LauncherHelloAck` (`memoryGuard`: `actPercent`,
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 146: INFRA-2614 (cybermonklabs/legion) -- a root's architect is a role the record states work
// for, so the two keys contract 94 added carry a root: `phase.RoleFor` answers the architect for
// `admitted`, the phase a root's own architect works, and each root's view carries the entry its
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 151: dispatch://INFRA-3729 -- issue pods in GKE Sandbox microVMs, which is four shapes of the
// launcher wire and one of the state. The launcher's command line gains `--microvm` and, with
// `runtime.kubernetes.sandbox.microvm.metadata` set, `--metadata-workload-pool` and
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 152: INFRA-2543 -- the GitHub App installation, and no longer the project's Dispatch repository
// mapping, decides which repositories a project works in, so the `repositories` block of
// `GET /legion/v1/state` stops being that mapping. `mapped` is every repository the daemon
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 160: INFRA-2009 -- the cache trimmer in an issue pod's launcher process, which is two shapes of
// the launcher wire and one member of `GET /legion/v1/state`. The daemon's answer to a
// launcher's hello carries the settings the trimmer runs by, as one optional member of
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 168: the completion that ends the retro rates the plan the issue ran. `POST
// /legion/v1/handoff/complete` (`api.HandoffCompleteRequest`, contracts'
// `LegionHandoffCompleteRequest`) takes two optional fields: `planRating`, a whole number from 1
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 178: INFRA-3759 (cybermonklabs/legion) -- the project pause. Four routes: the controller's `POST
// /legion/v1/project/pause` (`{grantId, reason}`) and `POST /legion/v1/project/resume`
// (`{grantId}`), which take a controller grant and refuse any other with 403 `CONTROLLER_REQUIRED`,
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 188: #4543 -- no wire shape changes. Entry 64's prose no longer names one deployment's spend
// collector or its attribute prefix: it says that a spend row can be grouped by issue only when a
// deployment's collector keeps `legion.issue` and `legion.role`. Every route, the state, and the
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 189: a pod's launcher resumes a session named by its id alone (dispatch://INFRA-4108). A claim
// can record a session and no file of it: the issue close of every release from `legion-v18.0.1`
// up to, and not including, `legion-v20.5.0` cleared the file and kept the id
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer at this contract and the record left them
// out.
//
// Correction: the state answer serves `issues.*.workers.*.claim.lastTurnStart` at this
// contract; its frozen record omitted the key.
//
// Correction: the serving floor is 193 now, so the daemon serves this contract no more and the
// frozen files hold no record of it.
//
// 193: dispatch://INFRA-2694 -- the daemon shapes every answer down to the contract the caller's
// own plugin speaks, and reads every request an older plugin still sends, so a roll that replaces
// one pod at a time leaves the `legion` tool working in every pod it has not replaced yet. A
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// Correction: this contract is the serving floor now, so in the frozen files each answer row,
// typed setting and enumerated value that arrived below it arrives at it, and the
// `max_fix_attempts` typed setting, which only contracts below 59 typed, is gone.
//
// 199: INFRA-4605 (cybermonklabs/legion) -- a pod's `legion launcher` may be told
// `--session-writer-audience <audience>`, a fifth session flag after
// `--session-impersonate-service-account` (`sessionWriterAudienceFlag` after
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 202: INFRA-4401 -- the daemon reads no repository mapping from Dispatch, and the `repositories`
// block of `GET /legion/v1/state` becomes the repositories the project's live records name, read
// in the state's own snapshot. The block is `{live, caches, withoutWebhookApp}`. `live` holds one
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 205: dispatch://INFRA-3178 -- the owning architect moves a child out of the workflow by its own
// status write in Dispatch, and the operation that made that move through the daemon goes. The
// daemon takes the owning architect's done, backlog, icebox or triage on a child of its tree as it
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 213: INFRA-4036 (cybermonklabs/legion) -- the deployment's capability report on `GET
// /legion/v1/state` gains a row, `repository-cache-room`, and with it a third word of a capability
// row's `source`, `caches` (capabilities.SourceCaches): what the repository caches' last health
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 217: dispatch://INFRA-3531 and dispatch://INFRA-4567, two changes that reach main together as
// cybermonklabs/legion#4273, into whose branch #4485 merged, so they take one number. First,
// dispatch://INFRA-3531 -- the memory guard in the launcher of the project controller's pod,
// line of its own, and the controller is told nothing. That daemon records the controller's
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 219: the owner of an issue gives Legion a plan with one task, and the plan picks which of
// today's steps run. Two architect routes are new. `POST /legion/v1/plans/register`
// (`api.PlanRegisterRequest`: `grantId`, `issue`, `artifactId`, `version` from 1) reads that
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 220: an experiment sets how each new issue is done. `POST /legion/v1/plans/register` and `POST
// /legion/v1/tasks/stop` answer `409 PLAN_NOT_TAKEN` for a recorded issue that an experiment drew
// into an arm whose `plan` is `default`: a code and a sentence that names the issue's variant and
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 228: INFRA-1575 -- the intake gives up on a message whose handling keeps failing, keeps it
// whole, tells the controller, and lets the operator or the controller replay it or discard it.
// `GET /legion/v1/state` gains `intakeGiveUps` (`api.IntakeGiveUpsView`), written on every body:
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 232: dispatch://INFRA-4508 -- `POST /legion/v1/claims/turn-outcome` takes two optional fields.
// `httpStatus` is the HTTP status the provider refused the turn with, from 100 to 599, where the
// producer's provider library gives one (Oh My Pi's `errorStatus` on the refused assistant
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 246: each issue of `GET /legion/v1/state` (and the issue record, which is one issue of that
// body) carries `podHold`, the standing hold of the issue's pod: why the
// idle rule keeps that pod past the idle period. It is `{reason, firstAt, at, detail}`: `reason`
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 250: the admission waiting line is ordered by Dispatch priority first. `GET /legion/v1/state`
// and `GET /legion/v1/issues/{key}/record` gain two keys: each issue the workflow records carries
// `priority`, its own Dispatch priority as Dispatch sends it, a number from 0 for P0 to 3 for P3
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 256: #5349 -- each claim view of `GET /legion/v1/state` and of `GET
// /legion/v1/issues/{key}/record` gains two keys: `lastDeathAt` beside `lastDeathCause` and
// `lastStartFailureAt` beside `lastStartFailure`, the time the daemon recorded that cause, in RFC
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.
//
// 275: dispatch://INFRA-4425 -- under `dispatch_token_broker` a role trades its pod's exchange
// identity at the secrets broker for a Dispatch token of its own session, and the daemon names
// that session, which moves three surfaces this number names. The agent's argv: in a pod that
//
// Correction: the daemon serves `issues.*.architect.locator.sandbox` with its `container`,
// `generation`, `name`, `namespace` and `podUid`, `issues.*.architect.updateReasons`, and
// `issues.*.architect.updateRound` in the state answer, and `architect.locator.sandbox` with its
// `container`, `generation`, `name`, `namespace` and `podUid`, `architect.updateReasons`, and
// `architect.updateRound` in the issue-record answer at this contract and the records left them
// out.
//
// Correction: the state and issue-record answers serve
// `issues.*.workers.*.claim.lastTurnStart` and `workers.*.claim.lastTurnStart` respectively;
// their frozen records omitted those keys.

/*
const	DaemonAPIVersion = 275
*/
