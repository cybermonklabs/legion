package issues

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	ops "github.com/sjawhar/envoy/dispatchops/issues"
	wire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

const closeMember = "close"

var membersBehindClose = []string{"advice", "write_recipients"}

func decodedBody(r *http.Request) any {
	if decoded, ok := core.DecodedV2(r); ok {
		return decoded.Body
	}
	return nil
}

func asksForDone(body any) bool {
	done := func(status *string) bool { return status != nil && *status == "done" }
	switch body := body.(type) {
	case PatchIssueV2Input:
		return done(body.State) || done(body.Status)
	case wire.StateInput:
		return done(&body.State)
	}
	return false
}

func (s *Server) closePart(ctx context.Context, key string, body any) *issueCloseState {
	if !asksForDone(body) {
		return nil
	}
	state, err := s.verifiedCloseState(ctx, key, "")
	if err != nil {
		slog.WarnContext(ctx, "dispatch: leave the close out of the answer of a write that stands", "route", core.RouteName(ctx), "issue", key, "error", err)
		return nil
	}
	core.LeaveOutOfKept(ctx, closeMember)
	return &state
}

func (s *Server) withClosePart(ctx context.Context, key string, answer []byte, body any) ([]byte, error) {
	part := s.closePart(ctx, key, body)
	if part == nil {
		return answer, nil
	}
	encoded, err := json.Marshal(part)
	if err != nil {
		return nil, err
	}
	members, err := core.BodyMembers(answer)
	if err != nil {
		return nil, err
	}
	end := bytes.LastIndexByte(answer, '}')
	behind := slices.IndexFunc(members, func(member core.BodyMember) bool { return slices.Contains(membersBehindClose, member.Name) })
	if behind < 0 {
		return slices.Concat(answer[:end], []byte(`,"`+closeMember+`":`), encoded, []byte("}")), nil
	}
	start := members[behind].Start
	return slices.Concat(answer[:start], []byte(`"`+closeMember+`":`), encoded, []byte(","), answer[start:end+1]), nil
}

func (s *Server) statusChangeAnswer(ctx context.Context, answer core.StatusChangeAnswer, body any) StatusChangeAnswer {
	answer.Changed = s.projectStatusChange(ctx, answer.Issue.Key, &answer.Issue, answer.Changed)
	return StatusChangeAnswer{StatusChangeAnswer: answer, Close: s.closePart(ctx, answer.Issue.Key, body)}
}

func (s *Server) issueStateChange(ctx context.Context, answer core.StatusChangeAnswer, body any) IssuePatchAnswer {
	key := answer.Issue.Key
	others := slices.DeleteFunc(slices.Clone(s.projectStatusChange(ctx, key, &answer.Issue, answer.Changed)), func(entry core.StatusChangeEntry) bool {
		return entry.Key == key
	})
	return IssuePatchAnswer{
		IssueChange: issuekit.IssueChange{IssuePatchAnswer: core.IssuePatchAnswer{Issue: answer.Issue}, Changed: &others},
		Close:       s.closePart(ctx, key, body),
	}
}

func (s *Server) changeFields(ctx context.Context, in *ops.ChangeInput, call core.IssueWriteCall) (any, error) {
	writer, err := issueWriterOf(in.Callers(), call.Fields.Actor)
	if err != nil {
		return nil, err
	}
	written, err := s.runIssueWrite(ctx, writer, in.Key, &call)
	if err != nil {
		return nil, err
	}
	if written.AdmissionReply == nil {
		return s.issueChangeAnswer(ctx, written.Change(ctx, call), written.Advice, in.Body), nil
	}
	reply, err := core.ProjectKeptIssueAnswer(ctx, s.Deps.Store.Pool, call.Key, http.StatusOK, written.AdmissionReply, refusalform.V2)
	if err != nil {
		return nil, err
	}
	if reply, err = s.withClosePart(ctx, call.Key, reply, in.Body); err != nil {
		return nil, err
	}
	return json.RawMessage(reply), nil
}

func (s *Server) issueChangeAnswer(ctx context.Context, change issuekit.IssueChange, advice *displaymodel.WriteAdvice, body any) any {
	key := change.Issue.Key
	issuekit.ProjectWrittenIssue(ctx, s.Deps.Store.Pool, &change.Issue)
	if change.Changed != nil {
		changed := s.projectStatusChange(ctx, key, nil, *change.Changed)
		change.Changed = &changed
	}
	return displaymodel.WithAdvice(IssuePatchAnswer{IssueChange: change, Close: s.closePart(ctx, key, body)}, advice)
}

type statusChangeRefused struct {
	err     error
	changed []core.StatusChangeEntry
}

func (refused *statusChangeRefused) Error() string { return refused.err.Error() }

func changeError(ctx context.Context, err error) error {
	if refused, ok := errors.AsType[*statusChangeRefused](err); ok {
		return &statusChangeRefused{err: finalDocumentError(refused.err), changed: refused.changed}
	}
	_, plan := checkkit.StoredPlanWords(err)
	_, document := errors.AsType[*core.DocumentReadError](err)
	if plan || document {
		core.DropKeyedAnswer(ctx)
	}
	return finalDocumentError(err)
}

type closeRefused struct{ record core.IssueCloseRecord }

func (refused *closeRefused) Error() string { return refused.record.Reason }

// AnswersOwnRefusal answers err where a change of an issue was refused in a form of its own, and reports whether it was:
// the refusal of a change of the status lists the changes that stand, and that of a close is the record of its request.
func (s *Server) AnswersOwnRefusal(w http.ResponseWriter, r *http.Request, err error) bool {
	if refused, ok := errors.AsType[*statusChangeRefused](err); ok {
		s.WriteStatusChangeRefusal(w, r, refused.err, refused.changed)
		return true
	}
	if refused, ok := errors.AsType[*closeRefused](err); ok {
		s.writeCloseRecord(w, r, refused.record)
		return true
	}
	return false
}
