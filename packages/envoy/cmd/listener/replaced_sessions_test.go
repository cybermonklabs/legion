package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type replacedAnswer struct {
	Replaced []string `json:"replaced"`
	Code     string   `json:"code"`
	Error    string   `json:"error"`
}

func (rig *gateRig) postClaim(t *testing.T, token, sessionID, role, replaced string) (*httptest.ResponseRecorder, replacedAnswer) {
	t.Helper()
	fields := map[string]any{"session_id": sessionID, "role": role}
	if replaced != "" {
		fields["previous_session_id"] = replaced
	}
	recorder := rig.postOn(t, token, "/v1/roles/set", payloadJSON(t, fields))
	var answer replacedAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the claim's answer %s: %v", recorder.Body.String(), err)
	}
	return recorder, answer
}

func (rig *gateRig) holderOf(t *testing.T, role string) string {
	t.Helper()
	claim, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read role %s's claim: %v", role, err)
	}
	return claim.HolderSessionID
}

func (rig *gateRig) replacedOf(t *testing.T, sessionID string) []string {
	t.Helper()
	_, recorder := readSuccessors(t, rig.mux, sessionID)
	requireStatus(t, recorder, http.StatusOK, "the successors of "+sessionID)
	var answer replacedAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the successors of %s: %v", sessionID, err)
	}
	return answer.Replaced
}

func TestAClaimAnswersTheSessionsItsSessionReplacedOfOneOwner(t *testing.T) {
	t.Parallel()
	const first, second, third, stranger = "ses_replaced_first", "ses_replaced_second", "ses_replaced_third", "ses_replaced_stranger"
	rig := newGateRig(t)
	tokens := map[string]string{stranger: rig.personToken(stranger, gateOther)}
	for _, sessionID := range []string{first, second, third} {
		tokens[sessionID] = rig.personToken(sessionID, gatePerson)
	}
	for sessionID, token := range tokens {
		rig.registerOn(t, token, sessionID)
	}
	for _, step := range []struct {
		claimant, replaced string
		want               []string
	}{
		{second, first, []string{first}},
		{third, second, []string{first, second}},
		{third, stranger, []string{first, second}},
		{third, second, []string{first, second}},
	} {
		recorder, answer := rig.postClaim(t, tokens[step.claimant], step.claimant, "replaced-role", step.replaced)
		requireStatus(t, recorder, http.StatusOK, step.claimant+"'s claim naming "+step.replaced)
		if !slices.Equal(answer.Replaced, step.want) {
			t.Errorf("%s's claim naming %s answers replaced %v, want %v", step.claimant, step.replaced, answer.Replaced, step.want)
		}
	}
	rig.registerOn(t, tokens[third], third)
	if got := rig.replacedOf(t, third); !slices.Equal(got, []string{first, second}) {
		t.Errorf("after %s registers again its lookup answers replaced %v, want %v", third, got, []string{first, second})
	}
	if got := rig.replacedOf(t, first); len(got) != 0 {
		t.Errorf("%s replaced %v, want none", first, got)
	}
	if successors, _ := readSuccessors(t, rig.mux, stranger); len(successors.Successors) != 0 {
		t.Errorf("another owner's session has successors %v, want none", successors.Successors)
	}
}

func TestTheListIsWrittenBeforeTheClaimThatNamesAReplacedSession(t *testing.T) {
	t.Parallel()
	const role = "replaced-before-claim"
	rig := newGateRig(t)
	token := rig.personToken(gateClaimant, gatePerson)
	rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
	rig.registerOn(t, token, gateClaimant)
	grantRoleClaim(t, rig.mux, gateReplaced, role, "", false)
	setTakeoverFaults(t, *rig.deps.delivery, takeoverFaultSet{beforeClaimTry: func(string, string) error {
		return errors.New("the listener stopped before it wrote the claim")
	}})
	if recorder, _ := rig.postClaim(t, token, gateClaimant, role, gateReplaced); recorder.Code == http.StatusOK {
		t.Fatalf("the claim that the fault stops answered 200 %s", recorder.Body.String())
	}
	if holder := rig.holderOf(t, role); holder != gateReplaced {
		t.Fatalf("role %s is held by %q after the stopped claim, want %s", role, holder, gateReplaced)
	}
	successors, recorder := readSuccessors(t, rig.mux, gateReplaced)
	requireStatus(t, recorder, http.StatusOK, "the successors of "+gateReplaced)
	if !slices.Equal(successors.Successors, []string{gateClaimant}) {
		t.Errorf("before the claim is written the successors of %s are %v, want [%s]", gateReplaced, successors.Successors, gateClaimant)
	}

	setTakeoverFaults(t, *rig.deps.delivery, takeoverFaultSet{})
	recorder, _ = rig.postClaim(t, token, gateClaimant, role, gateReplaced)
	requireStatus(t, recorder, http.StatusOK, "the claim made again")
	if holder := rig.holderOf(t, role); holder != gateClaimant {
		t.Errorf("role %s is held by %q after the claim made again, want %s", role, holder, gateClaimant)
	}
}

func TestAClaimWhoseReplacedSessionCannotBeRecordedIsNotWritten(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, rig *gateRig)
	}{
		{"the bucket is not open", func(_ *testing.T, rig *gateRig) { rig.deps.known = &session.KnownSessions{} }},
		{"the claimant has no record", func(t *testing.T, rig *gateRig) { rig.forgetKnownRecord(t, gateClaimant) }},
		{"the claimant's record cannot be decoded", func(t *testing.T, rig *gateRig) {
			kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatalf("open the known-session bucket: %v", err)
			}
			if _, err := kv.Put(gateClaimant, []byte(`{"session_id":17}`)); err != nil {
				t.Fatalf("break %s's record: %v", gateClaimant, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, plain = "replaced-unrecorded", "replaced-plain"
			rig := newGateRig(t)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, rig.personToken(gateReplaced, gatePerson), gateReplaced)
			rig.registerOn(t, token, gateClaimant)
			row.lose(t, rig)

			recorder, answer := rig.postClaim(t, token, gateClaimant, role, gateReplaced)
			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
				answer.Code != listenerwire.CodeRoleClaimNotWritten || answer.Error == "" {
				t.Errorf("the claim answered %d (Retry-After %q) %s, want 503 with code %s", recorder.Code,
					recorder.Header().Get("Retry-After"), recorder.Body.String(), listenerwire.CodeRoleClaimNotWritten)
			}
			if holder := rig.holderOf(t, role); holder != "" {
				t.Errorf("role %s is held by %s, want no claim written", role, holder)
			}
			recorder, _ = rig.postClaim(t, gateNoneToken, gateClaimant, plain, "")
			requireStatus(t, recorder, http.StatusOK, "a claim that names no replaced session")
			if holder := rig.holderOf(t, plain); holder != gateClaimant {
				t.Errorf("role %s is held by %q, want %s", plain, holder, gateClaimant)
			}
		})
	}
}
