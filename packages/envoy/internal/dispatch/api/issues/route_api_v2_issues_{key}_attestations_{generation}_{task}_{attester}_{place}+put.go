package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const attestationWriteAuthority = "Only the issue's Legion daemon writes. Its broker token must name the issue's project, hold legion-status, and prove the session legion-daemon:<PROJECT>. " +
	"Dispatch refuses a daemon credential naming another project with 403 PROJECT_SCOPE. " +
	"A sign-in, a token with person scope, or a shared bearer naming the daemon gets 403 STEP_WRITER. A personal agent token without person scope gets 403 ACTOR_SESSION_MISMATCH if it names a daemon's or another person's session, and 403 STEP_WRITER otherwise. " +
	"After the project and person checks, if a credential proves a session but the supplied actor names a different one, Dispatch answers 403 ACTOR_SESSION_MISMATCH. "

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Caller: routing.Caller{Kind: routing.CallerLegionDaemon, Record: "an attestation record", ProvenIssueDaemon: true},
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Sight:    routing.SightPath, FullMembersOnly: true,
		Description: "Write one attestation of the issue {actor, step, entry, attempt, source_head, read_head, verdict, " +
			"report?, task_block_id?, attester_block_id?}, served alike at /api/v1 and /api/v2: the verdict the step at {place} " +
			"(from 1) of task {attester} gave in the plan's generation {generation} (from 1) on the work of task {task}. " +
			"step is the attesting run's step record id, entry and attempt that run's entry and join attempt (0 or more), " +
			"source_head the head of {task} the step read and read_head the head it read it at (each " + commitid.Words +
			"), verdict pass, fail or read (a reviewer's completed read, no approval), and report the " +
			"handoff the attesting completion named (a uuid; left out, null or empty for none). The Legion daemon writes " +
			"each under its key, including the optional block IDs. This route names no pull request: repo and pull_request " +
			"are null. To name one, use the pull-request-attestations route. A write at an earlier attempt and entry " +
			"keeps the current fact but still records the run. A fail or read revokes other sources' evidence at " +
			"equal or earlier attempts and entries for the same key. " + attestationWriteAuthority +
			"A closed issue takes it " +
			"too, and no write appends an issue event. Answers 200 the attestation as it stands after the write: " +
			"{issue, generation, task, attester, place, task_block_id?, attester_block_id?, repo, pull_request, " +
			"step, entry, attempt, source_head, read_head, verdict, report, writer, written_at}. " +
			"A missing required member or a value outside its form is 400 STEP_INPUT naming it. " +
			"On /api/v1, changing a recorded run's fields at the same attempt and entry also gets 400 STEP_INPUT. " +
			"Dispatch answers 403 PROJECT_SCOPE if the issue key resolves to no project that the daemon may write.",
		Handler:                (&Server{Server: s}).putIssueAttestation,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredAttestation,
		GoingExempt:            goingWriteLegionRecord,
		Resource:               "attestations", Kind: routing.KindItem, Key: "{generation}/{task}/{attester}/{place}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: attestationInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, OwnProjectOnly: true,
		Refusals: attestationWriteRefusals(),
	}
})
