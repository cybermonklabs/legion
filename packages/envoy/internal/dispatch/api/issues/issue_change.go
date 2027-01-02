package issues

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	ops "github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueWrite int

const (
	writesIssueFields issueWrite = iota
	changesIssueStatus
	setsIssueState
	closesIssue
	marksIssueStatus
)

const (
	closeReasonMember  = "cancel_reason"
	closeCommentMember = "reason"
)

var (
	issueStatusOptions = []string{"include_children", "unlink_children", "include_parent", "dry_run"}

	membersOfIssueWrite = map[issueWrite][]string{
		setsIssueState:   append([]string{"state", "reason", "expected_sequence", "actor"}, issueStatusOptions...),
		closesIssue:      {"state", "request_id", "expected_revision", closeCommentMember, closeReasonMember},
		marksIssueStatus: {"status", "write_id", "expected_sequence", "actor"},
	}

	namesOfIssueWrite = map[issueWrite]string{
		setsIssueState:   "state",
		closesIssue:      "a close, which is state done with request_id and expected_revision",
		marksIssueStatus: "write_id",
	}

	membersBesideState = map[string]string{
		"reason":            "state",
		closeReasonMember:   "state done, request_id and expected_revision",
		"request_id":        "state done and expected_revision",
		"expected_revision": "state done and request_id",
	}
)

func issueWriteOf(body PatchIssueV2Input) issueWrite {
	switch {
	case body.State != nil && *body.State == "done" && (body.RequestID != nil || body.ExpectedRevision != nil):
		return closesIssue
	case body.State != nil:
		return setsIssueState
	case body.WriteID != nil:
		return marksIssueStatus
	case asksStatusOptions(body):
		return changesIssueStatus
	}
	return writesIssueFields
}

func chosenWrite(body PatchIssueV2Input, sent map[string]json.RawMessage) (issueWrite, error) {
	write := issueWriteOf(body)
	takes, narrow := membersOfIssueWrite[write]
	for _, name := range slices.Sorted(maps.Keys(sent)) {
		member := issueChangeMember(name)
		if member == "" || asksNothing(member, sent[name]) {
			continue
		}
		if narrow && !slices.Contains(takes, member) {
			return write, core.InputErrorf(member, apicode.InvalidInput,
				"%s does not go with %s: send it in a request of its own", member, namesOfIssueWrite[write])
		}
		if needs := membersBesideState[member]; !narrow && needs != "" {
			return write, core.InputErrorf(member, apicode.InvalidInput, "%s goes only with %s", member, needs)
		}
	}
	return write, nil
}

func issueChangeMember(name string) string {
	declared := core.MembersDeclaredBy(reflect.TypeFor[PatchIssueV2Input]())
	if _, ok := declared[name]; ok {
		return name
	}
	for member := range declared {
		if strings.EqualFold(member, name) {
			return member
		}
	}
	return ""
}

func asksNothing(member string, value json.RawMessage) bool {
	switch string(bytes.TrimSpace(value)) {
	case "false":
		return slices.Contains(issueStatusOptions, member)
	case "null":
		for _, members := range membersOfIssueWrite {
			if slices.Contains(members, member) {
				return true
			}
		}
	}
	return false
}

func (s *Server) changeIssue(ctx context.Context, in *ops.ChangeInput) (any, error) {
	if err := s.RefuseAbsentIssue(ctx, in.Key); err != nil {
		return nil, err
	}
	members := in.Members()
	if part, raw, ok := issuePartIn(members); ok {
		return part.write(s, ctx, in, raw)
	}
	write, err := chosenWrite(in.Body, members)
	if err != nil {
		return nil, err
	}
	switch write {
	case setsIssueState:
		return s.patchIssueState(ctx, in)
	case closesIssue:
		return s.patchIssueClose(ctx, in)
	case marksIssueStatus:
		return s.patchMarkedStatus(ctx, in)
	case changesIssueStatus:
		return s.patchIssueStatusV2(ctx, in)
	}
	return s.patchIssueFieldsV2(ctx, in)
}

func (s *Server) patchIssueState(ctx context.Context, in *ops.ChangeInput) (any, error) {
	body := in.Body
	if !slices.Contains(model.IssueStatuses, *body.State) {
		return nil, issueStateUnknown()
	}
	writer, err := issueWriterOf(in.Callers(), body.Actor)
	if err != nil {
		return nil, err
	}
	asked := func(option *bool) bool { return option != nil && *option }
	answer, err := s.changedIssueState(ctx, in.Key, writer, issueStateWrite{
		change: issuekit.StatusChangeInput{
			Status: *body.State, IncludeChildren: asked(body.IncludeChildren), UnlinkChildren: asked(body.UnlinkChildren),
			IncludeParent: asked(body.IncludeParent), DryRun: asked(body.DryRun), ExpectedSeq: body.ExpectedSeq, Actor: body.Actor,
		},
		reason: body.Reason,
	}, core.RecoveryHandle[core.IssueStateRecovery]{})
	if err != nil {
		return nil, err
	}
	return s.issueStateChange(ctx, answer, body), nil
}

func (s *Server) patchMarkedStatus(ctx context.Context, in *ops.ChangeInput) (any, error) {
	if err := refuseLimitedMarker(ctx); err != nil {
		return nil, err
	}
	body := in.Body
	call, err := issueStatusWriteInput{Status: body.Status, ExpectedSeq: body.ExpectedSeq, WriteID: *body.WriteID, Actor: body.Actor}.call()
	if err != nil {
		return nil, err
	}
	return s.changeFields(ctx, in, call)
}

func (s *Server) patchIssueClose(ctx context.Context, in *ops.ChangeInput) (any, error) {
	body, callers := in.Body, in.Callers()
	input := core.IssueCloseInput{
		ExpectedRevision: body.ExpectedRevision, Reason: body.CancelReason, ReasonMember: closeReasonMember,
		Comment: body.Reason, CommentMember: closeCommentMember,
	}
	if body.RequestID != nil {
		input.RequestID = *body.RequestID
	}
	admitted, human, err := callers.Admitted()
	if err != nil {
		return nil, err
	}
	caller := admitted.(model.Actor)
	admission, err := s.AdmitIssueCloser(ctx, caller, in.Key, input, func() (core.IssueWriter, error) {
		if !core.ClosesAsItsPerson(human, caller) {
			return issueWriterOf(callers, nil)
		}
		person, err := callers.Person()
		if err != nil {
			return core.IssueWriter{}, err
		}
		return core.IssueWriter{
			Actor: person.(model.Actor).Recorded(), Credential: caller.Credential, Caller: caller, CallerProject: core.TieOf(caller),
		}, nil
	})
	if err != nil {
		return nil, err
	}
	record, written, err := s.runIssueClose(ctx, in.Key, input, admission)
	switch {
	case err != nil:
		return nil, err
	case record.Code != nil:
		return nil, &closeRefused{record}
	}
	if !written.Wrote {
		pool, err := s.ReadyPool()
		if err != nil {
			return nil, err
		}
		if written.Issue, err = issuekit.Of(s.Server).LoadIssue(ctx, pool, in.Key); err != nil {
			return nil, err
		}
	}
	change := written.Change(ctx, core.IssueWriteCall{Writer: admission.Writer, Fields: core.UpdateIssueInput{Status: body.State}})
	return s.issueChangeAnswer(ctx, change, written.Advice, body), nil
}
