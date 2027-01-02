package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Caller: routing.Caller{Kind: routing.CallerLegionDaemon, Record: "an attestation record"},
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
			"equal or earlier attempts and entries for the same key. The actor must be session " +
			"legion-daemon:<PROJECT> of the issue's project, or session legion-daemon:<P> of another project's daemon " +
			"whose broker token holds legion-status, names P and proves that session (403 STEP_WRITER otherwise, or " +
			"403 ACTOR_SESSION_MISMATCH where the token proves another session); a " +
			"credential that acts for a person is refused whatever session it names, with 403 ACTOR_SESSION_MISMATCH " +
			"where an agent token without the scope person names a Legion daemon's session or another person's, and with " +
			"403 STEP_WRITER otherwise. A closed issue takes it " +
			"too, and no write appends an issue event. Answers 200 the attestation as it stands after the write: " +
			"{issue, generation, task, attester, place, task_block_id?, attester_block_id?, repo, pull_request, " +
			"step, entry, attempt, source_head, read_head, verdict, report, writer, written_at}. " +
			"A missing required member or a value outside its form is 400 STEP_INPUT naming it, " +
			"and an issue that does not exist 404 ISSUE_NOT_FOUND, once its rule admits the writer.",
		Handler:                (&Server{Server: s}).putIssueAttestation,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredAttestation,
		GoingExempt:            goingWriteLegionRecord,
		Resource:               "attestations", Kind: routing.KindItem, Key: "{generation}/{task}/{attester}/{place}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: attestationInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.AttestationRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: attestationWriteRefusals(),
	}
})
