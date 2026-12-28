package requests

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const (
	cedarApp      = "APP"
	cedarOwner    = "ada@example.com"
	cedarOverride = "APP_HUMAN"
	cedarInherit  = "APP_INHERIT"
	cedarBinding  = "APP.app-operations.dispatch"
)

// rowSource is the policy source a test gives the loader: the rows it holds, already converted, so
// every load reads them and converts nothing.
type rowSource struct{ rows policyrev.Rows }

func (s rowSource) At(context.Context, int64) (policy.CredentialPolicies, error) {
	return s.Of(1, s.rows)
}

func (s rowSource) Of(revision int64, rows policyrev.Rows) (policy.CredentialPolicies, error) {
	snapshot, err := cedarpolicy.NewSnapshot(revision, rows)
	if err != nil {
		return nil, err
	}
	return snapshot, nil
}

func (s rowSource) Convert(context.Context, *policy.Set) (*policyrev.PolicyChange, error) {
	return nil, nil
}

// cedarAppRows is the policy store's rows of one agent-tier GitHub App credential: a profile with
// an explicit human-tier override, a profile that inherits the credential's tier, and the binding
// profile of an App-operations caller. Each served profile has a permit, so the set decides them.
func cedarAppRows(t testing.TB, override string, bindingAppID string) policyrev.Rows {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read"}, Value: "token"})
	if err != nil {
		t.Fatal(err)
	}
	permit := func(name string) policyrev.PolicyRow {
		return policyrev.PolicyRow{
			ID: "converted/" + cedarApp + "/use/" + name, Effect: "permit", Credentials: []string{cedarApp},
			Text: `permit (principal, action == Action::"use", resource == Profile::"` + name + `") when { context.decision == "automatic" };`,
		}
	}
	return policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{
			Name: cedarApp, StoreID: policytest.Source(cedarApp),
			Attributes: policyrev.CredentialAttributes{
				Kind: policy.TypeGitHubApp, Owner: cedarOwner, Tier: policy.TierAgent, Accounts: []string{"acme"},
				AppID: "123", Legacy: map[string]string{policy.TagType: policy.TypeGitHubApp},
			},
		}},
		Profiles: []policyrev.ProfileRow{
			{Name: cedarBinding, Credential: cedarApp, GitHub: github, BindingAppID: bindingAppID},
			{Name: cedarInherit, Credential: cedarApp, GitHub: github},
			{Name: cedarOverride, Credential: cedarApp, GitHub: github, Tier: override},
		},
		Policies: []policyrev.PolicyRow{permit(cedarBinding), permit(cedarInherit), permit(cedarOverride)},
	}
}

// cedarServed is the live policy of a broker that restarted with no profiles file and reads these
// rows, across which it must recover each profile's effective tier.
func cedarServed(t *testing.T, rows policyrev.Rows) *policy.Set {
	t.Helper()
	return cedarServedWith(t, "", rows)
}

// cedarServedWith is the live policy of a broker deploying file that reads these rows: with no
// rows it is the build before the conversion, and with them the build after it.
func cedarServedWith(t *testing.T, file string, rows policyrev.Rows) *policy.Set {
	t.Helper()
	secrets := memory.New(policytest.TypeSecret(cedarApp, cedarOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	loader := policytest.Loader(secrets)
	if file != "" {
		loader.Profiles = policytest.Profiles(t, file)
	}
	if len(rows.Credentials) != 0 {
		loader.Policies = rowSource{rows: rows}
	}
	return policytest.Bound(t, loader, storetest.Open(t), nil).Get()
}

// cedarFileProfile is the one profiles-file entry the conversion moves in the fingerprint test:
// a GitHub profile of the App behind the github kind, with a grant cap of its own, which is a
// field no ProfileRow carries.
const cedarFileProfile = "APP_READ"

const cedarFileEntry = `{"name": "` + cedarFileProfile + `", "source": "` + cedarApp + `", "proxy": "github", "maxGrant": "30m", ` +
	`"github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "token"}}`

func cedarFile(t testing.TB) string {
	t.Helper()
	return `{"generation": 1, "profiles": [` + cedarFileEntry + `], "kinds": ` + policytest.Kinds + `}`
}

// cedarKindsOnly is the profiles file of a broker that restarted after the conversion dropped the
// converted entries: the deployment's kinds and no profile. The conversion moves no kind, so a
// profile row's own kind, and the fingerprint that reads it, still resolve.
func cedarKindsOnly() string {
	return `{"generation": 1, "profiles": [], "kinds": ` + policytest.Kinds + `}`
}

// cedarFileRows is what the conversion writes for that entry: the credential row and the profile
// row, with a permit so the set decides it. converted is the fingerprint the profiles file served
// the profile with, which the conversion records beside the hash of the inputs it wrote the row
// from, always the inputs of the entry as the file held it; a row whose own inputs no longer hash
// to that content — which accounts narrows it to — is fingerprinted from its own.
func cedarFileRows(t testing.TB, accounts []string, converted string) policyrev.Rows {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{Accounts: accounts, Permissions: map[string]string{"metadata": "read"}, Value: "token"})
	if err != nil {
		t.Fatal(err)
	}
	credential := policyrev.CredentialRow{
		Name: cedarApp, StoreID: policytest.Source(cedarApp),
		Attributes: policyrev.CredentialAttributes{
			Kind: policy.TypeGitHubApp, Owner: cedarOwner, Tier: policy.TierAgent, Accounts: []string{"acme"},
			AppID: "123", Legacy: map[string]string{policy.TagType: policy.TypeGitHubApp, policy.TagProxy: "github"},
		},
	}
	row := policyrev.ProfileRow{Name: cedarFileProfile, Credential: cedarApp, GitHub: github, ProxyKind: "github"}
	if converted != "" {
		// The pair the conversion recorded is of the entry the file held, never of a later
		// narrowing: recomputing it for the narrowed row would record a match that the load then
		// honours, and the narrowing would keep the old fingerprint.
		asConverted := cedarConvertedRow(t)
		content, err := policy.ProfileContent(asConverted, credential.Attributes, policytest.Profiles(t, cedarFile(t)), 0)
		if err != nil {
			t.Fatal(err)
		}
		row.ConvertedDigest, row.ConvertedContent = converted, content
	}
	return policyrev.Rows{
		Credentials: []policyrev.CredentialRow{credential},
		Profiles:    []policyrev.ProfileRow{row},
		Policies: []policyrev.PolicyRow{{
			ID: "converted/" + cedarApp + "/use/" + cedarFileProfile, Effect: "permit", Credentials: []string{cedarApp},
			Text: `permit (principal, action == Action::"use", resource == Profile::"` + cedarFileProfile + `") when { context.decision == "automatic" };`,
		}},
	}
}

// cedarConvertedRow is the profile row the conversion writes for the file's entry as the file
// holds it, which is what its recorded content hashes.
func cedarConvertedRow(t testing.TB) policyrev.ProfileRow {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read"}, Value: "token"})
	if err != nil {
		t.Fatal(err)
	}
	return policyrev.ProfileRow{Name: cedarFileProfile, Credential: cedarApp, GitHub: github, ProxyKind: "github"}
}

// TestConversionKeepsEveryLiveGrantsFingerprint: a profile the profiles file served and the policy
// store now serves keeps the fingerprint its grants recorded, so an equivalent conversion ends
// none of them — a release and a reuse both end a grant whose name's fingerprint moved
// (machine_read.go:328 and :2306). It keeps it with the profiles file gone, which is what the
// conversion's recorded provenance is for and what fails without it. A real narrowing of the row
// moves the fingerprint again, so nothing is frozen.
//
// Its control is the mutant policy/testdata/mutants/policy-row-fingerprint-not-carried.patch,
// which drops the recorded fingerprint and serves the row's own: under it the two digests differ
// and every live grant of the profile ends at its next release. The runner applies a policy-*
// mutant against the policy package alone, so the test it names is that package's
// TestConvertedProfileKeepsItsRecordedFingerprint; this test is the same rule end to end.
func TestConversionKeepsEveryLiveGrantsFingerprint(t *testing.T) {
	t.Parallel()
	file := cedarFile(t)
	before, served := cedarServedWith(t, file, policyrev.Rows{}).Secrets[cedarFileProfile]
	if !served || before.ProfileDigest == "" {
		t.Fatalf("the profiles file serves %s as %+v; the test rests on it being served with a fingerprint", cedarFileProfile, before)
	}
	converted := cedarFileRows(t, []string{"acme"}, before.ProfileDigest)
	after, served := cedarServedWith(t, file, converted).Secrets[cedarFileProfile]
	if !served {
		t.Fatalf("the policy store serves %s to nobody after the conversion", cedarFileProfile)
	}
	if after.ProfileDigest != before.ProfileDigest {
		t.Fatalf("%s is fingerprinted %s after the conversion and was %s before it; every live grant of it would end at its next release", cedarFileProfile, after.ProfileDigest, before.ProfileDigest)
	}
	withoutFile, served := cedarServedWith(t, cedarKindsOnly(), converted).Secrets[cedarFileProfile]
	if !served || withoutFile.ProfileDigest != before.ProfileDigest {
		t.Fatalf("with the profiles file's entries removed %s is fingerprinted %s, served %t; want the %s its grants recorded, from the store alone", cedarFileProfile, withoutFile.ProfileDigest, served, before.ProfileDigest)
	}
	narrowed := cedarFileRows(t, []string{"other"}, before.ProfileDigest)
	changed := cedarServedWith(t, cedarKindsOnly(), narrowed).Secrets[cedarFileProfile]
	if changed.ProfileDigest == before.ProfileDigest {
		t.Fatalf("%s kept its fingerprint %s when its row's accounts narrowed; a real change must end the grants decided under what it replaced", cedarFileProfile, before.ProfileDigest)
	}
}

// TestBindingProfileHoldsNoGrant: a profile row that carries a BindingAppID binds a GitHub App for
// the App-operations route and is served to no grant, so a request for it by name is refused
// binding-profile and the release path has no secret to mint an App JSON Web Token from. The
// control clears the binding App id on the same row, which serves it and grants it, so a set that
// served every profile row would fail this test.
func TestBindingProfileHoldsNoGrant(t *testing.T) {
	t.Parallel()
	set := cedarServed(t, cedarAppRows(t, policy.TierHuman, "7"))
	if secret, served := set.Secrets[cedarBinding]; served {
		t.Fatalf("%s is served as %+v; a binding profile holds no grant and mints no App token", cedarBinding, secret)
	}
	_, err := set.Evaluate(cedarBinding, policy.Requester{Person: true, Operator: cedarOwner}, policy.Lifetime{Seconds: 60})
	if !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), policy.ReasonBindingProfile) {
		t.Fatalf("Evaluate(%s) = %v; want ErrProfileRefused naming %s", cedarBinding, err, policy.ReasonBindingProfile)
	}
	control := cedarServed(t, cedarAppRows(t, policy.TierHuman, ""))
	if _, served := control.Secrets[cedarBinding]; !served {
		t.Fatalf("the control, the same row with no binding App id, serves %s to nobody; the test rests on that row being servable", cedarBinding)
	}
	if d, err := control.Evaluate(cedarBinding, policy.Requester{Person: true, Operator: cedarOwner}, policy.Lifetime{Seconds: 60}); err != nil || d.Outcome != policy.Automatic {
		t.Fatalf("the control grants %s = %+v, %v; want an automatic grant, which the binding App id is what withholds", cedarBinding, d, err)
	}
}

// TestEvaluateTakesLifetime: Set.Evaluate decides a name the policy store serves at the grant
// lifetime its caller passes, which Cedar reads as context.lifetime. The permit here allows at
// most 600 seconds, so a grant of 600 is allowed and one of 601 is not; before the lifetime
// reached Cedar both answered alike, which is the difference this test rests on.
func TestEvaluateTakesLifetime(t *testing.T) {
	t.Parallel()
	rows := cedarAppRows(t, policy.TierHuman, "7")
	rows.Policies[2].Text = `permit (principal, action == Action::"use", resource == Profile::"` + cedarOverride +
		`") when { context.decision == "automatic" && (!context.session && context.lifetime <= duration("600s")) };`
	rows.Policies[2].Text = strings.Replace(rows.Policies[2].Text, "permit (", `@maxGrant("600s")
permit (`, 1)
	set := cedarServed(t, rows)
	r := policy.Requester{Person: true, Operator: cedarOwner}
	if d, err := set.Evaluate(cedarOverride, r, policy.Lifetime{Seconds: 600}); err != nil || d.Outcome != policy.Automatic {
		t.Fatalf("Evaluate(%s) for a 600-second grant = %+v, %v; want an automatic grant", cedarOverride, d, err)
	}
	if d, err := set.Evaluate(cedarOverride, r, policy.Lifetime{Seconds: 601}); err != nil || d.Outcome != policy.Deny {
		t.Fatalf("Evaluate(%s) for a 601-second grant = %+v, %v; want a denial: the permit allows at most 600 seconds", cedarOverride, d, err)
	}
	if d, err := set.Evaluate(cedarOverride, r, policy.Lifetime{Session: true}); err != nil || d.Outcome != policy.Deny {
		t.Fatalf("Evaluate(%s) for a session-long grant = %+v, %v; want a denial", cedarOverride, d, err)
	}
}

// cedarAuto and cedarJudge are two profiles of one converted App: the first every requester gets
// at once, the second only as its own permits allow.
const (
	cedarAuto      = "APP_AUTO"
	cedarJudge     = "APP_JUDGE"
	cedarJudgeSecs = "900"
)

// usePermit is a converted permit of profile at decision, as the converter writes one.
func usePermit(profile, decision string) policyrev.PolicyRow {
	return policyrev.PolicyRow{
		ID: "converted/" + cedarApp + "/use/" + profile + "/" + decision, Effect: "permit", Credentials: []string{cedarApp},
		Text: `permit (principal, action == Action::"use", resource == Profile::"` + profile + `") when { context.decision == "` + decision + `" };`,
	}
}

// judgePermit is the converted permit that makes cedarJudge the model judge's to decide: the
// @judgeSeconds annotation the snapshot reads its bound from (policy.Set.JudgeSeconds), and the
// bare lifetime cap the annotation requires (cedarpolicy's annotation rules).
func judgePermit() policyrev.PolicyRow {
	return policyrev.PolicyRow{
		ID: "converted/" + cedarApp + "/use/" + cedarJudge + "/judge", Effect: "permit", Credentials: []string{cedarApp},
		Text: `@judgeSeconds("` + cedarJudgeSecs + `")
permit (principal, action == Action::"use", resource == Profile::"` + cedarJudge + `") when { context.decision == "judge" && context.lifetime <= duration("` + cedarJudgeSecs + `s") };`,
	}
}

// withheldFloor is the forbid row every conversion writes: a name withheld from a session is
// released to nobody without a decision, which the judge's kind and a person's each pass.
func withheldFloor() policyrev.PolicyRow {
	return policyrev.PolicyRow{
		ID: "converted/withheld-floor", Effect: "forbid", Credentials: []string{},
		Text: `forbid (principal, action == Action::"use", resource) when { context.withheld } unless { context.decision == "judge" || context.decision == "person" };`,
	}
}

// cedarJudgeRows is the policy store's rows of one agent-tier App serving cedarAuto, granted at
// once, and cedarJudge, decided by the permits given. A credential tagged default-grant=session
// gives a request that signs no lifetime a session-long one, which no judge permit's cap admits.
func cedarJudgeRows(t testing.TB, sessionDefault bool, judged ...policyrev.PolicyRow) policyrev.Rows {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read"}, Value: "token"})
	if err != nil {
		t.Fatal(err)
	}
	legacy := map[string]string{policy.TagType: policy.TypeGitHubApp}
	if sessionDefault {
		legacy[policy.TagDefaultGrant] = policy.DefaultGrantSession
	}
	return policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{
			Name: cedarApp, StoreID: policytest.Source(cedarApp),
			Attributes: policyrev.CredentialAttributes{
				Kind: policy.TypeGitHubApp, Owner: cedarOwner, Tier: policy.TierAgent, Accounts: []string{"acme"},
				AppID: "123", Legacy: legacy,
			},
		}},
		Profiles: []policyrev.ProfileRow{
			{Name: cedarAuto, Credential: cedarApp, GitHub: github},
			{Name: cedarJudge, Credential: cedarApp, GitHub: github},
		},
		Policies: append([]policyrev.PolicyRow{usePermit(cedarAuto, "automatic")}, judged...),
	}
}

// cedarMachine is a broker whose live policy is rows, with a model judge wired and one session
// the App's owner runs. The rows are the fake source's: this file is package requests, and
// cedarsource imports policygate, which imports requests, so no test of this package can build
// the real Source without an import cycle.
func cedarMachine(t *testing.T, rows policyrev.Rows) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	st := storetest.Open(t)
	local := memory.New(policytest.TypeSecret(cedarApp, cedarOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	operator := cedarOwner
	enrollmentID, key := newEnrollment(t, st, "session", "box-"+t.Name(), &operator, nil)
	loader := policytest.Loader(local)
	// Cedar is asked for the judge kind only on a deployment that runs one (Set.JudgeDecides).
	loader.Policies, loader.JudgeEnabled = rowSource{rows: rows}, true
	current := policytest.Bound(t, loader, st, nil)
	m := &Machine{
		Store: st, Persons: &enroll.Service{}, Policy: current, Secrets: local,
		PendingTTL: 12 * time.Hour, Audience: testAudience, Skew: time.Minute,
		Replay: replayer(st), Subjects: identities(t), Judge: func(PendingRequest) {},
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, current)
	return m, enrollmentID, key
}

// TestMixedRequestGoesToJudge: a request for one credential granted at once and one the converted
// policy admits only at the judge's kind is held for the model judge, not for a person. Machine
// reads the kind Cedar allowed this principal (SecretDecision.DecisionKind), not the judge
// seconds alone, so a judge permit the principal can reach is what makes the request the judge's.
//
// The control is the same request where cedarJudge's only permit is a person's: the name still
// needs a decision and the request is still pending, but the judge is handed nothing, so a
// machine that read the judge seconds without the kind would fail it.
func TestMixedRequestGoesToJudge(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := cedarMachine(t, cedarJudgeRows(t, false, judgePermit()))
	handed := watchJudge(m)
	req, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID),
		signJudgeable(t, m, key, "ACME-12 needs both keys", 600, cedarAuto, cedarJudge), "")
	if err != nil || req.State != "pending" {
		t.Fatalf("Create(%s, %s) = %+v, %v; want a pending request", cedarAuto, cedarJudge, req, err)
	}
	if !req.JudgeDeciding {
		t.Errorf("the request waits on %v rather than the judge; a judge permit of %s is what decides it", req.Approver, cedarJudge)
	}
	if len(handed.handed) != 1 {
		t.Errorf("the judge was handed %d requests; want the one it decides", len(handed.handed))
	}
	control, controlEnrollment, controlKey := cedarMachine(t, cedarJudgeRows(t, false, usePermit(cedarJudge, "person")))
	none := watchJudge(control)
	creq, err := control.Create(t.Context(), fixturePrincipal(t, control, controlEnrollment),
		signJudgeable(t, control, controlKey, "ACME-12 needs both keys", 600, cedarAuto, cedarJudge), "")
	if err != nil || creq.State != "pending" {
		t.Fatalf("the control's Create = %+v, %v; want a pending request, so the two differ only in who decides", creq, err)
	}
	if creq.JudgeDeciding || len(none.handed) != 0 {
		t.Errorf("the control, whose %s only a person may permit, was handed to the judge (%d requests); the kind Cedar allowed is what sends it there", cedarJudge, len(none.handed))
	}
}

// TestWithheldNameOnlyPersonSettlesUnderCedar: a converted policy that permits a withheld profile
// at automatic and at judge still sends the request to a person. The withheld floor keeps the
// automatic permit from answering a session the name is withheld from, and the machine's own rule
// — which Cedar can narrow but never widen — refuses the judge's settle of it.
//
// The control comes first: the same policy and the same request with nothing withheld is granted
// at once, which is what shows the automatic permit does admit this requester and the withhold is
// the whole of the difference.
func TestWithheldNameOnlyPersonSettlesUnderCedar(t *testing.T) {
	t.Parallel()
	rows := cedarJudgeRows(t, false, usePermit(cedarJudge, "automatic"), judgePermit(), withheldFloor())
	control, controlEnrollment, controlKey := cedarMachine(t, rows)
	granted, err := control.Create(t.Context(), fixturePrincipal(t, control, controlEnrollment),
		signJudgeable(t, control, controlKey, "ACME-12 needs the key", 600, cedarJudge), "")
	if err != nil || granted.State != "granted" {
		t.Fatalf("the control, the same policy with nothing withheld, = %+v, %v; want a grant at once", granted, err)
	}
	m, enrollmentID, key := cedarMachine(t, rows)
	if _, err := m.Store.Pool.Exec(t.Context(),
		`insert into withheld_secrets (enrollment_id, name) values ($1,$2)`, enrollmentID, cedarJudge); err != nil {
		t.Fatalf("withhold %s: %v", cedarJudge, err)
	}
	req := pendingJudgeable(t, m, enrollmentID, key, "ACME-12 needs the key", 600, cedarJudge)
	// The withheld floor blocks the automatic permit and allows the judge's kind, so Cedar's own
	// answer may well hand this request to the judge. The machine's rule is what refuses the
	// judge's settle of it, which is why this reads the settle rather than who the record waits
	// on: Cedar can narrow that rule and never widen it.
	_, err = m.ApplyJudgeDecision(t.Context(), *req.RecordID, "test-judge",
		map[string]any{"verdict": "grant"}, m.scopeForDecision(t.Context(), *req.RecordID))
	if !errors.Is(err, record.ErrNotApprover) || !strings.Contains(err.Error(), "withheld") {
		t.Fatalf("the judge's settle of a withheld name = %v; want ErrNotApprover saying it is withheld, whatever the policy permits", err)
	}
	if settled := readDecided(t, m, *req.RecordID); settled.events != 0 {
		t.Errorf("the refused settle wrote %d decision events; a judge that may not settle decides nothing", settled.events)
	}
}

// TestJudgedGrantNeedsLifetimeUnderCedar: the judge settles no request that names no lifetime,
// whatever Cedar answers for it (record.MayJudge). Create bounds every request it hands the judge
// by the permit's judge seconds, on a credential tagged default-grant=session too, so the only
// request that reaches the judge with none is one a broker with no judge left pending.
//
// The bounded requests come first and are granted, so the refusal is the missing lifetime's and
// not the permit's: all three requests ask for the same name under the same permit.
func TestJudgedGrantNeedsLifetimeUnderCedar(t *testing.T) {
	t.Parallel()
	settle := func(m *Machine, req Request) (Decision, error) {
		return m.ApplyJudgeDecision(t.Context(), *req.RecordID, "test-judge",
			map[string]any{"verdict": "grant"}, m.scopeForDecision(t.Context(), *req.RecordID))
	}
	for _, sessionDefault := range []bool{false, true} {
		m, enrollmentID, key := cedarMachine(t, cedarJudgeRows(t, sessionDefault, judgePermit()))
		handed := watchJudge(m)
		req, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID),
			signRequest(t, m, key, "ACME-12 needs the key", cedarJudge), "")
		if err != nil || req.State != "pending" || req.RecordID == nil || !req.JudgeDeciding || len(handed.handed) != 1 {
			t.Fatalf("Create (session default %t) = %+v, %v, handed to the judge %d times; want one pending request that is the judge's", sessionDefault, req, err, len(handed.handed))
		}
		if req.LifetimeSeconds == nil || *req.LifetimeSeconds != 900 {
			t.Fatalf("the judge's request (session default %t) carries the lifetime %v; want its permit's 900 seconds", sessionDefault, req.LifetimeSeconds)
		}
		if dec, err := settle(m, req); err != nil || dec.GrantID == "" {
			t.Fatalf("the judge's grant of a bounded request (session default %t) = %+v, %v; want a grant", sessionDefault, dec, err)
		}
	}
	m, enrollmentID, key := cedarMachine(t, cedarJudgeRows(t, true, judgePermit()))
	m.Judge = nil
	req, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID),
		signRequest(t, m, key, "ACME-12 needs the key", cedarJudge), "")
	if err != nil || req.State != "pending" || req.RecordID == nil || req.LifetimeSeconds != nil {
		t.Fatalf("Create on a broker with no judge = %+v, %v; want a pending request that names no lifetime", req, err)
	}
	m.Judge = func(PendingRequest) {}
	if dec, err := settle(m, req); !errors.Is(err, record.ErrNotJudgeable) || !strings.Contains(err.Error(), "names no lifetime") {
		t.Fatalf("the judge's settle of a request that names no lifetime = %+v, %v; want ErrNotJudgeable naming the lifetime", dec, err)
	}
	if settled := readDecided(t, m, *req.RecordID); settled.events != 0 {
		t.Errorf("the refused settle wrote %d decision events; want none", settled.events)
	}
}

// TestKindsAndBindingsSurviveAnEmptyConversion: a deployment with no GitHub App at all, whose
// profiles file declares kinds and no profiles, keeps every airlock binding across its
// conversion. That deployment's raise commits an empty conversion, so the published set is built
// by the converted path at zero rows — and that path rebuilt its proxy rules from the profiles the
// set carried, which such a load left at the zero Profiles, dropping every kind the file declared.
//
// A name that lost its kind keeps its binding, so its release still holds the value back, under
// Airlock.Names, but names no host. The rules then bind no host for it, and the proxy tunnels a
// host it is configured to terminate.
//
// This reads the rules and the release. It does not show what the proxy did: that is decided in
// proxy/ (sessionBinds), from the same Set.ProxyRules, and the end-to-end package drives it.
//
// Both grant paths are covered, because a lost kind reaches them differently. A grant issued
// before the conversion records its kind, so kindLost ends it at its next release. A grant issued
// after records none, so kindLost finds nothing lost and the release passes with no hosts.
//
// The positive runs first on both: the kind binds the name, with its hosts, before anything is
// converted.
func TestKindsAndBindingsSurviveAnEmptyConversion(t *testing.T) {
	t.Parallel()
	const token, kind = "AIRLOCK_TOKEN", "github"
	st := storetest.Open(t)
	local := memory.New(policytest.Proxied(policytest.Secret(token, cedarOwner, policy.TierAgent, "xoxb-v1"), kind))
	operator := cedarOwner
	enrollmentID, key := newEnrollment(t, st, "session", "box-"+t.Name(), &operator, nil)
	loader := policytest.Loader(local)
	loader.Profiles = policytest.Profiles(t, policytest.KindsFile())
	before := policytest.Bound(t, loader, st, nil)
	was := boundKind(before.Get().ProxyRules(), token)
	if was == nil || len(was.Hosts) == 0 {
		t.Fatalf("%s is bound to %+v before any conversion; the whole test rests on its kind binding hosts", token, was)
	}
	if len(before.Get().Kinds()) == 0 {
		t.Fatalf("the set names no kind before any conversion; GET /v1/settings lists these")
	}
	m := &Machine{
		Store: st, Persons: &enroll.Service{}, Policy: before, Secrets: local,
		PendingTTL: 12 * time.Hour, Audience: testAudience, Skew: time.Minute,
		Replay: replayer(st), Subjects: identities(t),
		AirlockProxyURL: testProxyURL, ProxyRoots: func() string { return testCACertificate },
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, before)
	held, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "ACME-12 needs the token", token), "")
	if err != nil || held.GrantID == nil {
		t.Fatalf("Create(%s) before the conversion = %+v, %v; want a grant at once", token, held, err)
	}
	// The empty conversion of a deployment with nothing to move: the record says it converted and
	// the revision holds no row, which is the pair that reaches the defect. It commits at a raise, as
	// every conversion does.
	converted := loader
	converted.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, before, policytest.KindsFile()))
	converted.Policies = rowSource{}
	converted.Converted = func(context.Context) (bool, error) { return true, nil }
	after := policytest.Bound(t, converted, st, nil)
	is := boundKind(after.Get().ProxyRules(), token)
	if is == nil || !slices.Equal(is.Hosts, was.Hosts) {
		t.Fatalf("after the empty conversion %s is bound to %+v; want the kind's own hosts %v, or the proxy carries that host as a tunnel and enforces nothing on it", token, is, was.Hosts)
	}
	if len(after.Get().Kinds()) != len(before.Get().Kinds()) {
		t.Errorf("the converted set names %d kinds and the set before it named %d; GET /v1/settings lists these", len(after.Get().Kinds()), len(before.Get().Kinds()))
	}
	m.Policy = after
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, after)
	release, err := m.Values(t.Context(), *held.GrantID, enrollmentID, ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("the release of the grant issued before the conversion = %+v, %v; want it held behind the proxy, not ended because its kind went", release, err)
	}
	if got := release.Airlock.Names[token].Hosts; !slices.Equal(got, was.Hosts) {
		t.Errorf("the grant issued before the conversion is released with hosts %v; want its kind's %v", got, was.Hosts)
	}
	fresh, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "ACME-12 needs it again", token), "")
	if err != nil || fresh.GrantID == nil {
		t.Fatalf("Create(%s) after the conversion = %+v, %v; want a grant at once", token, fresh, err)
	}
	again, err := m.Values(t.Context(), *fresh.GrantID, enrollmentID, ReleaseCall{})
	if err != nil || again.Airlock == nil {
		t.Fatalf("the release of the grant issued after the conversion = %+v, %v; want it held behind the proxy", again, err)
	}
	if got := again.Airlock.Names[token].Hosts; !slices.Equal(got, was.Hosts) {
		t.Errorf("the grant issued after the conversion is released with hosts %v; want its kind's %v. A grant that records no kind is never ended for losing one, so its release is the only place the loss shows", got, was.Hosts)
	}
	if again.Values[token] != "" {
		t.Errorf("%s was handed over in Values; a name the rules bind is held back, and one they do not is exactly what a tunnel carries", token)
	}
}

// boundedName is an agent-tier key a non-owner may ask for, with a judge tag of judgeSeconds and
// a max-grant of capSeconds, which is the pair TestPreEvaluationUsesOneSecond turns on: the judge
// bound is the shorter, so it is what refuses, and the cap is what the pre-evaluation would have
// read had it run at the request's own lifetime.
func boundedName(t *testing.T, m *Machine, name string, judgeSeconds, capSeconds int, sessionDefault bool) {
	t.Helper()
	secret := policytest.ListedSecret(name, otherPerson, policy.TierAgent, fixtureOperator, "bounded-v1")
	secret.Tags[policy.TagMaxGrant] = (time.Duration(capSeconds) * time.Second).String()
	if sessionDefault {
		secret.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	}
	retag(t, m, policytest.Judged(secret, judgeSeconds, ""))
}

// TestPreEvaluationUsesOneSecond: the evaluations Create runs before a request's own lifetime is
// bounded read one second, not the lifetime the request asked for, so every lifetime refusal
// comes from the bound that refused it with that bound's own wording. The name here is a judge key
// of 600 seconds whose max-grant allows 1800, asked for by a person who is not its owner.
//
// A request signing 3600 seconds is refused by the judge bound, 600, and reads as it does before
// the conversion. A request signing 1800 — exactly what the max-grant allows — is refused by the
// same 600, which is the control: were the pre-evaluation run at the request's own lifetime, the
// name would not be the judge's to bound and the refusal would carry the cap's 1800 instead. A
// request that signs nothing is created and held by the judge at 600, and a default-grant=session
// name is too, since the judge's bound is what a session-long default is cut to.
func TestPreEvaluationUsesOneSecond(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := newJudgeFixture(t)
	const name = "BOUNDED_KEY"
	boundedName(t, m, name, 600, 1800, false)
	for _, signed := range []int{3600, 1800} {
		_, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signJudgeable(t, m, key, "ACME-12 needs the key", signed, name), "")
		var bound *LifetimeBoundError
		if !errors.Is(err, ErrGrantRequiresLifetime) || !errors.As(err, &bound) || bound.MaxSeconds != 600 {
			t.Fatalf("a request signing %ds = %v; want a typed 600-second refusal, the judge's bound and not the 1800-second cap", signed, err)
		}
		if want := "a requested secret requires a shorter grant lifetime: " + name + "'s judge grants at most 10m; ask with agent-secrets --ttl 10m"; err.Error() != want {
			t.Errorf("a request signing %ds reads %q; want %q", signed, err.Error(), want)
		}
	}
	unsigned, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "ACME-12 needs the key", name), "")
	if err != nil || unsigned.State != "pending" || unsigned.LifetimeSeconds == nil || *unsigned.LifetimeSeconds != 600 {
		t.Fatalf("a request signing no lifetime = %+v, %v; want one pending at the judge's 600 seconds", unsigned, err)
	}
	if !unsigned.JudgeDeciding {
		t.Errorf("the request waits on %v rather than the judge; its name is a judge key the requester may reach", unsigned.Approver)
	}
	boundedName(t, m, name, 600, 1800, true)
	session, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "ACME-13 needs the key", name), "")
	if err != nil || session.LifetimeSeconds == nil || *session.LifetimeSeconds != 600 {
		t.Fatalf("a default-grant=session name = %+v, %v; want the judge's 600 seconds, which a session-long default is cut to", session, err)
	}
}

// TestWithheldJudgeCapAtCreate: a withheld agent-tier key tagged judge=60 is bounded at create by
// those 60 seconds, as a key that is not withheld is, and the judge still settles none of it. The
// two rules are separate: withholding makes the name a human-tier one, which is what puts the
// request to a decision at all, and the judge's bound then applies to the request it holds, while
// the settle check refuses the judge at the end.
//
// Each half is its own control for the other. A build that let withholding lift the judge's bound
// would create the unsigned request at the fixture's own default rather than 60 seconds, and
// would not refuse the 61-second request; a build that let the judge settle a withheld name would
// pass the first two and fail the last.
func TestWithheldJudgeCapAtCreate(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := newJudgeFixture(t)
	const name = "DEEL_API_KEY"
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, name, 60, "")
	if _, err := m.Store.Pool.Exec(t.Context(),
		`insert into withheld_secrets (enrollment_id, name) values ($1,$2)`, enrollmentID, name); err != nil {
		t.Fatalf("withhold %s: %v", name, err)
	}
	unsigned, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "ACME-12 needs the key", name), "")
	if err != nil || unsigned.State != "pending" || unsigned.LifetimeSeconds == nil || *unsigned.LifetimeSeconds != 60 {
		t.Fatalf("a withheld judge key signing no lifetime = %+v, %v; want one pending at its judge tag's 60 seconds", unsigned, err)
	}
	_, err = m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signJudgeable(t, m, key, "ACME-13 needs the key", 61, name), "")
	var bound *LifetimeBoundError
	if !errors.Is(err, ErrGrantRequiresLifetime) || !errors.As(err, &bound) || bound.MaxSeconds != 60 {
		t.Fatalf("a withheld judge key signing 61s = %v; want a typed 60-second refusal", err)
	}
	if unsigned.RecordID == nil {
		t.Fatal("the pending request carries no record to settle")
	}
	_, err = m.ApplyJudgeDecision(t.Context(), *unsigned.RecordID, judgeModel,
		map[string]any{"verdict": "grant"}, m.scopeForDecision(t.Context(), *unsigned.RecordID))
	if !errors.Is(err, record.ErrNotApprover) || !strings.Contains(err.Error(), "withheld from this session, and the judge settles no withheld name") {
		t.Fatalf("the judge's settle of a withheld name = %v; want ErrNotApprover saying the judge settles no withheld name", err)
	}
}

// TestLoweredBoundKeepsRequestPending: a request pending for 1800 seconds, whose name's max-grant
// a policy change then lowers to 600, is no one's to approve until its session asks again within
// that bound. The owner's decision is refused ErrNotApprover and the request stays pending, so the
// session may ask again; it is not denied, which would end it.
//
// The control is the same decision before the bound is lowered, which settles the request: that
// is what shows the refusal is the lowered bound's and not something else about this fixture.
// currentPolicyAdmits reads the request's own lifetime for this one check alone — every
// evaluation beside it reads one second — so a build that evaluated the policy at that lifetime
// instead would record the request denied rather than leave it pending.
func TestLoweredBoundKeepsRequestPending(t *testing.T) {
	t.Parallel()
	const name = "DEEL_API_KEY"
	// The control has a machine of its own: the grant it leaves live would answer the next request.
	settled, controlEnrollment, controlKey, controlApprover := newFixture(t)
	control := pendingJudgeable(t, settled, controlEnrollment, controlKey, "ACME-11 needs the key", 1800, name)
	if control.RecordID == nil {
		t.Fatal("the control's request carries no record")
	}
	if _, err := settled.ApplyDecision(t.Context(), *control.RecordID, true, controlApprover); err != nil {
		t.Fatalf("the control, the same decision before the bound is lowered, = %v; want it settled", err)
	}
	m, enrollmentID, key, approver := newFixture(t)
	req := pendingJudgeable(t, m, enrollmentID, key, "ACME-12 needs the key", 1800, name)
	if req.RecordID == nil {
		t.Fatal("the request carries no record")
	}
	retag(t, m, retagged(t, fixtureStore(m), name, policy.TagMaxGrant, "10m"))
	_, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver)
	if !errors.Is(err, record.ErrNotApprover) || !errors.Is(err, ErrGrantRequiresLifetime) {
		t.Fatalf("the owner's decision after the bound was lowered = %v; want ErrNotApprover wrapping ErrGrantRequiresLifetime", err)
	}
	if want := name + " now allows grants of at most 10m, shorter than this request asks, so no one may approve it now; its session asks again within that bound"; !strings.Contains(err.Error(), want) {
		t.Errorf("the refusal reads %q; want it to say %q", err.Error(), want)
	}
	var state string
	if err := m.Store.Pool.QueryRow(t.Context(), `select state from requests where record_id=$1`, *req.RecordID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "pending" {
		t.Errorf("the request is %q after the refused decision; want it still pending, so its session may ask again within the bound", state)
	}
}
