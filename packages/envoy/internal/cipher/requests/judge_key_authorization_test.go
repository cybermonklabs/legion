package requests

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// This matrix distinguishes vetoes from valid new authority: an owner may grant
// a withheld source, a fresh page may approve a changed profile, and guidance
// never invalidates an existing decision. The judge cannot settle withholding.
func TestJudgeAndPersonWithheldAuthorization(t *testing.T) {
	t.Parallel()
	for _, condition := range []string{"excluded-requester", "denied-project", "unread-project", "never-read-requester-group", "stale-requester-group", "withheld-source", "revoked-enrollment", "invalid-chain", "tier-removed", "cap-lowered", "profile-authority", "guidance-control"} {
		for _, stage := range []string{"before-create", "before-result", "before-use"} {
			for _, person := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/person-%v", condition, stage, person), func(t *testing.T) {
					m, enr, key := newScopedFixture(t)
					directory := groupstest.New()
					directory.Set(approversGroup, fixtureOperator)
					m.Groups = directory
					file := func(cap string) string {
						return policytest.KindsFile(fmt.Sprintf(`{"name":"DEEL_API_KEY","proxy":"example","maxGrant":%q}`, cap), `{"name":"WITHHELD_PROFILE","source":"DEEL_API_KEY","tier":"judge"}`)
					}
					source := policytest.Proxied(policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierJudge, "deel-v1"), 900, "ordinary"), "example")
					if condition == "withheld-source" {
						source.Tags[policy.TagTier] = policy.TierAgent
					}
					if condition == "never-read-requester-group" || condition == "stale-requester-group" {
						source.Tags[policy.TagRequesters] = approversForm
					}
					if condition == "denied-project" || condition == "unread-project" {
						source.Tags[policy.TagProject] = teamProject
					}
					fixtureStore(m).Put(source)
					load := func(cap string) {
						loader := policytest.Loader(fixtureStore(m), fixtureService)
						loader.Groups = directory
						loader.Configuration.ProjectChecks = true
						loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, file(cap)), fixtureService)
						m.Policy = policytest.Bound(t, loader, m.Store, m.clock())
					}
					load("15m")
					dispatch := answerFrom(t, m, judgeRows(publicTeam))
					m.Chain = NewChainVerifier(m.Store, m.Audience, m.Skew, m.Policy)
					m.Chain.Groups = directory
					name := "DEEL_API_KEY"
					var automatic string
					if condition == "withheld-source" {
						name = "WITHHELD_PROFILE"
						auto, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "ordinary automatic use", 600, "DEEL_API_KEY"), "")
						if err != nil || auto.GrantID == nil {
							t.Fatalf("automatic source prerequisite = %+v,%v", auto, err)
						}
						automatic = *auto.GrantID
					}
					var r Request
					mutate := func() {
						changed := source
						changed.Tags = map[string]string{}
						for k, v := range source.Tags {
							changed.Tags[k] = v
						}
						switch condition {
						case "excluded-requester":
							changed.Tags[policy.TagRequesters] = otherPerson
							retag(t, m, changed)
						case "denied-project":
							dispatch.SetRow(teamProject, privateTeam())
							m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
						case "unread-project":
							dispatch.SetProjectsDown(true)
							m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
						case "never-read-requester-group":
							changed.Tags[policy.TagRequesters] = "group:unread@example.com"
							retag(t, m, changed)
						case "stale-requester-group":
							directory.MarkStale(approversGroup)
						case "withheld-source":
							if err := m.RevokeByApprover(t.Context(), automatic, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
								t.Fatal(err)
							}
						case "revoked-enrollment":
							if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set revoked_at=now() where id=$1`, enr); err != nil {
								t.Fatal(err)
							}
						case "invalid-chain":
							if _, err := m.Store.Pool.Exec(t.Context(), `update request_secrets set target_account='foreign' where request_id=$1`, r.ID); err != nil {
								t.Fatal(err)
							}
						case "tier-removed":
							changed.Tags[policy.TagTier] = policy.TierHuman
							retag(t, m, changed)
						case "cap-lowered":
							changed.Tags[policy.TagMaxGrant] = "1s"
							fixtureStore(m).Put(changed)
							load("1s")
						case "profile-authority":
							load("12m")
						case "guidance-control":
							changed.Tags[policy.TagGuidance] = "another valid instruction"
							retag(t, m, changed)
						}
					}
					ask := func() (Request, error) {
						return m.Create(t.Context(), enr, signJudgeable(t, m, key, "ordinary work", 600, name), "")
					}
					if stage == "before-create" {
						if condition == "invalid-chain" {
							r, _ = scopedGrant(t, m, enr, key, name)
						}
						mutate()
					}
					var err error
					r, err = ask()
					// Before the mutation, and for a before-create change the policy still
					// permits a pending request under (guidance, profile, human tier, a
					// withheld source its owner may still grant), creation is a prerequisite:
					// a refusal there would skip the boundary under test. Only a before-create
					// veto may end the row at creation.
					mustCreate := stage != "before-create" || condition == "guidance-control" || condition == "profile-authority" || condition == "tier-removed" || condition == "withheld-source"
					if mustCreate {
						if err != nil || r.State != "pending" || r.RecordID == nil {
							t.Fatalf("creation prerequisite = %+v,%v", r, err)
						}
					} else if err != nil || r.State == "denied" {
						return
					}
					if r.GrantID != nil {
						t.Fatalf("a veto reused a credential: %+v", r)
					}
					if stage == "before-create" && condition == "invalid-chain" {
						return
					} // The forged grant was not reused.
					var mode string
					if err := m.Store.Pool.QueryRow(t.Context(), `select decision_mode from requests where id=$1`, r.ID).Scan(&mode); err != nil {
						t.Fatal(err)
					}
					var claim JudgeKeyClaim
					if mode == "per-key" {
						if person {
							if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
								t.Fatal(err)
							}
						} else {
							claim = keyClaim(t, m, r, name)
						}
					}
					session, err := m.signInToThePage(t.Context(), fixtureOperator)
					if err != nil {
						t.Fatal(err)
					}
					var printed []PersonKeyScope
					if mode == "per-key" {
						printed = personScopes(t, m, r, name)
					}
					decide := func() (KeyDecision, error) {
						if mode == "legacy" {
							var d Decision
							var e error
							if person {
								d, e = m.ApplyPageDecision(t.Context(), *r.RecordID, true, session, m.scopeForDecision(t.Context(), *r.RecordID))
							} else {
								_, e = tryKeyClaim(t, m, r, name)
							}
							return KeyDecision{Decision: d}, e
						}
						if person {
							return m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, printed, true, session)
						}
						return m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
					}
					if stage == "before-result" {
						mutate()
					}
					d, err := decide()
					allowed := condition == "guidance-control" || condition == "profile-authority" && stage == "before-create" || condition == "tier-removed" && stage == "before-create" && person || condition == "withheld-source" && person
					if stage == "before-use" {
						if err != nil || d.GrantID == "" || d.FinalizeError != nil {
							t.Fatalf("positive grant prerequisite = %+v,%v", d, err)
						}
						initial, e := m.Values(t.Context(), d.GrantID, enr, ReleaseCall{})
						if e != nil || initial.Airlock == nil {
							t.Fatalf("positive release prerequisite = %+v,%v", initial, e)
						}
						mutate()
						// Values, proxy value/cache use and the exact reuse primitive all refuse
						// the same invalid aggregate, with no new model or person decision.
						v, e := m.Values(t.Context(), d.GrantID, enr, ReleaseCall{})
						_, _, airErr := m.AirlockValues(t.Context(), d.GrantID)
						_, proxyErr := m.AirlockConnection(t.Context(), initial.Airlock.ProxyPassword)
						erow, err := m.readRowFacts(t.Context(), decisionKey, *r.RecordID)
						if err != nil || erow.holder.ID != enr {
							t.Fatalf("read the request's holder for the reuse: %+v, %v; want enrollment %s", erow.holder, err, enr)
						}
						_, ok, reuseErr := m.reuseLiveGrant(t.Context(), erow.holder, []string{name}, new(600), true, m.Policy.Get(), record.Target{}, projectFacts{}, nil)
						if allowed {
							if e != nil || airErr != nil || proxyErr != nil || reuseErr != nil || !ok || v.Airlock == nil {
								t.Fatalf("valid authority stopped: %v/%v/%v/%v, reuse=%v", e, airErr, proxyErr, reuseErr, ok)
							}
						} else if e == nil || v.Airlock != nil || len(v.Values) != 0 || airErr == nil || proxyErr == nil || ok {
							t.Fatalf("veto released authority: %+v, %v/%v/%v/%v, reuse=%v", v, e, airErr, proxyErr, reuseErr, ok)
						}
						return
					}
					if allowed {
						if err != nil || d.FinalizeError != nil || d.GrantID == "" {
							t.Fatalf("valid scoped authority was refused: %+v,%v", d, err)
						}
					} else if err == nil && d.FinalizeError == nil && d.GrantID != "" {
						t.Fatalf("a veto created a grant: %+v", d)
					}
				})
			}
		}
	}
}
