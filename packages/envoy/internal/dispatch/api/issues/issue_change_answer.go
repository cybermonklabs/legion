package issues

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"

	wire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

func (s *Server) answerIssueChange(w http.ResponseWriter, r *http.Request, call core.IssueWriteCall) {
	written, ok := s.runIssueWrite(w, r, &call)
	if !ok {
		return
	}
	if written.AdmissionReply == nil {
		s.writeIssueChange(w, r, written.Change(r.Context(), call), written.Advice)
		return
	}
	reply, err := core.ProjectKeptIssueAnswer(r.Context(), s.Deps.Store.Pool, call.Key, http.StatusOK, written.AdmissionReply, refusalform.V2)
	if err == nil {
		reply, err = s.withClosePart(r.Context(), call.Key, reply, decodedBody(r))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, json.RawMessage(reply))
}

func (s *Server) writeIssueChange(w http.ResponseWriter, r *http.Request, change issuekit.IssueChange, advice *displaymodel.WriteAdvice) {
	ctx, key := r.Context(), change.Issue.Key
	issuekit.ProjectWrittenIssue(ctx, s.Deps.Store.Pool, &change.Issue)
	if change.Changed != nil {
		changed := s.projectStatusChange(ctx, key, nil, *change.Changed)
		change.Changed = &changed
	}
	answer := IssuePatchAnswer{IssueChange: change, Close: s.closePart(ctx, key, decodedBody(r))}
	routing.WriteJSON(w, http.StatusOK, displaymodel.WithAdvice(answer, advice))
}
