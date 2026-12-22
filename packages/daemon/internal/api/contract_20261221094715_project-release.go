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
// claim's role as a role of that grammar, and a stopped claim's role as one or `controller`.
// A stopped claim's `ended` takes `project_release` when the release left it queued for the
// next boot. Otherwise it takes the stored claim state or `unrecorded`.
// The release's ask to a claim rides that claim's own topic as
// an update round's ask does, under the round `release:<id>`, and `POST
// /legion/v1/claims/ready-for-update` hands an answer naming the running release's round to the
// release, which records it on its own record and none of the claim's round columns. While a
// release holds every start, the operator's spawn, retry and deliver, either door's fresh session
// and compaction, and the controller's agent retry and pod update answer 409 `PROJECT_RELEASED`
// with api.ProjectReleaseHeldSentence. Stop remains available.
// The release and 178's project pause refuse each other. While the project is paused, a daemon
// process that has run no release refuses `POST /legion/v1/operator/project/release`, including a
// dry run, with 409 `PROJECT_PAUSED` and the active pause. It records, stops and deletes nothing.
// A process that has already run a release returns its record with 200. While a release runs
// (store.ProjectRelease.Runs), both pause routes answer 409 `PROJECT_RELEASING` and pause nothing.
// This entry records the key paths and enumerated domains of `projectRelease` on the state.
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
	})
}

// releaseEnders is every word of `projectRelease.endedBy` (store.ProjectReleaseEnder): the
// daemon's next boot, and nothing else. releaseOutcomes is every outcome of a Sandbox's line
// (api.ReleaseOutcome), and releasedSandboxKinds every kind of Sandbox a line names
// (runtime.ProjectSandboxKind). releaseClaimEnds names each stored state, `project_release` and
// `unrecorded`. Each list names its constants so a word added later arrives at its own contract.
var (
	releaseEnders = valuesFrom(projectReleaseContract, store.ProjectReleaseEndedByBoot)

	releaseOutcomes = valuesFrom(projectReleaseContract,
		ReleaseWaiting, ReleaseDeletedClean, ReleaseDeletedUnread, ReleaseDeletedLost, ReleaseDeletedReadRefused,
		ReleaseDeleted, ReleaseLeft)

	releasedSandboxKinds = valuesFrom(projectReleaseContract,
		runtime.ProjectSandboxIssue, runtime.ProjectSandboxController, runtime.ProjectSandboxCache,
		runtime.ProjectSandboxProbe, runtime.ProjectSandboxUnknown)

	releaseClaimEnds = valuesFrom(projectReleaseContract,
		ReleasedClaimEnd(supervise.StateQueued),
		ReleasedClaimEnd(supervise.StateLaunching), ReleasedClaimEnd(supervise.StateShimConnected),
		ReleasedClaimEnd(supervise.StateRegistered), ReleasedClaimEnd(supervise.StateReady),
		ReleasedClaimEnd(supervise.StateWorking), ReleasedClaimEnd(supervise.StateIdle),
		ReleasedClaimEnd(supervise.StateFailed), ReleasedClaimProjectRelease,
		ReleasedClaimUnrecorded)
)
