package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const takeoverFixtureMessage = "When the takeover settles, your architect claim ends and its session is forgotten."

func init() {
	registerEntryTestRows(entryTestRows{
		entry: takeoverContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/children/acknowledge-takeover": reflect.TypeFor[AcknowledgeTakeoverRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerTakeIn: {bodies: []any{
					TakeInResponse{Operation: takeInFixtureOperation, State: record.TakeInPending, Kind: record.TakeInKindTakeIn},
					TakeInResponse{Operation: takeInFixtureOperation, State: record.TakeInTaken, Kind: record.TakeInKindTakeover},
				}},
				AnswerAcknowledgeTakeover: {roots: typesOf(AcknowledgeTakeoverResponse{}), bodies: []any{
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: acknowledgementRecorded, Message: takeoverFixtureMessage},
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: string(record.TakeInPending)},
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: string(record.TakeInTaken)},
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: string(record.TakeInRefused)},
				}},
			}
		},
	})
}

func TestTakeoverAnswerGolden(t *testing.T) {
	take := TakeInResponse{
		Operation: takeInFixtureOperation,
		State:     record.TakeInTaken,
		Kind:      record.TakeInKindTakeover,
	}
	before := entryNumber(takeoverContract) - 1
	legacy, _ := shapeAnswer(AnswerTakeIn, take, before, before)
	want := take
	want.Kind = ""
	if legacy != want {
		t.Fatalf("take-in answer before the takeover entry = %+v, want %+v", legacy, want)
	}
	current := entryNumber(takeoverContract)
	answer, _ := shapeAnswer(AnswerTakeIn, take, current, current)
	golden(t, "takeover.json", answer)
}

func TestAcknowledgeTakeoverAnswerGolden(t *testing.T) {
	t.Parallel()
	const root, issue, destination = "LEGION-208", "LEGION-209", "LEGION-210"
	const path = "/legion/v1/children/acknowledge-takeover"
	h, _, statuses := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.Handlers, _ = statusHandlers(opts.Record)
	})
	seedTree(t, h, root, issue)
	seedTree(t, h, destination)
	statuses.issues[issue] = dispatch.Issue{Key: issue, Parent: new(root), LastSeq: 8}

	ancestor := newLiveClaim(t, h, root, claim.RoleArchitect)
	architect := newLiveClaimIn(t, h, root, issue, claim.RoleArchitect)
	req := AcknowledgeTakeoverRequest{
		GrantID: ancestor.grant(t), Issue: issue, Tree: destination, Operation: takeInFixtureOperation,
	}
	missingRevision := h.requestUnsettled(http.MethodPost, path, req, nil)
	assertFailureText(t, missingRevision, http.StatusBadRequest, "MISSING_FIELD", "revision is required")

	req.Revision = new(uint64(0))
	acknowledged := h.requestUnsettled(http.MethodPost, path, req, nil)
	want := `{"operation":"` + takeInFixtureOperation + `","state":"acknowledged"}`
	if got := strings.TrimSpace(acknowledged.Body.String()); acknowledged.Code != http.StatusOK || got != want {
		t.Fatalf("ancestor's acknowledgement = %d %s, want 200 %s", acknowledged.Code, got, want)
	}

	req.GrantID = architect.grant(t)
	acknowledged = h.requestUnsettled(http.MethodPost, path, req, nil)
	if acknowledged.Code != http.StatusOK {
		t.Fatalf("issue architect's acknowledgement = %d %s, want 200", acknowledged.Code, acknowledged.Body)
	}
	golden(t, "acknowledge-takeover.json", json.RawMessage(acknowledged.Body.Bytes()))
}

func TestTakeoverAcknowledgementNotifiesTheProposedParentsArchitect(t *testing.T) {
	t.Parallel()
	const source, destination, parent = "LEGION-208", "LEGION-210", "LEGION-211"
	h, _, statuses := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.Handlers, _ = statusHandlers(opts.Record)
	})
	seedTree(t, h, source)
	seedTree(t, h, destination, parent)
	statuses.issues[source] = dispatch.Issue{Key: source, Status: "todo", LastSeq: 8}
	manager := newLiveClaim(t, h, source, claim.RoleArchitect)
	newLiveClaim(t, h, destination, claim.RoleArchitect)
	sub := newLiveClaimIn(t, h, destination, parent, claim.RoleArchitect)
	req := AcknowledgeTakeoverRequest{
		GrantID: manager.grant(t), Issue: source, Tree: destination, Parent: parent, Revision: new(uint64(0)), Operation: takeInFixtureOperation,
	}
	answer := h.requestUnsettled(http.MethodPost, "/legion/v1/children/acknowledge-takeover", req, nil)
	if answer.Code != http.StatusOK {
		t.Fatalf("acknowledge takeover = %d %s, want 200", answer.Code, answer.Body.String())
	}
	var issue, recipient string
	err := h.store.Pool().QueryRow(t.Context(), `select issue, payload->>'claim' from outbox
		where kind = 'notice' and payload->>'kind' = 'child-status' and strpos(payload->>'reason', $1) > 0`,
		req.Operation).Scan(&issue, &recipient)
	if err != nil || issue != parent || recipient != string(sub.token) {
		t.Fatalf("acknowledgement notice to %s (%s), %v; want the architect of %s (%s)", issue, recipient, err, parent, sub.token)
	}
}

func TestTakeoverAcknowledgementCannotUseAReplacedSession(t *testing.T) {
	t.Parallel()
	const source, destination = "LEGION-208", "LEGION-210"
	h, _, statuses := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.Handlers, _ = statusHandlers(opts.Record)
	})
	seedTree(t, h, source)
	seedTree(t, h, destination)
	statuses.issues[source] = dispatch.Issue{Key: source, Status: "todo", LastSeq: 8}
	manager := newLiveClaim(t, h, source, claim.RoleArchitect)
	req := AcknowledgeTakeoverRequest{
		GrantID: manager.grant(t), Issue: source, Tree: destination, Revision: new(uint64(0)), Operation: takeInFixtureOperation,
	}
	// The fact must judge the stored session even while the API's supervisor still holds the
	// claim that issued this grant.
	ctx, pool := t.Context(), h.store.Pool()
	tag, err := pool.Exec(ctx, `update claims set session = 'replacement-architect-session' where token = $1`, manager.token)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("replace the stored architect session: %v (%v)", tag, err)
	}
	answer := h.requestUnsettled(http.MethodPost, "/legion/v1/children/acknowledge-takeover", req, nil)
	assertFailureText(t, answer, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
	var written bool
	if err := pool.QueryRow(ctx, `select exists(select from takeover_acknowledgements where operation = $1)`, req.Operation).Scan(&written); err != nil || written {
		t.Fatalf("stale acknowledgement recorded a row: %t (%v)", written, err)
	}
}
