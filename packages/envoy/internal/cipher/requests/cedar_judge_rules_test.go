package requests

import (
	"crypto/ecdsa"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const (
	// judgeApp is a GitHub App credential ada owns at agent tier with a judge tag, which is the
	// shape the conversion writes a judge permit for. Every request below is made by the
	// package's outsider, whom the owner's own automatic permit does not admit, so it is the
	// judge's permit that answers.
	judgeApp      = "JUDGE_APP"
	judgeAppSecs  = "900"
	judgeLifetime = 600
)

// convertedJudgeApp is a broker whose live policy is the policies cedarconvert writes for that
// App, read back as a revision, with a model judge wired: the profiles file is read once to build
// the conversion's inputs, and the machine below serves the rows alone, as a broker does after
// the conversion. sessionDefault tags the credential default-grant=session, which gives a request
// that signs no lifetime a session-long one.
//
// The policies are the converter's own. Nothing here writes a permit: the three rules this test
// is about are the machine's, and a permit written by hand could allow what the converter never
// does and so prove nothing about the broker that ships.
func convertedJudgeApp(t *testing.T, sessionDefault bool) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	raw := policytest.TypeSecret(judgeApp, cedarOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	raw.Tags[policy.TagJudge] = judgeAppSecs
	if sessionDefault {
		raw.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	}
	local := memory.New(raw)
	// The profiles file is read once, only to build the conversion's inputs. The broker below loads
	// with no file at all, as one does after the conversion.
	st := storetest.Open(t)
	profiles := policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile(judgeApp)))
	tags := policytest.Loader(local)
	tags.Profiles, tags.JudgeEnabled = profiles, true
	applied, source := conversionSource(t, tags, "")
	loader := policytest.Loader(local)
	loader.Policies = rowSource{rows: convertedRows(t, applied, profiles, judgeApp, source, cedarOwner, "123")}
	loader.JudgeEnabled = true
	current := policytest.Bound(t, loader, st, nil)
	if _, served := current.Get().Secrets[judgeApp]; !served {
		t.Fatalf("the converted revision serves %s to nobody; every case below rests on it being served from its rows", judgeApp)
	}
	operator := outsider
	enrollmentID, key := newEnrollment(t, st, "session", "box-"+t.Name(), &operator, nil)
	m := &Machine{
		Store: st, Persons: &enroll.Service{}, Policy: current, Secrets: local,
		PendingTTL: 12 * time.Hour, Audience: testAudience, Skew: time.Minute,
		Replay: replayer(st), Subjects: identities(t), Judge: func(PendingRequest) {},
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, current)
	return m, enrollmentID, key
}

// settleAsJudge is the model judge's settle of the record, as the judge route makes it.
func settleAsJudge(t *testing.T, m *Machine, recordID string) (Decision, error) {
	t.Helper()
	return m.ApplyJudgeDecision(t.Context(), recordID, "test-judge",
		map[string]any{"verdict": "grant"}, m.scopeForDecision(t.Context(), recordID))
}

// TestConvertedJudgePermitKeepsTheMachinesOwnRules: the permit the conversion writes for a
// judge-tagged App admits the judge's kind for a requester the owner's automatic permit does not
// cover, and Cedar answers "judge" for each request below. The machine's own rules are narrower
// than that permit and still decide: Cedar may narrow who settles a request and never widen it.
//
// Two of those rules are read here, each with the control that removes its one fact and leaves
// the judge deciding:
//
//   - a name withheld from the session is the owner's to approve, whatever the policy permits
//     (the withheld rule in ApplyJudgeDecision's path);
//   - a request that names no lifetime is settled by nobody (record.MayJudge).
//
// The third rule, that the judge decides no App of a project the session cannot see
// (judgeMayDecide), is read by TestConvertedJudgePermitLeavesAPrivateProjectToAPerson.
func TestConvertedJudgePermitKeepsTheMachinesOwnRules(t *testing.T) {
	t.Parallel()

	t.Run("a withheld name is not the judge's to settle", func(t *testing.T) {
		t.Parallel()
		// The control first: the same request, the same converted permits, nothing withheld.
		control, controlEnrollment, controlKey := convertedJudgeApp(t, false)
		handed := watchJudge(control)
		req := pendingJudgeable(t, control, controlEnrollment, controlKey, "ACME-12 needs the App", judgeLifetime, judgeApp)
		if !req.JudgeDeciding || len(handed.handed) != 1 {
			t.Fatalf("the control's request waits on %v, handed to the judge %d times; want the judge, under the permit the conversion wrote", req.Approver, len(handed.handed))
		}
		if dec, err := settleAsJudge(t, control, *req.RecordID); err != nil || dec.GrantID == "" {
			t.Fatalf("the control's judge settle = %+v, %v; want a grant, so the refusal below is the withholding's", dec, err)
		}

		m, enrollmentID, key := convertedJudgeApp(t, false)
		if _, err := m.Store.Pool.Exec(t.Context(),
			`insert into withheld_secrets (enrollment_id, name) values ($1,$2)`, enrollmentID, judgeApp); err != nil {
			t.Fatalf("withhold %s: %v", judgeApp, err)
		}
		withheld := pendingJudgeable(t, m, enrollmentID, key, "ACME-12 needs the App", judgeLifetime, judgeApp)
		_, err := settleAsJudge(t, m, *withheld.RecordID)
		if !errors.Is(err, record.ErrNotApprover) || !strings.Contains(err.Error(), "withheld") {
			t.Fatalf("the judge's settle of a withheld name = %v; want ErrNotApprover saying it is withheld, whatever the converted permit allows", err)
		}
		if settled := readDecided(t, m, *withheld.RecordID); settled.events != 0 {
			t.Errorf("the refused settle wrote %d decision events; a judge that may not settle decides nothing", settled.events)
		}
	})

	t.Run("a request that names no lifetime is not the judge's to settle", func(t *testing.T) {
		t.Parallel()
		// The control first: the same credential and the same permits, with a lifetime signed.
		control, controlEnrollment, controlKey := convertedJudgeApp(t, true)
		bounded := pendingJudgeable(t, control, controlEnrollment, controlKey, "ACME-12 needs the App", judgeLifetime, judgeApp)
		if dec, err := settleAsJudge(t, control, *bounded.RecordID); err != nil || dec.GrantID == "" {
			t.Fatalf("the control's judge settle of a bounded request = %+v, %v; want a grant", dec, err)
		}

		// A request that reaches the judge with no lifetime is one a broker running no judge
		// left pending: Create bounds every request it hands a judge by the permit's seconds.
		m, enrollmentID, key := convertedJudgeApp(t, true)
		m.Judge = nil
		req, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID),
			signRequest(t, m, key, "ACME-12 needs the App", judgeApp), "")
		if err != nil || req.State != "pending" || req.RecordID == nil || req.LifetimeSeconds != nil {
			t.Fatalf("Create on a broker with no judge = %+v, %v; want a pending request that names no lifetime", req, err)
		}
		m.Judge = func(PendingRequest) {}
		dec, err := settleAsJudge(t, m, *req.RecordID)
		if !errors.Is(err, record.ErrNotJudgeable) || !strings.Contains(err.Error(), "names no lifetime") {
			t.Fatalf("the judge's settle of a request that names no lifetime = %+v, %v; want ErrNotJudgeable naming the lifetime", dec, err)
		}
		if settled := readDecided(t, m, *req.RecordID); settled.events != 0 {
			t.Errorf("the refused settle wrote %d decision events; want none", settled.events)
		}
	})
}
