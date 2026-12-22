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
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: record.TakeInAcknowledged, Message: takeoverFixtureMessage},
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: record.TakeInPending},
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: record.TakeInTaken},
					AcknowledgeTakeoverResponse{Operation: takeInFixtureOperation, State: record.TakeInRefused},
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
