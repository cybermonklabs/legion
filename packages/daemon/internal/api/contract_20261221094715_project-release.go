package api

import (
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// 20261221094715 project-release: the project release.
// The shim answers a new frame from the daemon, `read-unpushed` (shimwire.ReadUnpushed: `id`,
// `issue`, `merged`, `sessions`, `mergedHeads`, `timeoutMs`), with `read-unpushed-result`
// (shimwire.ReadUnpushedResult: `id`, `ok`, `commits`, `workingCopyChanged`, `error`): how many
// commits the workspace holds that origin's branches and tags do not reach, and whether the
// reading role's working copy holds a change. The read uses Jujutsu alone and sends no commits.
// It counts ordinary work under working copies, local bookmarks, local tags and clone-made
// side heads, plus, before `merged`, commits attributed by `Omp-Session` or `Dispatch` trailers.
// It excludes empty undescribed commits and the stored final heads of squashed pull requests
// and their ancestors, counting each remaining commit once.
// `sessions` is the `session` and `file-id` names the issue's claims hold
// in claim_sessions that meet the trailer's rule (claim.SessionIDRule), at most
// shimwire.MaxReadUnpushedSessions of them, and the daemon reads no workspace whose issue's claims
// hold more. A shim older than this entry forwards the frame to Oh My Pi, which refuses it, and the
// daemon reads that refusal as a workspace unread. The operator's routes gain `POST
// /legion/v1/operator/project/release` (body `bound`, a Go duration, and `dryRun`; 202 with the
// release's record, 200 with a dry run's report, and 200 with this process's release once one ran,
// which starts nothing; 409 `PROJECT_RELEASE_NO_POD` on the tmux runtime, and 409
// `PROJECT_RELEASE_NO_WORKFLOW` on a daemon that runs no workflow) and `GET` on the same
// path (200 with the newest release, 404 when none ran), whose body is api.ProjectReleaseResponse:
// `id`, `dryRun`, `startedAt`, `boundAt`, `bound`, `finishedAt`, `endedAt`, `endedBy` and `result`,
// the result one line per Sandbox of the project (`name`, `kind`, `issue`, `outcome`, `reason`,
// `commits`, `workingCopyChanged`, `refusal`, `otherImage`, `asked` with each asked claim's
// `token`, `role`, `answeredAt` and `bound`) and one per claim the release stopped (`token`,
// `issue`, `role`, `session`, `ended`, `bootStarts`, `detail`), and `failure`. Those two routes answer the `legion`
// command, which is built from the daemon's own commit, so their bodies are no row of answers.go's
// Answers, as the operator's pause and resume are none, and the request body is a row of the routes
// no plugin sends a body to. `outcome`, `endedBy` and `ended` are closed sets of words
// (api.ReleaseOutcomes, store.ProjectReleaseEndedByBoot and api.ReleasedClaimEnds), each a `z.enum`
// in `packages/contracts/src/legion-api.ts`, which refuses a word it does not name, so a new word
// needs its own entry. `GET /legion/v1/state` gains `projectRelease`, that same body for the
// project's newest release, absent while none was recorded. The daemon omits it for a caller whose
// contract is below this entry's number, including a caller placed by a pod's claims below
// shapedAnswersContract (podContracts). The band (withoutProjectRelease) composes with the older
// bands: a caller at or above repositoriesLiveContract but below this entry is served the `live`
// repositories block and no `projectRelease`. The release's four enumerated fields on the state are
// `projectRelease.endedBy`, `projectRelease.result.sandboxes.*.kind`, `….outcome` and
// `projectRelease.result.claims.*.ended`. Each value arrives with its key in this entry, so its
// band holds back all four fields without a separate value strip. The role of each asked claim of
// a Sandbox line (`projectRelease.result.sandboxes.*.asked.*.role`) and of each stopped claim
// (`projectRelease.result.claims.*.role`) is no enumerated field: the release asks and stops the
// claims of every role its pods run, a role the deployment defines among them (claim.IsRole), and
// a stopped claim may be the controller's (`controller`). This entry follows
// deploymentRolesContract's, whose readers read a claim's role by the role grammar, so no reader of
// `projectRelease` enumerates either field: `packages/contracts/src/legion-api.ts` reads an asked
// claim's role as a role of that grammar, and a stopped claim's role as one or `controller`. A claim's
// `suspendedBy` on the operator routes takes `project_release`, a claim the release stopped,
// which the daemon's next boot starts again. An in-flight controller action can observe the
// suspension once it is held or has landed. The agent-action answer therefore adds
// `project_release` to both `suspendedBy` and `suspensionHeldBy`; for an older caller the renderer
// omits only a source it cannot decode, preserving the claim state and whether suspension is
// held. A stopped claim's `ended` takes each suspension source, `controller` among them.
// The release's ask to a claim rides that claim's own topic as
// an update round's ask does, under the round `release:<id>`, and `POST
// /legion/v1/claims/ready-for-update` hands an answer naming the running release's round to the
// release, which records it on its own record and none of the claim's round columns. While a
// release holds every start, the operator's spawn, retry, resume and deliver, either door's fresh
// session and compaction, and the controller's `POST /legion/v1/agents/retry`, `agents/resume` and
// `issues/pod-update` (the agent-actions entry's) answer 409 with the code `PROJECT_RELEASED` and
// the sentence api.ProjectReleaseHeldSentence, the Failure body alone, except at the agent door,
// whose read of an operator's hold (agentDoor) answers SUSPENDED_BY_OPERATOR first; the
// controller's `agents/stop` and `agents/suspend` start nothing and run.
// The release and 178's project pause refuse each other: while the project is paused, or a pod a
// pause stopped is still held after the resume, `POST /legion/v1/operator/project/release` to a
// daemon process that has run no release, a
// dry run's included, answers 409 `PROJECT_PAUSED` with api.PauseFailure, which gains `heldPods`,
// each such pod's `issue`, `pause`, `heldAt` and `claims` (api.PauseHeldPodView), beside the
// `pause` that stands where one does, and records, stops and deletes nothing; the refusal's row of
// shapeAnswer serves a caller below this entry's number a PauseFailure without `heldPods`. A
// process that has run one answers it, 200, whatever the pause, as above. While a release runs (its
// record neither finished nor ended by a boot, store.ProjectRelease.Runs), both doors' pause routes
// answer 409 `PROJECT_RELEASING`, the Failure body alone, and pause nothing. This entry's fixture
// records the key paths of `projectRelease` on the state and `heldPods` on the refusal, and the
// enumerated domains and additions to agent-action values. The numbered records are unchanged.
//
// Agents A's later entries change part of this. A claim the release stops is stored queued, its
// session kept, with the release's mark of the stop (supervise.Claim.ProjectReleased), and no
// claim is suspended (claimSuspensionRemovedContract): the agent-action answer and the operator
// routes carry no `suspendedBy` or `suspensionHeldBy`, and a stopped claim's `ended` is
// `project_release`, its state or `unrecorded`. The controller's `agents/resume` and the
// operator's resume are removed routes, so the release refuses neither. No pause holds a pod
// (idleReleaseRemovedContract), so the release is refused only while the project is paused, its
// refusal names the pause that stands and carries no `heldPods`.
const projectReleaseContract = 20261221094715

func init() {
	registerEntry(contractEntry{
		id: projectReleaseContract, slug: "project-release",
		bands: []stateNarrowing{
			{contract: projectReleaseContract, state: withoutProjectRelease, dropped: "projectRelease"},
		},
		enumeratedFields: []EnumeratedField{
			// The project's newest project release (api.ProjectReleaseResponse): who ended it, on
			// each line of its result a Sandbox's `kind` and `outcome`, and a stopped claim's
			// `ended`. All four arrived with `projectRelease`, which is served below this entry's
			// number without that entire object (withoutProjectRelease), so no such body carries
			// any of those values.
			{Answer: AnswerState, KeyPath: "projectRelease.endedBy", Values: releaseEnders},
			{Answer: AnswerState, KeyPath: "projectRelease.result.sandboxes.*.kind", Values: releasedSandboxKinds},
			{Answer: AnswerState, KeyPath: "projectRelease.result.sandboxes.*.outcome", Values: releaseOutcomes},
			{Answer: AnswerState, KeyPath: "projectRelease.result.claims.*.ended", Values: releaseClaimEnds},
		},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerAgentAction, keyPath: "suspendedBy", values: projectReleaseSuspender},
			{answer: AnswerAgentAction, keyPath: "suspensionHeldBy", values: projectReleaseSuspender},
		},
	})
}

// releaseEnders is every word of `projectRelease.endedBy` (store.ProjectReleaseEnder): the
// daemon's next boot, and nothing else. releaseOutcomes is every outcome of a Sandbox's line
// (api.ReleaseOutcome), and releasedSandboxKinds every kind of Sandbox a line names
// (runtime.ProjectSandboxKind). releaseClaimEnds is every word for how a claim of the stop set
// ended (api.ReleasedClaimEnd): each claim state but `suspended`, each suspension source, the
// controller's own (`controller`) among them, and `unrecorded`. All four record the entry
// id, which the registry resolves to the contract `projectRelease` arrived at. Each names its
// constants rather than reading api.ReleaseOutcomes or api.ReleasedClaimEnds, as failureCauses
// names its causes, because a word added to one of those later arrives at its own contract and
// not at this one; TestProjectReleaseWordsGolden holds the rosters themselves to the plugin's
// enums. `launch_uncertain`, `retired` and the suspension sources but `project_release` are
// literal, as projectReleaseSuspender's `project_release` is: no claim is suspended,
// `launch_uncertain` or `retired` any more (claimSuspensionRemovedContract), the daemon writes
// none of them, and the readers of this entry still admit the words.
var (
	projectReleaseSuspender = valuesFrom(projectReleaseContract, "project_release")

	releaseEnders = valuesFrom(projectReleaseContract, store.ProjectReleaseEndedByBoot)

	releaseOutcomes = valuesFrom(projectReleaseContract,
		ReleaseWaiting, ReleaseDeletedClean, ReleaseDeletedUnread, ReleaseDeletedLost, ReleaseDeletedReadRefused,
		ReleaseDeleted, ReleaseLeft)

	releasedSandboxKinds = valuesFrom(projectReleaseContract,
		runtime.ProjectSandboxIssue, runtime.ProjectSandboxController, runtime.ProjectSandboxCache,
		runtime.ProjectSandboxProbe, runtime.ProjectSandboxUnknown)

	releaseClaimEnds = valuesFrom(projectReleaseContract,
		ReleasedClaimEnd(supervise.StateQueued), "launch_uncertain",
		ReleasedClaimEnd(supervise.StateLaunching), ReleasedClaimEnd(supervise.StateShimConnected),
		ReleasedClaimEnd(supervise.StateRegistered), ReleasedClaimEnd(supervise.StateReady),
		ReleasedClaimEnd(supervise.StateWorking), ReleasedClaimEnd(supervise.StateIdle),
		ReleasedClaimEnd(supervise.StateFailed), "retired",
		"unknown", "operator", "controller", "daemon", "exit", "released",
		ReleasedClaimStopped,
		ReleasedClaimUnrecorded)
)
