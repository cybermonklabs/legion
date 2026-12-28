package requests

import (
	"cmp"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// judgeArm is one broker over the stored secret of a judgeCase. facts is what its answers can turn
// on, and holds no credential, no value and no address of one.
type judgeArm struct {
	name    string
	facts   string
	machine *Machine
}

// judgeAnswer is what an arm answers a request, and then the model judge's settle of it.
type judgeAnswer struct {
	State, Decision, Approver string
	LifetimeSeconds           int
	JudgeDeciding             bool
	HandedToJudge             int
	Denied                    string // a denied request's detail
	Settled                   string // "granted", "refused", and "" for a request that waits on nobody
	Record                    string // the state of the request's record, and how many decisions it holds
	Why                       string // the rule that refused the judge
	Audit                     string // each audit row of the request, less what names this one broker's request
	// Scope is what an approval of the name covers (ScopeDigest), taken over one record ID for both
	// brokers: a record opened before the conversion must be approvable after it, unchanged.
	Scope string
}

// judgeCase is one stored secret and one request for it.
type judgeCase struct {
	name     string
	tags     map[string]string // over those of ada's agent-tier App with a judge tag
	unserved string            // why the tags serve the App to nobody, and "" where they serve it
	person   string
	account  string   // the account of the pod that asks, where no person does
	projects []string // the projects the session names, on a broker that reads Dispatch
	withheld bool
	lifetime int // 0 signs none
	// judgeRuns leaves the judge running for a request that signs no lifetime, which then gets the
	// judge's bound. Without it such a request is one that a broker with no judge left pending.
	judgeRuns bool
	// state and granted are what the tags decide: how the state of the request begins, and whether the
	// model judge's settle of it grants.
	state   string
	granted bool
	// refusals is the rule that refuses the judge under the tags and after the conversion, where the
	// two are not one, and denials the words of a denial. Each is nil for every other case, whose arms
	// must then agree on that as well.
	refusals, denials *[2]string
}

// servedToNobody is the state of a request for a name the broker serves to no session.
const servedToNobody = "served to nobody"

func (c judgeCase) ask(t *testing.T, m *Machine) (answer judgeAnswer, policies []string) {
	t.Helper()
	if _, served := m.Policy.Get().Secrets[judgeApp]; !served {
		return judgeAnswer{State: servedToNobody}, nil
	}
	var enrollment string
	var key *ecdsa.PrivateKey
	if c.account != "" {
		enrollment, key = newServiceEnrollment(t, m.Store, fixtureService, c.account, "pod-"+t.Name())
	} else {
		enrollment, key = projectSession(t, m, c.person, c.projects...)
	}
	if c.withheld {
		if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1,$2)`, enrollment, judgeApp); err != nil {
			t.Fatalf("withhold %s: %v", judgeApp, err)
		}
	}
	const reason = "ACME-12 needs the App"
	handed := watchJudge(m)
	var compact string
	switch {
	case c.lifetime != 0:
		compact = signJudgeable(t, m, key, reason, c.lifetime, judgeApp)
	case c.judgeRuns:
		compact = signRequest(t, m, key, reason, judgeApp)
	default:
		compact, m.Judge = signRequest(t, m, key, reason, judgeApp), nil
	}
	request, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), compact, "")
	if err != nil {
		return judgeAnswer{State: "error: " + err.Error()}, nil
	}
	if m.Judge == nil {
		m.Judge = func(PendingRequest) {}
	}
	answer = judgeAnswer{State: request.State, JudgeDeciding: request.JudgeDeciding, HandedToJudge: len(handed.handed)}
	defer func() { answer.Audit = requestAudit(t, m, request.ID) }()
	answer.Scope = ScopeDigest(m.Policy.Get(), "one record for both brokers", []string{judgeApp}, nil)
	for _, decided := range request.Secrets {
		answer.Decision, policies = decided.Decision, decided.Policies
	}
	if request.Approver != nil {
		answer.Approver = *request.Approver
	}
	if request.LifetimeSeconds != nil {
		answer.LifetimeSeconds = *request.LifetimeSeconds
	}
	if request.State == "denied" && request.Detail != nil {
		answer.Denied = *request.Detail
	}
	if request.State != "pending" || request.RecordID == nil {
		return answer, policies
	}
	decision, err := settleAsJudge(t, m, *request.RecordID)
	switch {
	case err == nil && decision.GrantID != "":
		answer.Settled = "granted"
	case err == nil:
		answer.Settled, answer.Why = "refused", decision.State
	case errors.Is(err, record.ErrNotJudgeable):
		answer.Settled, answer.Why = "refused", record.ErrNotJudgeable.Error()
	case errors.Is(err, record.ErrNotApprover):
		answer.Settled, answer.Why = "refused", record.ErrNotApprover.Error()
	case errors.Is(err, ErrJudgeHoldEnded):
		answer.Settled, answer.Why = "refused", ErrJudgeHoldEnded.Error()
	default:
		// Nothing here expects another failure, so it stays in the comparison.
		answer.Settled = "failed: " + err.Error()
	}
	settled := readDecided(t, m, *request.RecordID)
	answer.Record = fmt.Sprintf("%s after %d decisions", settled.state, settled.events)
	return answer, policies
}

// requestAudit is each audit row of the request, in order: its kind, its actor's kind and its
// detail. Left out is what differs between two brokers whatever decides: the time a pending request
// ends, the policy revision, the record's own ID, and the scope digest, which is taken over that ID
// (judgeAnswer.Scope compares what it covers).
func requestAudit(t *testing.T, m *Machine, requestID string) string {
	t.Helper()
	var rows string
	if err := m.Store.Pool.QueryRow(t.Context(),
		`select coalesce(string_agg(kind || ' by ' || split_part(actor, ':', 1) || ' ' ||
			(detail - 'pending_expires_at' - 'policy_revision' - 'record_id' - 'scope_digest')::text, E'\n      ' order by id), '')
		from audit where request_id = $1`, requestID).Scan(&rows); err != nil {
		t.Fatalf("read the audit of request %s: %v", requestID, err)
	}
	if rows == "" {
		t.Fatalf("request %s has no audit row, so its audit cannot be compared", requestID)
	}
	return rows
}

// armFacts is what decides raw in one arm: source is the secret as that arm reads it, and rows the
// policies converted from it, none where the tags decide.
func armFacts(raw memory.Secret, source policy.Secret, rows policyrev.Rows) string {
	floor, permits := "none", 0
	for _, row := range rows.Policies {
		switch {
		case strings.HasPrefix(row.ID, "converted/"+judgeApp+"/use/"):
			permits++
		case strings.HasPrefix(row.ID, "converted/"+judgeApp+"/floor"):
			floor = row.ID + " admits a person alone"
			if strings.Contains(row.Text, `context.decision == "judge"`) {
				floor = row.ID + " admits a judge or a person"
			}
		}
	}
	_, tagged := raw.Tags[policy.TagJudge]
	return fmt.Sprintf("owner %s; tier tag %q, read as %q; judge tag present: %t, read as %d seconds; admin read as %t; floor: %s; use permits: %d",
		source.Owner, raw.Tags[policy.TagTier], source.Tier, tagged, source.Judge, source.Admin, floor, permits)
}

// judgeMachine is a broker with a model judge, whose policy is what loader loads.
func judgeMachine(t *testing.T, loader policy.Loader, secrets *memory.Store) *Machine {
	t.Helper()
	st := storetest.Open(t)
	current := policytest.Bound(t, loader, st, nil)
	m := &Machine{
		Store: st, Persons: &enroll.Service{}, Policy: current, Secrets: secrets,
		PendingTTL: 12 * time.Hour, Audience: testAudience, Skew: time.Minute,
		Replay: replayer(st), Subjects: identities(t), Judge: func(PendingRequest) {},
		ServicesByAccount: map[string]string{fixtureSubject: fixtureService},
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, current)
	if loader.Configuration.ProjectChecks {
		answerFrom(t, m, dispatchWithOwner())
	}
	return m
}

// dispatchWithOwner is dispatchRows with the App's owner listed on the private project, so that her
// own request there is one the project admits.
func dispatchWithOwner() map[string]projectaccesstest.Row {
	rows := dispatchRows(publicTeam)
	private := rows[privProject]
	private.Listed = append(slices.Clone(private.Listed), cedarOwner)
	rows[privProject] = private
	return rows
}

// conversionSource is what the boot hands the converter for judgeApp under tags: the set the
// profiles are applied to, and the App as that set's own listing serves it, its tier and its judge
// tag with it (Set.GitHubAppConversionSources). Profiles.SecretOfTags is no stand-in: it reads
// neither, and the converter then writes the App the strictest floor there is. It requires that the
// tags serve the App, or refuse it for the reason unserved.
func conversionSource(t *testing.T, tags policy.Loader, unserved string) (*policy.Set, policy.Secret) {
	t.Helper()
	stored, err := tags.Load(t.Context())
	if err != nil {
		t.Fatalf("load the policy the conversion reads: %v", err)
	}
	applied := tags.ApplyProfiles(stored)
	sources, refused := stored.GitHubAppConversionSources(tags.Configuration.Prefix, applied)
	source, held := sources[judgeApp]
	if !held || refused[judgeApp] != unserved {
		t.Fatalf("the listing holds %s: %t, and the tags serve it to nobody for %q; want it held, and %q", judgeApp, held, refused[judgeApp], unserved)
	}
	return applied, source
}

// judgeArms is raw under two brokers: one that its tags decide, and one after a conversion that
// reads it as the boot's does (cedarsource.Source.Convert). unserved is why the tags serve it to nobody,
// and "" where they serve it.
func judgeArms(t *testing.T, raw memory.Secret, readsDispatch bool, unserved string) []judgeArm {
	t.Helper()
	secrets := memory.New(raw)
	text := policytest.ProfilesFile(policytest.AppProfile(judgeApp))
	profiles := policytest.Profiles(t, text, fixtureService)
	configured := func() policy.Loader {
		loader := policytest.Loader(secrets, fixtureService)
		loader.Configuration.ProjectChecks, loader.JudgeEnabled = readsDispatch, true
		return loader
	}
	tags := configured()
	tags.Profiles = profiles
	applied, source := conversionSource(t, tags, unserved)
	rows := convertedUnserved(t, applied, profiles, judgeApp, source, cedarOwner, "123", unserved)
	converted := configured()
	converted.Policies = rowSource{rows: rows}
	return []judgeArm{
		{"1 the tags, before the conversion", armFacts(raw, source, policyrev.Rows{}), judgeMachine(t, tags, secrets)},
		{"2 converted as the boot reads it", armFacts(raw, source, rows), judgeMachine(t, converted, secrets)},
	}
}

// TestTheJudgeDecidesTheSameAfterTheConversion: one stored secret, one request and one person, before
// the conversion and after it. Before it the judge's rule is judgeKey: a judge tag gives the judge its
// requests, whatever the tier, and an admin tag takes them away. The conversion must answer each case
// as that rule does: those the judge grants, those it may not decide, and the owner's own.
func TestTheJudgeDecidesTheSameAfterTheConversion(t *testing.T) {
	t.Parallel()
	const otherAccount = "system:serviceaccount:example:another-sa"
	judgeBound, err := strconv.Atoi(judgeAppSecs)
	if err != nil {
		t.Fatal(err)
	}
	serviceAgent := map[string]string{policy.TagOwner: fixtureService}
	serviceHuman := map[string]string{policy.TagOwner: fixtureService, policy.TagTier: policy.TierHuman}
	// The tags name no reason for a denial of a service's own secret, and the policies always name one.
	serviceDenials := [2]string{"policy denies at least one requested secret", judgeApp + ": " + policy.ReasonNoPolicyPermits}
	for _, c := range []judgeCase{
		{name: "the owner's own request", person: cedarOwner, lifetime: judgeLifetime, state: "granted"},
		{name: "the judge grants", person: outsider, lifetime: judgeLifetime, state: "pending", granted: true},
		{name: "the judge grants at the human tier", tags: map[string]string{policy.TagTier: policy.TierHuman},
			person: outsider, lifetime: judgeLifetime, state: "pending", granted: true},
		{name: "a withheld name", person: outsider, withheld: true, lifetime: judgeLifetime, state: "pending"},
		{name: "a request that names no lifetime", tags: map[string]string{policy.TagDefaultGrant: policy.DefaultGrantSession},
			person: outsider, state: "pending"},
		{name: "an administrator's App", person: outsider, lifetime: judgeLifetime, state: "pending", tags: map[string]string{
			policy.TagTier: policy.TierHuman, policy.TagAdmin: policy.AdminTrue, policy.TagMaxGrant: "1h",
			policy.TagRequesters: cedarOwner + " " + outsider},
			// The same decision for another reason. Its tags leave the request to ada, so the judge is
			// not its approver; converted, the App has no judge permit, so its request is no judge's at
			// all. Nobody meets either sentence: they answer the judge's own attempt, and neither
			// broker hands the judge this request, which is required below.
			refusals: &[2]string{record.ErrNotApprover.Error(), record.ErrNotJudgeable.Error()}},
		{name: "the judge grants in a public project", tags: map[string]string{policy.TagProject: teamProject},
			person: insider, projects: []string{teamProject}, lifetime: judgeLifetime, state: "pending", granted: true},
		{name: "a private project", tags: map[string]string{policy.TagProject: privProject},
			person: insider, projects: []string{privProject}, lifetime: judgeLifetime, state: "pending"},
		{name: "the owner's own request in a private project", tags: map[string]string{policy.TagProject: privProject},
			person: cedarOwner, projects: []string{privProject}, lifetime: judgeLifetime, state: "granted"},
		{name: "a nonmember's request in a private project", tags: map[string]string{policy.TagProject: privProject},
			person: outsider, projects: []string{privProject}, lifetime: judgeLifetime, state: "denied"},
		{name: "the owner's own request that names no project", tags: map[string]string{policy.TagProject: privProject},
			person: cedarOwner, lifetime: judgeLifetime, state: "denied"},

		// A service's App at the human tier is refused where it is read, since nobody could approve it, so
		// neither broker serves it and no permit or floor of the conversion is asked.
		{name: "a service's human-tier App, asked for by that service", tags: serviceHuman, unserved: policy.ReasonServiceOwnerHumanTier,
			account: fixtureSubject, lifetime: judgeLifetime, state: servedToNobody},
		{name: "a service's human-tier App, asked for by a person", tags: serviceHuman, unserved: policy.ReasonServiceOwnerHumanTier,
			person: outsider, lifetime: judgeLifetime, state: servedToNobody},
		{name: "a service's human-tier App, asked for by another workload", tags: serviceHuman, unserved: policy.ReasonServiceOwnerHumanTier,
			account: otherAccount, lifetime: judgeLifetime, state: servedToNobody},
		// At the agent tier both brokers serve it: to that service at once, and to nobody else, whatever
		// its judge tag says.
		{name: "a service's App, asked for by that service", tags: serviceAgent, account: fixtureSubject, lifetime: judgeLifetime, state: "granted"},
		{name: "a service's App, asked for by a person", tags: serviceAgent, person: outsider, lifetime: judgeLifetime, state: "denied", denials: &serviceDenials},
		{name: "a service's App, asked for by another workload", tags: serviceAgent, account: otherAccount, lifetime: judgeLifetime, state: "denied", denials: &serviceDenials},
		{name: "a service's App withheld from that service", tags: serviceAgent, account: fixtureSubject, withheld: true, lifetime: judgeLifetime, state: "denied", denials: &serviceDenials},

		{name: "a judge tag of 0", tags: map[string]string{policy.TagJudge: "0"}, unserved: policy.ReasonJudgeOutOfRange,
			person: outsider, lifetime: judgeLifetime, state: servedToNobody},
		{name: "a lifetime of exactly the judge's bound", person: outsider, lifetime: judgeBound, state: "pending", granted: true},
		{name: "a lifetime one second over it", person: outsider, lifetime: judgeBound + 1, state: "error: " + ErrGrantRequiresLifetime.Error()},
		{name: "a session-long request", tags: map[string]string{policy.TagDefaultGrant: policy.DefaultGrantSession},
			person: outsider, judgeRuns: true, state: "pending", granted: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			raw := policytest.TypeSecret(judgeApp, cedarOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
			raw.Tags[policy.TagJudge] = judgeAppSecs
			maps.Copy(raw.Tags, c.tags)
			_, readsDispatch := c.tags[policy.TagProject]

			var answers []judgeAnswer
			var table strings.Builder
			fmt.Fprintf(&table, "%s asks for %s for %d seconds (0 names none), withheld: %t, naming the projects %v", cmp.Or(c.person, c.account), judgeApp, c.lifetime, c.withheld, c.projects)
			for _, arm := range judgeArms(t, raw, readsDispatch, c.unserved) {
				answer, policies := c.ask(t, arm.machine)
				answers = append(answers, answer)
				fmt.Fprintf(&table, "\n  %s\n    answer: %+v\n    policies that decided: %v\n    %s", arm.name, answer, policies, arm.facts)
			}
			want := answers[0]
			if c.refusals != nil {
				if got := [2]string{answers[0].Why, answers[1].Why}; got != *c.refusals || answers[0].HandedToJudge != 0 || answers[1].HandedToJudge != 0 {
					t.Errorf("the judge is refused for %q, was handed the request %d and %d times; want %q and a request it is never handed",
						got, answers[0].HandedToJudge, answers[1].HandedToJudge, *c.refusals)
				}
				want.Why = c.refusals[1]
			}
			if c.denials != nil {
				if got := [2]string{answers[0].Denied, answers[1].Denied}; got != *c.denials {
					t.Errorf("the request is denied as %q; want %q", got, *c.denials)
				}
				want.Denied = c.denials[1]
			}
			t.Logf("arm 2 answers as arm 1: %t\n%s", answers[1] == want, &table)

			if legacy := answers[0]; !strings.HasPrefix(legacy.State, c.state) || (legacy.Settled == "granted") != c.granted {
				t.Fatalf("the tags answer %+v; want the request %s, and granted by the judge: %t", legacy, c.state, c.granted)
			}
			if answers[1] != want {
				t.Errorf("the conversion changes who decides\n%s", &table)
			}
		})
	}
}
