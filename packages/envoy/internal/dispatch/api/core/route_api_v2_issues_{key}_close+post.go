package core

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type AdmittedIssueCloseKey struct{}

type AdmittedIssueClose struct {
	Writer   IssueWriter       `json:"-" dispatch:"private"`
	Request  IssueCloseRequest `json:"-" dispatch:"private"`
	Prepared bool              `json:"-" dispatch:"private"`
}

func (s *Server) PrepareIssueClose(w http.ResponseWriter, r *http.Request, key string, input IssueCloseInput, writer IssueWriter) *IssueCloseRequest {
	ctx := r.Context()
	if access.HidesIssue(ctx, key) {
		WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil
	}
	request, err := AdmitIssueClose(ctx, pool, key, input, writer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil
	}
	return request
}

func AdmitIssueClose(ctx context.Context, q Queryer, key string, input IssueCloseInput, writer IssueWriter) (*IssueCloseRequest, error) {
	var project string
	var parent *string
	if err := q.QueryRow(ctx, `select project_key, parent_key from issues where key = $1`, key).Scan(&project, &parent); errors.Is(err, pgx.ErrNoRows) {
		return nil, Errorf(apicode.IssueNotFound, "issue not found")
	} else if err != nil {
		return nil, err
	}
	if err := closeInputProblem(input); err != nil {
		return nil, err
	}
	request := newIssueCloseRequest(ctx, input, writer, project)
	held, found, err := request.Admit(ctx, q, writer, key, project, parent)
	if err != nil {
		return nil, err
	}
	if found {
		request.RechecksRefusal = held.RecheckableRefusal()
		if !request.RechecksRefusal {
			request.Record = &held
		}
	}
	return request, nil
}

func ClosesAsItsPerson(human bool, caller model.Actor) bool {
	return !human && !CredentialProvesSession(caller)
}

func closeInputProblem(input IssueCloseInput) error {
	if !IsWriteID(input.RequestID) {
		return InputErrorf("request_id", apicode.CloseInput, "request_id must be a UUID: 36 characters, of version 1 to 8 and the RFC 9562 variant")
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		return InputErrorf("expected_revision", apicode.CloseInput, "expected_revision is required: the issue's revision (its last_seq) the caller read, zero or more")
	}
	if input.Reason != nil && (!VisibleText(*input.Reason) || strings.ContainsRune(*input.Reason, 0)) {
		return InputErrorf("reason", apicode.CloseInput, "reason must hold at least one visible character, a letter, digit, punctuation mark or symbol, "+
			"and no NUL character: a reason of spaces, blank fillers, zero-width or control characters alone shows nothing to the person who reads the close")
	}
	if input.Comment == nil {
		return nil
	}
	if input.Reason != nil {
		return InputErrorf("comment", apicode.CloseInput, "a close with a reason takes no comment: the reason already says why Dispatch cancels the work")
	}
	if !VisibleText(*input.Comment) || strings.ContainsRune(*input.Comment, 0) {
		return InputErrorf("comment", apicode.CloseInput, "comment must hold at least one visible character, a letter, digit, punctuation mark or symbol, and no NUL character")
	}
	if length := text.Units16(*input.Comment); length > contracts.DispatchEventBodyMax {
		return apiform.CapExceeded("comment", length, contracts.DispatchEventBodyMax)
	}
	if err := BlockBoundError(itemblocks.Check("comment", *input.Comment)); err != nil {
		return err
	}
	return nil
}

func newIssueCloseRequest(ctx context.Context, input IssueCloseInput, writer IssueWriter, project string) *IssueCloseRequest {
	request := &IssueCloseRequest{RequestID: strings.ToLower(input.RequestID), Expected: *input.ExpectedRevision,
		Actor: closeActorOf(writer.Actor), Sees: CloseSight(ctx)}
	if input.Reason != nil {
		request.Reason = *input.Reason
	}
	if input.Comment != nil {
		request.Comment = *input.Comment
	}
	request.parentOnly = !writer.Credential.IsPerson() && (request.Reason != "" || !writer.ProvesProjectDaemon(project))
	return request
}

func issueCloserAdmits(person bool, writer IssueWriter, project string) bool {
	return person || writer.ProvesProjectDaemon(project) || provesManagingCloseSession(writer, project)
}

// IssueCloserRefuses is whether the issue closer's gate (gateIssueCloser) refuses a close that caller
// sends to the issue key. The gate admits each proven session of the project, and the close itself
// refuses the one that is no architect of the issue (Authorize).
func IssueCloserRefuses(caller RuleCaller, key string) bool {
	person := caller.Credential.IsPerson()
	return !person && !CredentialProvesSession(caller.Actor) ||
		!issueCloserAdmits(person, caller.Writing(caller.Actor.Recorded()), LegionProjectOf(key))
}

func VisibleText(words string) bool {
	return strings.IndexFunc(words, VisibleCharacter) >= 0
}

var blankVisibleGlyphs = map[rune]bool{0x115F: true, 0x1160: true, 0x3164: true, 0xFFA0: true, 0x2800: true}

// VisibleCharacter is whether a reader sees character as a mark: a letter, digit, punctuation mark
// or symbol other than the Hangul fillers and the blank Braille pattern, or an unassigned code point
// that is neither a noncharacter nor default-ignorable.
func VisibleCharacter(character rune) bool {
	switch {
	case unicode.In(character, unicode.L, unicode.N, unicode.P, unicode.S):
		return !blankVisibleGlyphs[character]
	case unicode.Is(unicode.Cn, character):
		return !unicode.In(character, unicode.Noncharacter_Code_Point, unicode.Other_Default_Ignorable_Code_Point)
	}
	return false
}
