package requests

import (
	"crypto/ecdsa"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// convertedProjectApp is convertedJudgeApp's rig with the App tagged with project, served by a
// broker that reads Dispatch (Configuration.ProjectChecks), whose stand-in holds PRIV private and
// TEAM public (dispatchRows). The policies are cedarconvert's own: the converted permit carries
// the project condition the converter writes, which reads the state Dispatch gives, so a session
// that does not name a private project is refused by the policy before any rule of the machine's
// is reached.
func convertedProjectApp(t *testing.T, project string) *Machine {
	t.Helper()
	raw := policytest.TypeSecret(judgeApp, cedarOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	raw.Tags[policy.TagJudge] = judgeAppSecs
	raw.Tags[policy.TagProject] = project
	local := memory.New(raw)
	st := storetest.Open(t)
	profiles := policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile(judgeApp)))
	tags := policytest.Loader(local)
	tags.Profiles, tags.JudgeEnabled = profiles, true
	tags.Configuration.ProjectChecks = true
	applied, source := conversionSource(t, tags, "")
	loader := policytest.Loader(local)
	loader.Configuration.ProjectChecks = true
	loader.Policies = rowSource{rows: convertedRows(t, applied, profiles, judgeApp, source, cedarOwner, "123")}
	loader.JudgeEnabled = true
	current := policytest.Bound(t, loader, st, nil)
	if _, served := current.Get().Secrets[judgeApp]; !served {
		t.Fatalf("the converted revision serves %s to nobody; every case below rests on it being served from its rows", judgeApp)
	}
	m := &Machine{
		Store: st, Persons: &enroll.Service{}, Policy: current, Secrets: local,
		PendingTTL: 12 * time.Hour, Audience: testAudience, Skew: time.Minute,
		Replay: replayer(st), Subjects: identities(t), Judge: func(PendingRequest) {},
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, current)
	answerFrom(t, m, dispatchWithOwner())
	return m
}

// projectSession is a session of person's whose enrollment names projects, as a session that
// works on them records them.
func projectSession(t *testing.T, m *Machine, person string, projects ...string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	operator := person
	enrollmentID, key := newEnrollment(t, m.Store, "session", "box-"+person+"-"+t.Name(), &operator, nil)
	nameProjects(t, m, enrollmentID, projects...)
	return enrollmentID, key
}

// TestConvertedJudgePermitLeavesAPrivateProjectToAPerson is the third of the machine's own rules
// over the converter's policies (TestConvertedJudgePermitKeepsTheMachinesOwnRules holds the other
// two): the model judge decides no request of an App a private project owns, whatever the permit
// the conversion wrote allows. The judge's own token names no person, so it may see no private
// project, and settling such a request would grant in the name of an approver the project's rule
// may hide it from.
//
// The first subtest shows that Dispatch's answer reaches the decision at all. Without it the
// refusal below could be the policy's or a missing fact's rather than the judge's rule, and a
// build that never read the project would pass.
func TestConvertedJudgePermitLeavesAPrivateProjectToAPerson(t *testing.T) {
	t.Parallel()

	t.Run("the project fact reaches the decision", func(t *testing.T) {
		t.Parallel()
		m := convertedProjectApp(t, privProject)
		named, namedKey := projectSession(t, m, cedarOwner, privProject)
		request, err := m.Create(t.Context(), fixturePrincipal(t, m, named), signRequest(t, m, namedKey, "ACME-12 needs the App", judgeApp), "")
		if err != nil || request.State != "granted" {
			t.Fatalf("a request by the owner's session naming %s = %+v, %v; want it granted: the converted permit admits a private project to a session that names it", privProject, request, err)
		}
		blind, blindKey := projectSession(t, m, cedarOwner)
		request, err = m.Create(t.Context(), fixturePrincipal(t, m, blind), signRequest(t, m, blindKey, "ACME-12 needs the App", judgeApp), "")
		deniedFor(t, "a request by the owner's session naming no project", request, err, judgeApp, policy.ReasonProjectNotNamed)
	})

	t.Run("the judge settles no request of a private project's App", func(t *testing.T) {
		t.Parallel()
		// The control first: the same App, the same permits and the same session, in a project
		// Dispatch holds public.
		control := convertedProjectApp(t, teamProject)
		controlSession, controlKey := projectSession(t, control, insider, teamProject)
		handed := watchJudge(control)
		req := pendingJudgeable(t, control, controlSession, controlKey, "ACME-12 needs the App", judgeLifetime, judgeApp)
		if !req.JudgeDeciding || len(handed.handed) != 1 {
			t.Fatalf("the control's request waits on %v, handed to the judge %d times; want the judge, under the permit the conversion wrote", req.Approver, len(handed.handed))
		}
		if dec, err := settleAsJudge(t, control, *req.RecordID); err != nil || dec.GrantID == "" {
			t.Fatalf("the control's judge settle = %+v, %v; want a grant, so the refusal below is the project's", dec, err)
		}

		m := convertedProjectApp(t, privProject)
		enrollmentID, key := projectSession(t, m, insider, privProject)
		// The request is handed to the judge, as it is under the tags: the machine refuses the
		// judge's own decision, below (TestTheJudgeDecidesTheSameAfterTheConversion compares both).
		private := pendingJudgeable(t, m, enrollmentID, key, "ACME-12 needs the App", judgeLifetime, judgeApp)
		_, err := settleAsJudge(t, m, *private.RecordID)
		if !errors.Is(err, record.ErrNotApprover) {
			t.Fatalf("the judge's settle of a private project's App = %v; want record.ErrNotApprover, whatever the converted permit allows", err)
		}
		if settled := readDecided(t, m, *private.RecordID); settled.events != 0 || settled.state != "pending" {
			t.Errorf("after the refused settle the record is %+v; want it untouched and pending, with no decision event", settled)
		}
	})
}
