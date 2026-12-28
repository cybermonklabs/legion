package policywrite

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	dave = "dave@example.com"
	erin = "erin@example.com"

	podAccount = "system:serviceaccount:agents:worker"

	// ledger and archive are private projects. Ada, Bob and Erin may see the first, and Ada alone
	// the second.
	ledger  = "LEDGER"
	archive = "ARCHIVE"

	useID = "team/use"

	forbidUse = `forbid (principal, action == Action::"use", resource == Profile::"` + profileName + `") when { `
)

// permitUseWhen lets every principal that condition holds for use the fixture's profile at once.
func permitUseWhen(condition string) policyrev.PolicyRow {
	return permitRow(useID, []string{app}, `permit (principal, action == Action::"use", resource == Profile::"`+profileName+
		`") when { context.decision == "automatic" && `+condition+` };`)
}

func withoutUse() policyfile.File {
	return policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Policies: []string{useID}}}
}

// caseRows is the fixture with one profile of Ada's credential.
func caseRows(limits policyrev.CredentialAttributes, policies ...policyrev.PolicyRow) policyrev.Rows {
	rows := appRows(policies...)
	rows.Credentials[0].Attributes.Project, rows.Credentials[0].Attributes.ProjectChannels = limits.Project, limits.ProjectChannels
	rows.Profiles = profileRows().Profiles
	return rows
}

// ask is one request a session made, and that session, as the broker records both.
type ask struct {
	id       string // the enrollment's id, made up where a test gives none
	person   string // whose session it is, and "" for a pod of podAccount
	projects []string
	withheld []string
	names    []string     // the fixture's profile where a test gives none
	token    policy.Token // how the grant's token goes out, all the profile gives where a test gives none
	// untilSessionEnds asks for a grant with no lifetime in place of one of an hour.
	untilSessionEnds bool
	ended            bool // the session has ended since
	daysAgo          int
	granted          bool // a grant of the request is still live
}

// asked records a and answers the enrollment's id. The owner is what an enrollment is stored under
// (enroll.Service): a person's session under a spelling of the person, and a pod under its launcher's
// service and its own uid, which no permit names.
func (r *rig) asked(a ask) string {
	r.t.Helper()
	exec := func(statement string, args ...any) {
		r.t.Helper()
		if _, err := r.st.Pool.Exec(r.t.Context(), statement, args...); err != nil {
			r.t.Fatalf("record what %+v asked: %v", a, err)
		}
	}
	id, launcher, request := a.id, uuid.NewString(), uuid.NewString()
	if id == "" {
		id = uuid.NewString()
	}
	kind, owner, service, subject := "session", "person:"+a.person, "", ""
	if a.person == "" {
		kind, owner, service, subject = "pod", "machine:"+daemon+"/"+id, daemon, podAccount
	}
	exec(`insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1, nullif($2,''), nullif($3,''), 'test-host', $4, '{}'::jsonb, now() + interval '1 day')`, launcher, a.person, service, launcher)
	exec(`insert into enrollments (id, kind, runtime_id, operator, subject, owner, thumbprint, launcher_credential_id, lease_expires_at, projects, revoked_at)
		values ($1, $2, $3, nullif($4,''), nullif($5,''), $6, $3, $7, now() + interval '1 hour', coalesce($8::text[], '{}'), case when $9::boolean then now() end)`,
		id, kind, id, a.person, subject, owner, launcher, a.projects, a.ended)
	for _, name := range a.withheld {
		exec(`insert into withheld_secrets (enrollment_id, name) values ($1, $2)`, id, name)
	}
	exec(`insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, created_at)
		values ($1, $2, 'a test request', 'granted', 'test', case when $3::boolean then null else 3600 end, now() - make_interval(days => $4))`,
		request, id, a.untilSessionEnds, a.daysAgo)
	names := a.names
	if names == nil {
		names = []string{profileName}
	}
	for _, name := range names {
		exec(`insert into request_secrets (request_id, name, decision, source, target_account, target_repositories, github_app_field)
			values ($1, $2, 'automatic', 'test', nullif($3,''), $4, $5)`, request, name, a.token.Narrowed.Account, a.token.Narrowed.Repositories, a.token.Handed)
	}
	if a.granted {
		exec(`insert into grants (id, request_id, enrollment_id, expires_at)
			values ($1, $2, $3, case when $4::boolean then null else now() + interval '1 hour' end)`, uuid.NewString(), request, id, a.untilSessionEnds)
	}
	return id
}

// asksDispatch gives the rig's machine a stand-in Dispatch that holds the two projects and calls Dave
// a restricted member, and the reader of a pod's account.
func (r *rig) asksDispatch() *projectaccesstest.Server {
	r.t.Helper()
	pods, err := kubernetes.New(kubernetes.Config{})
	if err != nil {
		r.t.Fatal(err)
	}
	subjects, err := identity.NewRegistry([]identity.Provider{pods}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	dispatch := projectaccesstest.NewServer(r.t, map[string]projectaccesstest.Row{
		ledger:  {Visibility: "private", Owner: ada, Listed: []string{bob, erin}},
		archive: {Visibility: "private", Owner: ada},
	}, map[string]string{dave: projectaccess.MemberRestricted})
	r.machine.Subjects, r.machine.Projects = subjects, projectaccess.New(dispatch.URL, dispatch.Account, nil)
	return dispatch
}

// lost is a person's case that the change turns from allowed to refused for reason.
func lost(principal, reason string) reportEntry {
	return reportEntry{Case: "grant", Principal: principal, Name: profileName, Before: "automatic: " + useID, After: "deny: " + reason}
}

// requireCases requires that the report of change lists exactly want and compared every case.
func (r *rig) requireCases(change policyfile.File, want ...reportEntry) {
	r.t.Helper()
	r.signIn(ada)
	report := r.reportOf(r.propose(ada, "api", change))
	if !slices.Equal(report.Entries, want) {
		r.t.Fatalf("the report lists %+v; want %+v", report.Entries, want)
	}
	if report.Counts.NotCompared.Count != 0 {
		r.t.Fatalf("the report did not compare %v", report.Counts.NotCompared.Cases)
	}
}

// TestTheDryRunAsksWhereEachTokenReaches: a grant is decided at the repositories its own token reaches,
// so the report must ask about it there. A grant narrowed to the one repository a permit names is lost
// with that permit. Asked about whole, it reads as refused before the change and after it. A grant made
// from the github_app field hands its token over though the profile is behind the proxy, so a forbid on
// one of its repositories ends it. The refusal names the repository where a policy the change leaves
// decides by one, and none where the change takes away the last that did.
//
// In each row Carol has the same profile in a form the change does not alter: the whole of it, which was
// refused already, and behind the proxy, where her requests are decided one by one. The first two
// changes do move the repository she is refused at, and she has lost nothing by that.
//
// Its controls are the source mutants policywrite-cases-forget-the-token and
// policywrite-moved-refusal-is-a-loss.
func TestTheDryRunAsksWhereEachTokenReaches(t *testing.T) {
	t.Parallel()
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	at := func(repository string) string {
		return `context.target has repository && context.target.repository == GitHubRepository::"` + repository + `"`
	}
	narrowed := ask{person: bob, granted: true, token: policy.Token{Narrowed: record.Target{Account: "acme", Repositories: []string{"widgets"}}}}
	for _, row := range []struct {
		name, kind string // kind is the proxy kind the profile is behind
		permit     policyrev.PolicyRow
		bob        ask
		change     policyfile.File
		after      string // why Bob's grant is lost
	}{
		{"a grant narrowed to the one repository permitted", "", permitUseWhen(at(widgets)), narrowed, withoutUse(), policy.ReasonNoPolicyPermits},
		{"the same, with the permit moved to the other repository", "", permitUseWhen(at(widgets)), narrowed,
			policyFile(policyfile.Policy{ID: useID, Text: permitUseWhen(at(gadgets)).Text}), policy.ReasonNoPolicyPermits + " at " + widgets},
		{"a grant from the github_app field", "github", permitUseWhen("true"),
			ask{person: bob, granted: true, token: policy.Token{Narrowed: record.Target{Account: "acme"}, Handed: true}},
			policyFile(policyfile.Policy{ID: "team/no-gadgets", Text: forbidUse + at(gadgets) + ` };`}), policy.ReasonNoPolicyPermits + " at " + gadgets},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rows := caseRows(policyrev.CredentialAttributes{}, row.permit)
			rows.Profiles[0].ProxyKind = row.kind
			rows.Profiles[0].GitHub = json.RawMessage(`{"accounts":["acme"],"repositories":["` + gadgets + `","` + widgets + `"],"permissions":{"metadata":"read"},"value":"installations"}`)
			r := rigWithKinds(t, rows)
			r.asked(row.bob)
			r.asked(ask{person: carol, granted: true})
			r.requireCases(row.change, lost("person:"+bob, row.after))
		})
	}
}

// TestTheDryRunAsksEachCaseAsItsRequester: a recorded request and a live grant are decided as whom
// the session asks as, with what was withheld from it and whether its person is restricted, over the
// lifetime it asked for. Each row holds a case the change alters. A row with a second session also
// holds one it does not, so a report that lists everything fails as one that lists nothing does.
//
// Its controls are the source mutants policywrite-cases-asked-by-holder,
// policywrite-cases-session-has-lifetime, policywrite-requester-unrestricted and
// policywrite-requester-live-only.
func TestTheDryRunAsksEachCaseAsItsRequester(t *testing.T) {
	t.Parallel()
	const podPrincipal = "account:" + podAccount
	everyone := permitUseWhen("true")
	for _, row := range []struct {
		name   string
		permit policyrev.PolicyRow
		asks   []ask
		change policyfile.File
		want   []reportEntry
	}{
		{"a person", permitUseWhen(`principal in Person::"` + bob + `"`), []ask{{person: bob}, {person: carol}},
			withoutUse(), []reportEntry{lost("person:"+bob, policy.ReasonNoPolicyPermits)}},
		{"a pod", permitUseWhen(`principal == Workload::"` + podPrincipal + `"`), []ask{{}, {person: carol}},
			withoutUse(), []reportEntry{lost(podPrincipal, policy.ReasonNoPolicyPermits)}},
		{"a session that has ended", everyone, []ask{{person: bob, ended: true}},
			withoutUse(), []reportEntry{lost("person:"+bob, policy.ReasonNoPolicyPermits)}},
		{"a session-long request in the window", everyone, []ask{{person: bob, untilSessionEnds: true}},
			withoutUse(), []reportEntry{lost("person:"+bob, policy.ReasonNoPolicyPermits)}},
		{"a live session-long grant from before the window", everyone,
			[]ask{{person: bob, untilSessionEnds: true, daysAgo: 60, granted: true}, {person: carol, daysAgo: 60, granted: true}},
			policyFile(policyfile.Policy{ID: "team/no-session-long", Text: forbidUse + `context.session };`}),
			[]reportEntry{lost("person:"+bob, policy.ReasonNoPolicyPermits)}},
		{"a withheld name", everyone, []ask{{person: bob, withheld: []string{profileName}}, {person: carol}},
			policyFile(policyfile.Policy{ID: "team/no-withheld", Text: forbidUse + `context.withheld };`}),
			[]reportEntry{lost("person:"+bob, policy.ReasonNoPolicyPermits)}},
		{"a restricted member, who is refused everything already", everyone, []ask{{person: bob}, {person: dave}},
			withoutUse(), []reportEntry{lost("person:"+bob, policy.ReasonNoPolicyPermits)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, caseRows(policyrev.CredentialAttributes{}, row.permit))
			r.asksDispatch()
			for _, a := range row.asks {
				r.asked(a)
			}
			r.requireCases(row.change, row.want...)
		})
	}
}

// TestTheDryRunReadsEachSessionsProjects: a case on a credential of a project is decided with the
// projects its session names and its person may see, and with the project the change moves the
// credential to. Carol names no project: her case is refused before a change that takes a permit or
// moves the credential, and allowed on both sides of a channel limit, so it is never listed. Bob and
// Erin each have a second session that names no project, one that sorts after the session that does
// and one before it, so a report that keeps one session of a person loses one of them.
//
// Its controls are the source mutants policywrite-cases-old-project-only and
// policywrite-cases-one-session-each.
func TestTheDryRunReadsEachSessionsProjects(t *testing.T) {
	t.Parallel()
	const (
		first = "00000000-0000-4000-8000-00000000000"
		last  = "ffffffff-ffff-4fff-bfff-fffffffffff"
	)
	asks := []ask{
		{person: bob, id: first + "1", projects: []string{ledger}}, {person: bob, id: last + "1"},
		{person: erin, id: last + "2", projects: []string{ledger}}, {person: erin, id: first + "2"},
		{person: carol},
	}
	member := permitUseWhen(`resource.projectState == "private" && principal.projects.contains(resource.project)`)
	// The conversion writes this rule on each permit of an App (cedarconvert's projectCondition). It
	// lets everybody use an App of no private project, so a refusal under it is the project's doing. A
	// permit for a private project's members alone says who may ask, and its refusal has two readings.
	converted := permitUseWhen(`(resource.projectState == "none" || resource.projectState == "public" || ` +
		`(resource.projectState == "private" && principal.projects.contains(resource.project)))`)
	moved := caseRows(policyrev.CredentialAttributes{Project: archive}).Credentials[0]
	limited := caseRows(policyrev.CredentialAttributes{ProjectChannels: policy.ProjectChannelsSlack}).Credentials[0]
	for _, row := range []struct {
		name   string
		before policyrev.CredentialAttributes
		permit policyrev.PolicyRow
		change policyfile.File
		reason string
	}{
		{"the permit goes", policyrev.CredentialAttributes{Project: ledger}, member, withoutUse(), policy.ReasonNoPolicyPermits},
		{"the credential moves to a project they cannot see", policyrev.CredentialAttributes{Project: ledger}, converted,
			policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{moved}}, policy.ReasonProjectNotNamed},
		{"the credential takes a channel limit, which a session that names a private project fails", policyrev.CredentialAttributes{},
			permitUseWhen(`!(resource.projectChannels != "" && principal.listsPrivate)`),
			policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{limited}}, policy.ReasonProjectChannelsNeedAirlock},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, caseRows(row.before, row.permit))
			r.asksDispatch()
			for _, a := range asks {
				r.asked(a)
			}
			r.requireCases(row.change, lost("person:"+bob, row.reason), lost("person:"+erin, row.reason))
		})
	}
}

// TestTheDryRunNamesWhatDispatchDidNotAnswer: while Dispatch cannot say who sees a project, the case on
// that project's credential is reported as not compared, with why. The same session's case on a
// credential of no project is still compared. While Dispatch cannot say who is restricted either,
// neither is, so a report that lists nothing does not read as clean. Dispatch answers first, which
// shows that the change alters both.
//
// Its control is the source mutant policywrite-cases-unread-dropped.
func TestTheDryRunNamesWhatDispatchDidNotAnswer(t *testing.T) {
	t.Parallel()
	const (
		plainApp     = "PLAIN_APP"
		plainProfile = plainApp + ".read"
		plainUse     = "team/plain-use"
	)
	rows := caseRows(policyrev.CredentialAttributes{Project: ledger},
		permitUseWhen(`principal.projects.contains(resource.project)`),
		permitRow(plainUse, []string{plainApp}, `permit (principal, action == Action::"use", resource == Profile::"`+plainProfile+`") when { context.decision == "automatic" };`),
		permitRow("converted/"+plainApp+"/administer", []string{plainApp},
			`permit (principal == Person::"`+ada+`", action == Action::"administer", resource in Credential::"`+plainApp+`");`))
	plain := newCredential(plainApp, ada).Credentials[0]
	profile := rows.Profiles[0]
	profile.Name, profile.Credential = plainProfile, plainApp
	rows.Credentials, rows.Profiles = append(rows.Credentials, plain), append(rows.Profiles, profile)

	r := newRig(t, rows)
	dispatch := r.asksDispatch()
	r.asked(ask{person: bob, projects: []string{ledger}, names: []string{profileName, plainProfile}})
	r.signIn(ada)
	change := policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Policies: []string{useID, plainUse}}}
	plainLost := reportEntry{Case: "grant", Principal: "person:" + bob, Name: plainProfile, Before: "automatic: " + plainUse, After: "deny: " + policy.ReasonNoPolicyPermits}

	for _, stage := range []struct {
		name       string
		down       func()
		want       []reportEntry
		unanswered []string
	}{
		{"Dispatch answers", func() {}, []reportEntry{lost("person:"+bob, policy.ReasonNoPolicyPermits), plainLost}, nil},
		{"Dispatch answers for no project", func() { dispatch.SetProjectsDown(true) }, []reportEntry{plainLost}, []string{profileName}},
		{"Dispatch answers nothing", func() { dispatch.SetDown(true) }, nil, []string{profileName, plainProfile}},
	} {
		stage.down()
		// A new client holds none of the answers the last one cached.
		r.machine.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
		report := r.reportOf(r.propose(ada, "api", change))
		if !slices.Equal(report.Entries, stage.want) || report.Counts.Changed != len(stage.want) {
			t.Fatalf("while %s, the report lists %+v; want %+v", stage.name, report.Entries, stage.want)
		}
		missing := report.Counts.NotCompared
		if missing.Count != len(stage.unanswered) || len(missing.Cases) != len(stage.unanswered) {
			t.Fatalf("while %s, the report did not compare %+v; want the cases of %v", stage.name, missing, stage.unanswered)
		}
		if missing.Names != len(stage.unanswered) {
			t.Errorf("while %s, the report counts %d names; want %d", stage.name, missing.Names, len(stage.unanswered))
		}
		for _, name := range stage.unanswered {
			if !slices.ContainsFunc(missing.Cases, func(why string) bool {
				return strings.HasPrefix(why, name+", 1 session: ") && strings.Contains(why, "Dispatch")
			}) {
				t.Errorf("while %s, the report says %v; want why %s was not compared", stage.name, missing.Cases, name)
			}
		}
	}
}

// recorded records one request of person under profile that the policy allowed at once, as the broker
// records one, on the rig's first revision.
func (r *rig) recorded(person, profile string) {
	r.t.Helper()
	r.recordedAs(person, profile, policy.Automatic)
}

func (r *rig) recordedAs(person, profile, kind string) {
	r.t.Helper()
	r.recordedDecision(store.RequestDecision{Principal: person, Profile: profile, Kind: kind, Allowed: true, Policies: []string{useID}})
}

// recordedDecision records one read, decided as decided says on the rig's first revision, of the
// repositories it names, and of one where it names none.
func (r *rig) recordedDecision(decided store.RequestDecision) {
	r.t.Helper()
	decided.Revision, decided.Route, decided.LifetimeSeconds = r.head.Revision, "proxy", 3600
	if decided.Repositories == nil {
		decided.Repositories = []string{"acme/widgets"}
	}
	decided.RequestType = []string{"metadata:read"}
	decided.Host, decided.APIHost, decided.Method, decided.Path = "api.github.com", true, "GET", "/repos/acme/widgets"
	if err := r.st.RecordRequestDecisions(r.t.Context(), []store.RequestDecision{decided}, nil); err != nil {
		r.t.Fatal(err)
	}
}

// TestTheDryRunNamesTheRequestsItCannotCompare: a recorded request that cannot be decided again is
// reported as not compared, and never read as unchanged because both sides fail alike. That is each
// request on a credential of a project, whose record says nothing of its session's projects, and each
// case that a policy fails to evaluate for on both sides, a grant's too. A request that can be decided
// is listed as ever, and one of a profile that neither side holds is no case of the change.
//
// Its controls are the source mutants policywrite-replay-guesses-projects and
// policywrite-replay-failure-is-unchanged.
func TestTheDryRunNamesTheRequestsItCannotCompare(t *testing.T) {
	t.Parallel()
	everyone := permitUseWhen("true")
	overflow := policyrev.PolicyRow{ID: "team/overflow", Effect: "forbid", Credentials: []string{app}, Text: forbidUse + `9223372036854775807 + 1 > 0 };`}
	limited := caseRows(policyrev.CredentialAttributes{ProjectChannels: policy.ProjectChannelsSlack}).Credentials[0]
	for _, row := range []struct {
		name     string
		before   policyrev.CredentialAttributes
		policies []policyrev.PolicyRow
		asks     []ask
		records  [][2]string // the person and the profile of each
		change   policyfile.File
		want     []reportEntry
		count    int
		missing  []string // how each line of what was not compared begins
	}{
		{"the credential has a project", policyrev.CredentialAttributes{Project: ledger},
			[]policyrev.PolicyRow{permitUseWhen(`principal.projects.contains(resource.project)`)}, nil,
			[][2]string{{bob, profileName}, {erin, profileName}}, withoutUse(),
			nil, 2, []string{profileName + ", 2 recorded requests: " + noProjectFacts}},
		{"the change gives the credential a channel limit", policyrev.CredentialAttributes{}, []policyrev.PolicyRow{everyone}, nil,
			[][2]string{{bob, profileName}}, policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{limited}},
			nil, 1, []string{profileName + ", 1 recorded request: " + noProjectFacts}},
		{"a policy fails to evaluate before the change and after it", policyrev.CredentialAttributes{}, []policyrev.PolicyRow{everyone, overflow},
			[]ask{{person: bob}}, [][2]string{{bob, profileName}}, withoutUse(),
			nil, 2, []string{profileName + ", 1 grant: ", profileName + ", 1 recorded request: these policies fail to evaluate: team/overflow"}},
		{"a request that can be decided, beside one of a profile that is gone", policyrev.CredentialAttributes{}, []policyrev.PolicyRow{everyone}, nil,
			[][2]string{{bob, profileName}, {bob, "GONE_APP.read"}}, withoutUse(),
			[]reportEntry{{Case: "proxy", Principal: bob, Name: profileName, Detail: "GET /repos/acme/widgets on acme/widgets",
				Before: "allowed: " + useID, After: "refused: none "}}, 0, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, caseRows(row.before, row.policies...))
			for _, a := range row.asks {
				r.asked(a)
			}
			for _, record := range row.records {
				r.recorded(record[0], record[1])
			}
			r.signIn(ada)
			report := r.reportOf(r.propose(ada, "api", row.change))
			if !slices.Equal(report.Entries, row.want) {
				t.Fatalf("the report lists %+v; want %+v", report.Entries, row.want)
			}
			missing := report.Counts.NotCompared
			if missing.Count != row.count || !slices.EqualFunc(missing.Cases, row.missing, strings.HasPrefix) {
				t.Fatalf("the report did not compare %d cases, %q; want %d, each line beginning as in %q", missing.Count, missing.Cases, row.count, row.missing)
			}
		})
	}
}

// TestTheDryRunDoubtsAReplayThatLacksAFact: where a recorded request decided again does not repeat its
// record, the record lacks something the decision read, and the request is reported as not compared.
// The first row is a request a person approved because its name was withheld, on the policy the change
// is made on: decided again without that fact it is refused, so its loss would read as no change. On
// an older policy the two answers may differ for the policy's sake, so there the withheld name is
// tried both ways, and only a change that treats the two differently is one the report cannot tell
// about. An automatic answer is never of a withheld name.
//
// Its controls are the source mutants policywrite-replay-trusts-itself and
// policywrite-replay-forgets-withheld.
func TestTheDryRunDoubtsAReplayThatLacksAFact(t *testing.T) {
	t.Parallel()
	approved := permitRow(useID, []string{app}, `permit (principal, action == Action::"use", resource == Profile::"`+profileName+
		`") when { context.decision == "person" && context.withheld };`)
	unmoved := policyFile(policyfile.Policy{ID: "team/no-session-long", Text: forbidUse + `context.session };`})
	for _, row := range []struct {
		name    string
		permit  policyrev.PolicyRow
		kind    string
		older   bool // the policy has changed since the request was decided
		change  policyfile.File
		missing string // how the one line of what was not compared begins, and "" for none
	}{
		{"decided on this policy", approved, "person", false, withoutUse(),
			"the record says allowed: " + useID + ", and decided again at the same revision it is refused: none"},
		{"decided on an older policy", approved, "person", true, withoutUse(), withheldUnknown},
		{"decided on an older policy, by a change that alters neither answer", approved, "person", true, unmoved, ""},
		{"decided at once, by a change that refuses a withheld name", permitUseWhen("true"), policy.Automatic, true,
			policyFile(policyfile.Policy{ID: "team/no-withheld", Text: forbidUse + `context.withheld };`}), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, caseRows(policyrev.CredentialAttributes{}, row.permit))
			r.recordedAs(bob, profileName, row.kind)
			r.signIn(ada)
			if row.older {
				r.confirm(r.propose(ada, "api", policyFile(policyfile.Policy{ID: "team/since",
					Text: forbidUse + `context.target has repository && context.target.repository == GitHubRepository::"acme/other" };`})))
			}
			report := r.reportOf(r.propose(ada, "api", row.change))
			if len(report.Entries) != 0 {
				t.Fatalf("the report lists %+v; want nothing it cannot be sure of", report.Entries)
			}
			got := report.Counts.NotCompared
			if row.missing == "" {
				if got.Count != 0 {
					t.Fatalf("the report did not compare %q; want the request compared", got.Cases)
				}
				return
			}
			if got.Count != 1 || got.Names != 1 || len(got.Cases) != 1 || !strings.HasPrefix(got.Cases[0], profileName+", 1 recorded request: "+row.missing) {
				t.Fatalf("the report did not compare %+v; want one recorded request of %s, since %s", got, profileName, row.missing)
			}
		})
	}
}

// TestTheDryRunDoubtsARecordOfAnUnknownSession: a recorded request names who asked and leaves out the
// person a pod acts for, its service, and the projects of the session. A change that gives or takes
// access by one of those is refused on both sides when the request is decided again without it. The
// report must say that it did not compare that request, or the approver reads that the change alters
// nothing about the very access it hands out.
//
// The policies the change leaves alone matter as much as those it writes, edits or removes. A forbid
// that it lifts can uncover a permit that stood behind it, and a permit that stays can keep what the end
// of another seems to take. The first rows are those the record cannot tell.
//
// The other rows hold the report to what it can tell, or it would name every request of a pod. There the
// change decides the same whatever the session is: a policy that no such session can meet, a forbid that
// stands on both sides, a permit that lets everyone in already, a new attribute of the credential that no
// such policy reads, a person's own request, and a permit the conversion wrote, which reads the projects
// only for a credential of one. Or the record tells: decided on the policy before the change, it names
// each policy that let it in.
//
// Its controls are the source mutants policywrite-replay-ignores-the-session,
// policywrite-doubt-reads-the-change-alone, policywrite-doubt-reads-the-rest-alone and
// policywrite-doubt-reads-repositories-as-one.
func TestTheDryRunDoubtsARecordOfAnUnknownSession(t *testing.T) {
	t.Parallel()
	const worker, everyoneID, serviceID = "account:" + podAccount, "team/everyone", "team/service"
	permitTo := func(principal, condition string) string {
		return `permit (` + principal + `, action == Action::"use", resource == Profile::"` + profileName + `") when { context.decision == "automatic" && ` + condition + ` };`
	}
	adds := func(principal, condition string) policyfile.File {
		return policyFile(policyfile.Policy{ID: "team/new", Text: permitTo(principal, condition)})
	}
	ofService := `principal in Service::"` + daemon + `"`
	service := permitRow(useID, []string{app}, permitTo(ofService, "true"))
	converted := permitUseWhen(`(resource.projectState == "none" || resource.projectState == "public" || (resource.projectState == "private" && principal.projects.contains(resource.project)))` +
		` && !(resource.projectChannels != "" && !resource.proxied && principal.listsPrivate)`)
	forbidEveryone := policyrev.PolicyRow{ID: everyoneID, Effect: "forbid", Credentials: []string{app}, Text: forbidUse + `true };`}
	forbidOther := forbidUse + `context.target has repository && context.target.repository == GitHubRepository::"acme/unrelated" };`
	unrelated := policyrev.PolicyRow{ID: "team/unrelated", Effect: "forbid", Credentials: []string{app}, Text: forbidOther}
	forbidService := policyrev.PolicyRow{ID: serviceID, Effect: "forbid", Credentials: []string{app},
		Text: `forbid (` + ofService + `, action == Action::"use", resource == Profile::"` + profileName + `");`}
	besideService := permitRow(serviceID, []string{app}, service.Text)
	everyone := permitUseWhen("true")
	ends := func(id string) policyfile.File {
		return policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Policies: []string{id}}}
	}
	lostUse := func(principal string) []reportEntry {
		return []reportEntry{{Case: "proxy", Principal: principal, Name: profileName, Detail: "GET /repos/acme/widgets on acme/widgets",
			Before: "allowed: " + useID, After: "refused: none "}}
	}
	refused := store.RequestDecision{Reason: "none"}
	forbidden := store.RequestDecision{Reason: "forbid", Policies: []string{everyoneID}}
	allowed := store.RequestDecision{Allowed: true, Policies: []string{useID}}
	overOne := permitUseWhen(`context.target has repository && context.target.repository == GitHubRepository::"acme/widgets"`)
	overOther := permitRow(serviceID, []string{app},
		permitTo(ofService, `context.target has repository && context.target.repository == GitHubRepository::"acme/gadgets"`))
	ofBoth := allowed
	ofBoth.Repositories = []string{"acme/gadgets", "acme/widgets"}
	retiered := caseRows(policyrev.CredentialAttributes{}).Credentials[0]
	retiered.Attributes.Tier = policy.TierHuman
	toHuman := policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{retiered}}
	narrower := caseRows(policyrev.CredentialAttributes{}).Profiles[0]
	narrower.Tier = policy.TierHuman
	ofAgentTier := permitRow(useID, []string{app}, permitTo("principal", `resource.tier == "agent" && `+ofService))
	const compared = ""
	for _, row := range []struct {
		name     string
		policies []policyrev.PolicyRow
		who      string
		decided  store.RequestDecision
		older    bool // the policy has changed since the request was decided
		change   policyfile.File
		want     []reportEntry
		why      string // why the request was not compared
	}{
		{"a permit for its service", nil, worker, refused, false, adds(ofService, "true"), nil, sessionUnknown},
		{"a permit for its service, on an older policy", nil, worker, refused, true, adds(ofService, "true"), nil, sessionUnknown},
		{"a permit that names its service in a condition", nil, worker, refused, false, adds("principal", ofService), nil, sessionUnknown},
		{"a permit for the person its pod acts for", nil, worker, refused, false, adds(`principal in Person::"`+carol+`"`, "true"), nil, sessionUnknown},
		{"a permit for a group of that person", nil, worker, refused, false, adds(`principal in Group::"`+engAddr+`"`, "true"), nil, sessionUnknown},
		{"a permit for the sessions of a project", nil, bob, refused, false, adds("principal", `principal.projects.contains("`+ledger+`")`), nil, sessionUnknown},
		{"a forbid on everyone, over a permit for its service", []policyrev.PolicyRow{service}, worker, allowed, true,
			policyFile(policyfile.Policy{ID: everyoneID, Text: forbidEveryone.Text}), nil, sessionUnknown},
		{"the end of a forbid on everyone, over a permit for its service", []policyrev.PolicyRow{service, forbidEveryone}, worker, forbidden, false,
			ends(everyoneID), nil, sessionUnknown},
		{"the same, on an older policy", []policyrev.PolicyRow{service, forbidEveryone}, worker, forbidden, true, ends(everyoneID), nil, sessionUnknown},
		{"an edit of that forbid so that it no longer matches", []policyrev.PolicyRow{service, forbidEveryone}, worker, forbidden, false,
			policyFile(policyfile.Policy{ID: everyoneID, Text: forbidOther}), nil, sessionUnknown},
		{"the end of a forbid on its service, over a permit for everyone, on an older policy", []policyrev.PolicyRow{everyone, forbidService}, worker, allowed, true,
			ends(serviceID), nil, sessionUnknown},
		{"the end of a forbid on its service, for a request it refused", []policyrev.PolicyRow{everyone, forbidService}, worker,
			store.RequestDecision{Reason: "forbid", Policies: []string{serviceID}}, false, ends(serviceID), nil,
			"the record says refused: forbid " + serviceID + ", and decided again at the same revision it is allowed: " + useID},
		{"the end of a permit for everyone, beside a permit for its service, on an older policy", []policyrev.PolicyRow{everyone, besideService}, worker, allowed, true,
			withoutUse(), nil, sessionUnknown},
		{"the end of a permit for one of two repositories, beside one for its service on the other", []policyrev.PolicyRow{overOne, overOther}, worker, ofBoth, true,
			withoutUse(), nil, sessionUnknown},
		{"a new tier for the credential, beside a permit for its service that reads the tier", []policyrev.PolicyRow{ofAgentTier}, worker, allowed, true,
			toHuman, nil, sessionUnknown},
		// This is a loss only where the Profile entity has the tier of its own row (cedarpolicy's
		// entities). Where it has its credential's, no session's answer moves and the doubt is merely
		// cautious.
		{"a new tier for the profile alone, beside the same permit", []policyrev.PolicyRow{ofAgentTier}, worker, allowed, true,
			profilePut(narrower), nil, sessionUnknown},

		{"a new tier for the credential, beside a permit for its service", []policyrev.PolicyRow{service}, worker, allowed, true, toHuman, nil, compared},
		{"the end of an unrelated forbid, under a forbid on everyone", []policyrev.PolicyRow{service, forbidEveryone, unrelated}, worker, forbidden, false,
			ends(unrelated.ID), nil, compared},
		{"the same, on an older policy", []policyrev.PolicyRow{service, forbidEveryone, unrelated}, worker, forbidden, true, ends(unrelated.ID), nil, compared},
		{"a permit for its service, under a forbid on everyone that stays", []policyrev.PolicyRow{forbidEveryone}, worker, forbidden, false,
			adds(ofService, "true"), nil, compared},
		{"a permit for its service, beside a permit for everyone", []policyrev.PolicyRow{everyone}, worker, allowed, false, adds(ofService, "true"), nil, compared},
		{"the end of a forbid on its service, for a request this policy allowed", []policyrev.PolicyRow{everyone, forbidService}, worker, allowed, false,
			ends(serviceID), nil, compared},
		{"the end of a permit for everyone, for a request this policy allowed by it alone", []policyrev.PolicyRow{everyone, besideService}, worker, allowed, false,
			withoutUse(), lostUse(worker), compared},
		{"a permit for a person's own sessions", nil, worker, refused, false, adds(`principal == Person::"`+carol+`"`, "true"), nil, compared},
		{"the same, beside a permit for its service", []policyrev.PolicyRow{service}, worker, allowed, true, adds(`principal == Person::"`+carol+`"`, "true"), nil, compared},
		{"a permit for a service, and a person's own request", nil, bob, refused, false, adds(ofService, "true"), nil, compared},
		{"the end of a converted permit", []policyrev.PolicyRow{converted}, bob, allowed, false, withoutUse(), lostUse(bob), compared},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, caseRows(policyrev.CredentialAttributes{}, row.policies...))
			decided := row.decided
			decided.Principal, decided.Profile, decided.Kind = row.who, profileName, policy.Automatic
			r.recordedDecision(decided)
			r.signIn(ada)
			if row.older {
				r.confirm(r.propose(ada, "api", policyFile(policyfile.Policy{ID: "team/since",
					Text: forbidUse + `context.target has repository && context.target.repository == GitHubRepository::"acme/other" };`})))
			}
			report := r.reportOf(r.propose(ada, "api", row.change))
			if !slices.Equal(report.Entries, row.want) {
				t.Errorf("the report lists %+v; want %+v", report.Entries, row.want)
			}
			var missing []string
			if row.why != compared {
				missing = []string{profileName + ", 1 recorded request: " + row.why}
			}
			if got := report.Counts.NotCompared; !slices.Equal(got.Cases, missing) || got.Count != len(missing) {
				t.Errorf("the report did not compare %d requests, %q; want %q", got.Count, got.Cases, missing)
			}
		})
	}
}

// sessionReads counts the statements a store sends about a session or the names withheld from it.
type sessionReads struct{ sent atomic.Int64 }

func (s *sessionReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from enrollments") || strings.Contains(data.SQL, "from withheld_secrets") {
		s.sent.Add(1)
	}
	return ctx
}

func (*sessionReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestTheDryRunReadsOnlyWhatItsChangeCanTouch: three sessions asked for a name of one credential and
// forty for a name of another. The dry run reads the enrollments of the credential its change touches
// and none of the others: one statement for them all, and one for the names withheld from each. A
// change of the other credential reads the forty, and one of a policy that names no resource reads
// everybody, so the counts are of what each change touches.
//
// What it could not compare follows the same rule. The first credential has a project and no Dispatch
// says who sees it, so its three sessions and its one recorded request are named for a change that
// touches it, and a change that does not says nothing of them.
//
// Its control is the source mutant policywrite-cases-everything-affected.
func TestTheDryRunReadsOnlyWhatItsChangeCanTouch(t *testing.T) {
	t.Parallel()
	const otherProfile = team + ".read"
	rows := caseRows(policyrev.CredentialAttributes{Project: ledger}, permitUseWhen(`principal.projects.contains(resource.project)`))
	rows.Credentials[1].Attributes.Owner = ada
	other := rows.Profiles[0]
	other.Name, other.Credential = otherProfile, team
	rows.Profiles = append(rows.Profiles, other)
	r := newRig(t, rows)

	counted := &sessionReads{}
	traced, err := store.Open(testwait.Context(t), r.st.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = counted })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	r.machine.Store = traced

	for range 3 {
		r.asked(ask{person: bob, projects: []string{ledger}})
	}
	for range 40 {
		r.asked(ask{person: carol, names: []string{otherProfile}})
	}
	r.recorded(bob, profileName)
	r.signIn(ada)
	noSessionLong := func(id, resource string) policyfile.File {
		return policyFile(policyfile.Policy{ID: id, Text: `forbid (principal, action == Action::"use", ` + resource + `) when { context.session };`})
	}
	for _, row := range []struct {
		name                    string
		change                  policyfile.File
		sessions, missing, kept int64
	}{
		{"the first credential", withoutUse(), 3, 4, 1},
		{"the other credential", noSessionLong("team/other", `resource in Credential::"`+team+`"`), 40, 0, 0},
		{"a policy that names no resource", noSessionLong("team/every", "resource"), 43, 4, 1},
	} {
		counted.sent.Store(0)
		report := r.reportOf(r.propose(ada, "api", row.change))
		if sent := counted.sent.Load(); sent != 1+row.sessions {
			t.Errorf("a change of %s sent %d statements to read its sessions; want one, and one for each of the %d it touches", row.name, sent, row.sessions)
		}
		if got := report.Counts.NotCompared; int64(got.Count) != row.missing || int64(got.Names) != row.kept {
			t.Errorf("a change of %s did not compare %+v; want %d cases of %d names", row.name, got, row.missing, row.kept)
		}
	}
}
