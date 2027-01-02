package issues

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var closesLetThrough sync.Map

type issueWrite int

const (
	writesIssueFields issueWrite = iota
	changesIssueStatus
	setsIssueState
	closesIssue
	marksIssueStatus
	changesIssueClaim
)

const closeReasonMember = "cancel_reason"

var (
	issueStatusOptions = []string{"include_children", "unlink_children", "include_parent", "dry_run"}

	membersOfIssueWrite = map[issueWrite][]string{
		setsIssueState:    append([]string{"state", "reason", "expected_sequence", "actor"}, issueStatusOptions...),
		closesIssue:       {"state", "request_id", "expected_revision", closeReasonMember},
		marksIssueStatus:  {"status", "write_id", "expected_sequence", "actor"},
		changesIssueClaim: {"claim", "actor"},
	}

	namesOfIssueWrite = map[issueWrite]string{
		setsIssueState:    "state",
		closesIssue:       "a close, which is state done with request_id and expected_revision",
		marksIssueStatus:  "write_id",
		changesIssueClaim: "claim",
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
	case len(body.Claim) != 0:
		return changesIssueClaim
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

func (s *Server) changeIssue(w http.ResponseWriter, r *http.Request) {
	routing.KeepNoRecoveryPoint(r.Context())
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if part, raw, ok := issuePartOf(r); ok {
		part.write(s, w, r, raw)
		return
	}
	decoded, ok := core.DecodedV2(r)
	if !ok {
		s.WriteHandlerError(w, r, fmt.Errorf("the change of an issue holds no decoded request"))
		return
	}
	body := core.V2Body[PatchIssueV2Input](r)
	write, err := chosenWrite(body, decoded.Members)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	switch write {
	case setsIssueState:
		s.patchIssueState(w, r, body)
	case closesIssue:
		s.patchIssueClose(w, r, body)
	case marksIssueStatus:
		s.patchMarkedStatus(w, r, body)
	case changesIssueClaim:
		s.patchIssueClaim(w, r, body)
	case changesIssueStatus:
		s.patchIssueStatusV2(w, r, core.RecoveryHandle[core.StatusChangeRecovery]{})
	default:
		s.patchIssueFieldsV2(w, r, core.RecoveryHandle[core.IssueAdmissionRecovery]{})
	}
}

func (s *Server) patchIssueState(w http.ResponseWriter, r *http.Request, body PatchIssueV2Input) {
	if !slices.Contains(model.IssueStatuses, *body.State) {
		s.WriteHandlerError(w, r, issueStateUnknown())
		return
	}
	asked := func(option *bool) bool { return option != nil && *option }
	s.writeIssueState(w, r, issueStateWrite{
		change: issuekit.StatusChangeInput{
			Status: *body.State, IncludeChildren: asked(body.IncludeChildren), UnlinkChildren: asked(body.UnlinkChildren),
			IncludeParent: asked(body.IncludeParent), DryRun: asked(body.DryRun), ExpectedSeq: body.ExpectedSeq, Actor: body.Actor,
		},
		reason: body.Reason,
		answer: func(answer core.StatusChangeAnswer) any { return s.issueStateChange(r.Context(), answer, body) },
	}, core.RecoveryHandle[core.IssueStateRecovery]{})
}

func (s *Server) patchMarkedStatus(w http.ResponseWriter, r *http.Request, body PatchIssueV2Input) {
	if err := refuseLimitedMarker(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input := issueStatusWriteInput{Status: body.Status, ExpectedSeq: body.ExpectedSeq, WriteID: *body.WriteID, Actor: body.Actor}
	call, err := input.call()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerIssueChange(w, r, call)
}

func (s *Server) patchIssueClose(w http.ResponseWriter, r *http.Request, body PatchIssueV2Input) {
	ctx, key := r.Context(), r.PathValue("key")
	input := core.IssueCloseInput{ExpectedRevision: body.ExpectedRevision, Reason: body.CancelReason, ReasonMember: closeReasonMember}
	if body.RequestID != nil {
		input.RequestID = *body.RequestID
	}
	admission, ok := s.AdmitIssueCloser(w, r, key, input)
	if !ok {
		return
	}
	if _, second := closesLetThrough.LoadOrStore(input.RequestID, true); second {
		routing.WriteJSON(w, http.StatusOK, map[string]any{})
		return
	}
	record, written, ok := s.runIssueClose(w, r, input, admission)
	switch {
	case !ok:
		return
	case record.Code != nil:
		s.writeCloseRecord(w, r, record)
		return
	}
	if !written.Wrote {
		pool, err := s.ReadyPool()
		if err == nil {
			written.Issue, err = issuekit.Of(s.Server).LoadIssue(ctx, pool, key)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.writeIssueChange(w, r, written.Change(ctx, core.IssueWriteCall{
		Writer: admission.Writer, Fields: core.UpdateIssueInput{Status: body.State},
	}), written.Advice)
}
