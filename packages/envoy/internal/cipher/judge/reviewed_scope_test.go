package judge

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

type reviewedRequests struct {
	*requests.Machine
	beforeScope func()
	// atScope runs as the run reads its scope, before the machine reads it.
	atScope   func()
	scopeRead atomic.Bool
	digest    string
}

func (m *reviewedRequests) ReadKeyRequest(ctx context.Context, id string) (requests.KeyRequestState, error) {
	state, err := m.Machine.ReadKeyRequest(ctx, id)
	if m.beforeScope != nil && !m.scopeRead.Load() {
		m.beforeScope()
	}
	return state, err
}

func (m *reviewedRequests) KeyScope(ctx context.Context, id, name string) (*policy.Set, requests.KeyScope, error) {
	if m.atScope != nil {
		m.atScope()
	}
	set, shown, err := m.Machine.KeyScope(ctx, id, name)
	m.scopeRead.Store(true)
	m.digest = shown.Digest
	return set, shown, err
}

func TestAJudgeDecisionOfAScopeThatChangedAfterItsReviewWritesNothing(t *testing.T) {
	for _, name := range []string{"reads_scope_before_model", "approve_after_scopes_tag_change", "deny_after_profile_change"} {
		t.Run(name, func(t *testing.T) {
			st := storetest.Open(t)
			secret := policytest.Judged(policytest.TypeSecret("GOOGLE_TOKEN", testApprover, policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount)), 900, "original guidance")
			secret.Tags[policy.TagScopes] = "cloud-platform.read-only"
			local := memory.New(secret)
			profile := `{"name":"GOOGLE_READ","source":"GOOGLE_TOKEN","google":{"scopes":["cloud-platform.read-only"]}}`
			cur := policytest.BoundCurrent(t, local, st)
			keyName := "GOOGLE_TOKEN"
			if name == "deny_after_profile_change" {
				cur = policytest.Roll(t, cur, local, st, policytest.ProfilesFile(profile))
				keyName = "GOOGLE_READ"
			}
			service, err := enroll.New(enroll.Service{Store: st}, requests.PendingEnder{})
			if err != nil {
				t.Fatal(err)
			}
			m := &requests.Machine{Store: st, Policy: cur, Secrets: local, PendingTTL: time.Hour, Audience: "scope-judge", Skew: time.Minute, Replay: service.Replay, Subjects: ciphertest.Identities(t)}
			enr, key := ciphertest.InsertSession(t, st.Pool, testApprover)
			var p requests.PendingRequest
			m.Judge = func(pending requests.PendingRequest) { p = pending }
			signed, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: keyName, Actions: []string{"inject"}}}, "ACME-12 needs this token", "", new(600), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			req, err := m.Create(t.Context(), enr, signed, "")
			if err != nil || req.RecordID == nil || p.RecordID == "" {
				t.Fatalf("Create = %+v, %v; want judge-held request", req, err)
			}
			reviewed := &reviewedRequests{Machine: m}
			if name == "reads_scope_before_model" {
				reviewed.beforeScope = func() {
					secret.Tags[policy.TagGuidance] = "guidance captured after the checks"
					local.Put(secret)
					if err := cur.Refresh(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
			}
			word := Grant
			if name == "deny_after_profile_change" {
				word = Deny
			}
			dispatch, model := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(word, "reviewed"))
			handler := model.server.Config.Handler
			model.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !reviewed.scopeRead.Load() {
					t.Error("model called before KeyScope read the reviewed digest")
				}
				if name == "deny_after_profile_change" {
					m.Policy = policytest.Roll(t, m.Policy, local, st, policytest.ProfilesFile(strings.Replace(profile, "cloud-platform.read-only", "cloud-platform", 1)))
				} else {
					secret.Tags[policy.TagScopes] = "cloud-platform"
					local.Put(secret)
					if err := cur.Refresh(t.Context()); err != nil {
						t.Error(err)
					}
				}
				handler.ServeHTTP(w, r)
			})
			opts := testOptions(t, dispatch, model, newRequests())
			opts.Requests = reviewed
			opts.Policy = cur
			New(t.Context(), opts).consider(t.Context(), p)
			if !reviewed.scopeRead.Load() || len(reviewed.digest) != 64 {
				t.Errorf("reviewed scope read=%v digest=%q", reviewed.scopeRead.Load(), reviewed.digest)
			}
			if name == "reads_scope_before_model" {
				model.mu.Lock()
				bodies := append([][]byte(nil), model.bodies...)
				model.mu.Unlock()
				if len(bodies) != 1 {
					t.Fatalf("model calls=%d", len(bodies))
				}
				data, err := callData(bodies[0])
				if err != nil || len(data.Keys) != 1 || data.Keys[0].Guidance != "guidance captured after the checks" {
					t.Errorf("model input did not use the captured set: %+v, %v", data, err)
				}
			}
			var state string
			var held bool
			if err := st.Pool.QueryRow(t.Context(), `select state,exists(select 1 from request_secrets k where k.request_id=requests.id and k.key_controller='judge' and k.key_result='pending' and requests.judge_until>now()) from requests where id=$1`, req.ID).Scan(&state, &held); err != nil {
				t.Fatal(err)
			}
			var events, grants, decisions, handovers int
			if err := st.Pool.QueryRow(t.Context(), `select (select count(*) from credential_request_events where record_id=$1),(select count(*) from grants where request_id=$2),(select count(*) from audit where request_id=$2 and kind in ('request.granted','request.denied')),(select count(*) from audit where request_id=$2 and kind='request.key-handed-over')`, p.RecordID, req.ID).Scan(&events, &grants, &decisions, &handovers); err != nil {
				t.Fatal(err)
			}
			if state != "pending" || held || events != 0 || grants != 0 || decisions != 0 || handovers != 1 {
				t.Fatalf("reviewed decision left state=%s held=%v events=%d grants=%d decisions=%d handovers=%d; want pending, handed to person, no decision", state, held, events, grants, decisions, handovers)
			}
		})
	}
}

// TestAJudgeDenialWhoseRequestersTagChangedAfterItsChecksWritesNothing: DEEL_KEY lists the
// session's person in its requesters tag when the session asks, and the request waits on the
// judge. The tag then names another person, so the run's policy check denies the key to the
// session for good, and the run goes on to refuse the request on that check. As the run reads its
// scope, the broker loads a revision that lists the person again: a requesters tag, which the
// scope digest does not hold, is all that changed. The refusal rests on the run's check and on no
// verdict of the model's, and the checks the decision makes again under its fenced set let the
// judge decide the request, so it writes nothing, and the run hands the request to its person,
// whom the policy now lets ask.
func TestAJudgeDenialWhoseRequestersTagChangedAfterItsChecksWritesNothing(t *testing.T) {
	st := storetest.Open(t)
	listed := func(requesters string) memory.Secret {
		return policytest.Judged(policytest.ListedSecret("DEEL_KEY", testApprover, policy.TierHuman, requesters, "deel-v1"), 900, "")
	}
	local := memory.New(listed(testApprover))
	cur := policytest.BoundCurrent(t, local, st)
	relist := func(requesters string) {
		local.Put(listed(requesters))
		if err := cur.Refresh(t.Context()); err != nil {
			t.Error(err)
		}
	}
	service, err := enroll.New(enroll.Service{Store: st}, requests.PendingEnder{})
	if err != nil {
		t.Fatal(err)
	}
	m := &requests.Machine{Store: st, Policy: cur, Secrets: local, PendingTTL: time.Hour, Audience: "scope-judge", Skew: time.Minute, Replay: service.Replay, Subjects: ciphertest.Identities(t)}
	enr, key := ciphertest.InsertSession(t, st.Pool, testApprover)
	var p requests.PendingRequest
	m.Judge = func(pending requests.PendingRequest) { p = pending }
	signed, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "DEEL_KEY", Actions: []string{"inject"}}}, "ACME-12 needs this key", "", new(600), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req, err := m.Create(t.Context(), enr, signed, "")
	if err != nil || req.RecordID == nil || p.RecordID == "" {
		t.Fatalf("Create = %+v, %v; want judge-held request", req, err)
	}
	relist("someone@example.com")
	checked := cur.Get().Head.Revision
	reviewed := &reviewedRequests{Machine: m, atScope: func() { relist(testApprover) }}
	dispatch, model := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Deny, "unused"))
	opts := testOptions(t, dispatch, model, newRequests())
	opts.Requests = reviewed
	opts.Policy = cur
	New(t.Context(), opts).consider(t.Context(), p)
	if !reviewed.scopeRead.Load() || cur.Get().Head.Revision == checked {
		t.Fatalf("the run read its scope %v at revision %d; want it read after the checks' revision %d moved", reviewed.scopeRead.Load(), cur.Get().Head.Revision, checked)
	}
	var state string
	var held bool
	if err := st.Pool.QueryRow(t.Context(), `select state,exists(select 1 from request_secrets k where k.request_id=requests.id and k.key_controller='judge' and k.key_result='pending' and requests.judge_until>now()) from requests where id=$1`, req.ID).Scan(&state, &held); err != nil {
		t.Fatal(err)
	}
	var events, decisions, handovers int
	var policyCheck string
	if err := st.Pool.QueryRow(t.Context(), `select (select count(*) from credential_request_events where record_id=$1),(select count(*) from audit where request_id=$2 and kind in ('request.granted','request.denied')),(select count(*) from audit where request_id=$2 and kind='request.key-handed-over'),
		coalesce((select c->>'detail' from audit a, jsonb_array_elements(a.detail->'checks') c where a.request_id=$2 and a.kind='request.judged' and c->>'check'=$3), '')`,
		p.RecordID, req.ID, checkPolicy).Scan(&events, &decisions, &handovers, &policyCheck); err != nil {
		t.Fatal(err)
	}
	if state != "pending" || held || events != 0 || decisions != 0 || handovers != 1 {
		t.Fatalf("the refusal decided under a later revision left state=%s held=%v events=%d decisions=%d handovers=%d; want pending, handed to its person, no decision", state, held, events, decisions, handovers)
	}
	if !strings.Contains(policyCheck, "the policy denies DEEL_KEY to this session now") {
		t.Fatalf("the run's policy check recorded %q; want the final denial its checks read", policyCheck)
	}
}
