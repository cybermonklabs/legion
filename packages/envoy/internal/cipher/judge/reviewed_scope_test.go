package judge

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// observedBroker is a Broker that runs beforeRecord before each read of a record again, and keeps
// whether that read came and the scope digest it answered.
type observedBroker struct {
	Broker
	beforeRecord func()
	recordRead   atomic.Bool
	digest       atomic.Value
}

func (b *observedBroker) Record(ctx context.Context, id string) (wire.JudgeHeldRecord, error) {
	if b.beforeRecord != nil {
		b.beforeRecord()
	}
	rec, err := b.Broker.Record(ctx, id)
	b.recordRead.Store(true)
	b.digest.Store(rec.ScopeDigest)
	return rec, err
}

// TestAJudgeDecisionOfAScopeThatChangedAfterItsReviewWritesNothing runs the judge against a real
// cipherd (brokerRig): the model is shown the key as the held answer gives it when the request is
// read again, after the checks and before the model, and the verdict names that read's scope
// digest; a scope that moves while the model answers — the scopes tag of a judged Google service
// account, or the profile a refusal names — makes cipherd answer 409 SCOPE_CHANGED and hand the
// request to its person in the verdict's own transaction: no event, no grant, no decision, one
// request.judged row handed to the person, and the hold ended.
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
			rig := newBrokerRig(t, st, local, cur)
			recordID, requestID := rig.hold(t, keyName, "ACME-12 needs this token", 600)
			observed := &observedBroker{Broker: rig.client}
			guidance := "original guidance"
			if name == "reads_scope_before_model" {
				guidance = "guidance captured after the checks"
				observed.beforeRecord = func() {
					secret.Tags[policy.TagGuidance] = guidance
					local.Put(secret)
					if err := cur.Refresh(t.Context()); err != nil {
						t.Error(err)
					}
				}
			}
			word, reason := Grant, "ACME-12 is the issue this token's read serves"
			if name == "deny_after_profile_change" {
				word, reason = Deny, "reviewed"
			}
			dispatch, model := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(word, reason))
			handler := model.server.Config.Handler
			model.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !observed.recordRead.Load() {
					t.Error("the model was called before the request was read again")
				}
				if name == "deny_after_profile_change" {
					rig.machine.Policy = policytest.Roll(t, rig.machine.Policy, local, st, policytest.ProfilesFile(strings.Replace(profile, "cloud-platform.read-only", "cloud-platform", 1)))
				} else {
					secret.Tags[policy.TagScopes] = "cloud-platform"
					local.Put(secret)
					if err := cur.Refresh(t.Context()); err != nil {
						t.Error(err)
					}
				}
				handler.ServeHTTP(w, r)
			})
			opts := testOptions(t, dispatch, model, newBroker())
			opts.Broker = observed
			opts.Admitted = &Admitted{keys: map[string]AdmittedKey{keyName: {Name: keyName, GuidanceDigest: Digest([]byte(guidance)), Model: testModel, PromptDigest: PromptDigest()}}}
			held, err := rig.client.Record(t.Context(), recordID)
			if err != nil {
				t.Fatalf("the held answer of %s: %v", recordID, err)
			}
			New(t.Context(), opts).consider(t.Context(), newRequest(held))
			if digest, _ := observed.digest.Load().(string); !observed.recordRead.Load() || len(digest) != 64 {
				t.Errorf("the request was read again: %v, its scope digest %q; want one read, a digest of 64 hex digits", observed.recordRead.Load(), digest)
			}
			if name == "reads_scope_before_model" {
				bodies := model.callBodies()
				if len(bodies) != 1 {
					t.Fatalf("model calls=%d", len(bodies))
				}
				data, err := callData(bodies[0])
				if err != nil || len(data.Keys) != 1 || data.Keys[0].Guidance != guidance {
					t.Errorf("the model was not shown the key as the read again answered it: %+v, %v", data, err)
				}
			}
			var events int
			if err := st.Pool.QueryRow(t.Context(), `select count(*) from credential_request_events where record_id = $1`, recordID).Scan(&events); err != nil {
				t.Fatal(err)
			}
			w := rig.written(t, requestID)
			if w.state != "pending" || w.held || events != 0 || w.grants != 0 || w.decisions != 0 || len(w.judged) != 1 || w.judged[0] != requests.JudgedHandedOver {
				t.Fatalf("the reviewed decision left state=%s held=%v events=%d grants=%d decisions=%d judged=%v; want pending, handed to its person, no decision", w.state, w.held, events, w.grants, w.decisions, w.judged)
			}
		})
	}
}
