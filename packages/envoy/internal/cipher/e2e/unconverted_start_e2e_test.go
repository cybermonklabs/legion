package e2e

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unconvertedGeneration is the profiles generation the release before the policy store served at,
// which is the earlier release below. A deployment rolls this image in at that generation, and
// then raises it with every routine edit of its file.
const unconvertedGeneration int64 = 4

// mainDeployment is a database the earlier release served, holding its head at
// unconvertedGeneration, and what it would write there at a routine raise: probe and configuration
// are the listing and the configuration of the brokers this test starts over it.
type mainDeployment struct {
	st            *store.Store
	head          policyrev.Head
	probe         policyrev.Head
	configuration policy.Configuration
}

// unconvertedStart commits the earlier release's head (policytest.CommitMainHead). The probe it
// reads the listing from is a rig of the same options on a database of its own with no policy
// source, so its configuration, its profiles file and its store listing are the ones the brokers
// under test start with.
func unconvertedStart(t *testing.T) mainDeployment {
	t.Helper()
	d := mainDeployment{st: storetest.Open(t)}
	o := unconvertedOptions(t, d.st, unconvertedGeneration)
	probeOptions := o
	probeOptions.store, probeOptions.convertLater = nil, true
	probe := newPolicyRig(t, probeOptions)
	d.probe, d.configuration = probe.head(t), probe.configuration
	d.head = policytest.CommitMainHead(testwait.Context(t), t, d.st, d.probe, d.configuration, policytest.Profiles(t, o.profilesFile))
	if d.head.ProfileGeneration != unconvertedGeneration {
		t.Fatalf("the earlier release's head is of generation %d; want %d", d.head.ProfileGeneration, unconvertedGeneration)
	}
	return d
}

// mainDigest is the snapshot digest the earlier release writes at a routine raise to generation,
// over the same listing and configuration (policytest.MainCandidate).
func (d mainDeployment) mainDigest(t *testing.T, generation int64) string {
	t.Helper()
	return policytest.MainCandidate(t, d.probe, d.configuration, policytest.Profiles(t, unconvertedFile(t, generation))).SnapshotDigest
}

// unconvertedFile is the rig's own profiles file, the one the request scenarios decide on, at
// generation: the file the earlier release served, and what a routine edit leaves of it.
func unconvertedFile(t *testing.T, generation int64) string {
	t.Helper()
	var document map[string]json.RawMessage
	if err := json.Unmarshal([]byte(policytest.KindsFileOf(policyKinds, profilePEntry, profileP2Entry, profileP3Entry, profileQEntry)), &document); err != nil {
		t.Fatal(err)
	}
	document["generation"] = json.RawMessage(strconv.FormatInt(generation, 10))
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// unconvertedOptions is one broker over st at generation with the deployment's settings for App
// operations and the github_app field as the earlier release reads them (dispatch bound to A, the
// account's repositories acme/widgets alone, and A the one App the field may hand over), and a
// file without the policy_store field. The opted-in raise sets withoutPolicyStore false.
func unconvertedOptions(t *testing.T, st *store.Store, generation int64) policyRigOptions {
	t.Helper()
	return policyRigOptions{
		store:              st,
		profilesFile:       unconvertedFile(t, generation),
		appOperations:      map[string]config.AppOperationBinding{appOperationsCaller: {Source: appA, AppID: fixtureAppID(t)}},
		appRepositories:    map[string][]string{appOperationsAccount: {widgets}},
		fieldSecrets:       []string{appA},
		withoutPolicyStore: true,
	}
}

// policyTablesOf are how many policy revisions, conversions, converted credential rows and policy
// changes st holds: everything a conversion writes.
func policyTablesOf(t *testing.T, st *store.Store) (revisions, conversions, credentials, changes int) {
	t.Helper()
	if err := st.Pool.QueryRow(testwait.Context(t), `select (select count(*) from policy_revisions),
		(select count(*) from policy_conversions), (select count(*) from cedar_credentials), (select count(*) from policy_changes)`).Scan(&revisions, &conversions, &credentials, &changes); err != nil {
		t.Fatalf("count the policy store's tables: %v", err)
	}
	return revisions, conversions, credentials, changes
}

// requireUnconvertedHead requires that the store's head is want and that it is as the earlier
// release writes one: the same revision, snapshot digest and configuration digest, descriptor
// version 2, no cedar member in its snapshot, revisions revisions in all, no conversion, no
// converted row and no policy change; and that the set this broker publishes is of that revision
// and unconverted.
func (r *policyRig) requireUnconvertedHead(t *testing.T, when string, want policyrev.Head, revisions int) {
	t.Helper()
	head := r.head(t)
	if head.Revision != want.Revision || head.SnapshotDigest != want.SnapshotDigest || head.ConfigurationDigest != want.ConfigurationDigest ||
		head.DescriptorVersion != policytest.MainDescriptorVersion || head.ProfileGeneration != want.ProfileGeneration {
		t.Fatalf("%s the head is revision %d, generation %d, version %d, digest %s; want revision %d, generation %d, version %d, digest %s",
			when, head.Revision, head.ProfileGeneration, head.DescriptorVersion, head.SnapshotDigest,
			want.Revision, want.ProfileGeneration, policytest.MainDescriptorVersion, want.SnapshotDigest)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(head.Snapshot, &members); err != nil {
		t.Fatalf("%s the head's snapshot does not read: %v", when, err)
	}
	if cedar, holds := members["cedar"]; holds {
		t.Fatalf("%s the head's snapshot holds the cedar member %s, which the earlier release does not write", when, cedar)
	}
	if held, conversions, credentials, changes := policyTablesOf(t, r.Store); held != revisions || conversions != 0 || credentials != 0 || changes != 0 {
		t.Fatalf("%s the store holds %d revisions, %d conversions, %d converted credential rows and %d policy changes; want %d revisions and nothing converted",
			when, held, conversions, credentials, changes, revisions)
	}
	if set := r.Policy.Get(); !set.Unconverted() || set.Head.Revision != want.Revision {
		t.Fatalf("%s the broker publishes revision %d, unconverted: %t; want revision %d, unconverted", when, set.Head.Revision, set.Unconverted(), want.Revision)
	}
}

// requireConvertedHead requires the one conversion this store makes, a head of generation at this
// build's descriptor version, revisions revisions in all, and a published set that has converted.
func (r *policyRig) requireConvertedHead(t *testing.T, when string, generation int64, revisions int) {
	t.Helper()
	held, conversions, credentials, _ := policyTablesOf(t, r.Store)
	if held != revisions || conversions != 1 || credentials == 0 || !r.conversionRecorded(t) || r.Policy.Get().Unconverted() {
		t.Fatalf("%s the store holds %d revisions, %d conversions and %d converted credential rows, and the set is unconverted: %t; want %d revisions and one conversion",
			when, held, conversions, credentials, r.Policy.Get().Unconverted(), revisions)
	}
	if head := r.head(t); head.ProfileGeneration != generation || head.DescriptorVersion != policy.DescriptorVersion {
		t.Fatalf("%s the head is generation %d at version %d; want generation %d at version %d", when, head.ProfileGeneration, head.DescriptorVersion,
			generation, policy.DescriptorVersion)
	}
}

// reloaded requires check to hold before and after a full reload of r's policy, so a reload never
// commits what the start did not.
func (r *policyRig) reloaded(t *testing.T, check func(when string)) {
	t.Helper()
	check("after the start,")
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("a full reload: %v", err)
	}
	check("after a full reload,")
}

// unconvertedAnswer is what one request of the five decisions answered, as its client and GitHub
// see it: the status, Cipher's code where it wrote one, and whether GitHub saw the request.
type unconvertedAnswer struct {
	what   string
	status int
	code   string
	seen   bool
}

// fieldNarrowing is the github_app field a client before --target sends: one account, read only.
var fieldNarrowing = map[string]any{"owner": standAccount, "read_only": true}

// unconvertedDecisions drives the five decisions, each beside its nearest refused neighbour, and
// requires each to answer as the earlier release does. It answers the named profile's answers,
// every other answer, and the grant whose release it read. converted says which refusal of the
// github_app field's neighbour to read: the earlier release's words, naming the setting, or the
// converted policy's, naming the permit it lacks. Its code and status are the same, and are what
// the answers carry.
//
//   - A named profile: P's answers to the recorded requests, which testdata/named-profile-before.json
//     holds and which hold their own refused neighbours (GET /user and GET /search/issues).
//   - A request at the proxy: under Q, a read of acme/gadgets is forwarded under a minted token; GET
//     /user is refused 400 before any forward, as the earlier release's proxy answers a request that
//     names no repository (proxy/github_account.go:254 at 7e8390595397).
//   - A release: a grant of P releases placeholders and no token; the same grant read by another
//     person's session is refused 403 NOT_YOURS (api/handlers_requests.go:762 there).
//   - An App operation: dispatch's operation on acme/widgets reaches GitHub signed as A; the same on
//     acme/gadgets, outside its account's repositories, is refused 403 APP_REPOSITORY_NOT_PERMITTED
//     (api/handlers_app_operations.go:54 there).
//   - The github_app field: the owner's request for A with the field is granted, and its release
//     hands the token over outside the airlock; the same for B, which
//     BROKER_GITHUB_APP_FIELD_SECRETS does not name, is refused 400 GITHUB_APP_FIELD_REMOVED naming
//     that setting (requests/github_app.go:194 and api/handlers_requests.go:38 there).
func (r *policyRig) unconvertedDecisions(t *testing.T, s session, converted bool) ([]namedProfileAnswer, []unconvertedAnswer, string) {
	t.Helper()
	var answers []unconvertedAnswer

	// The named profile.
	_, password, _, slots := r.under(t, s, profileP)
	named := namedProfileAnswers(t, r, password, slots, profileP)

	// The request at the proxy.
	_, qPassword, qHeld, _ := r.under(t, s, profileQ)
	status, body := r.through(t, qPassword, qHeld, proxyCall{path: readGadgets})
	call := r.requireForwarded(t, "the read of "+gadgets+" under "+profileQ, status, body, http.MethodGet, readGadgets)
	if !call.Minted {
		t.Fatalf("the read of %s under %s reached GitHub under no minted token", gadgets, profileQ)
	}
	answers = append(answers, unconvertedAnswer{"GET " + readGadgets + " under " + profileQ, status, cipherCode(body), true})
	from := r.mark()
	status, body = r.through(t, qPassword, qHeld, proxyCall{path: "/user"})
	if sent := r.requestsSince(t, from.calls); status != http.StatusBadRequest || !proxyRefusal(body) || !strings.Contains(string(body), "names no repository") || len(sent) != 0 {
		t.Fatalf("GET /user under %s = %d %q, reaching GitHub with %d calls; want the earlier release's 400 naming no repository, before any forward",
			profileQ, status, body, len(sent))
	}
	answers = append(answers, unconvertedAnswer{"GET /user under " + profileQ, status, "", false})

	// The release.
	grantID := r.grant(t, s, profileP)
	status, body = r.releaseOf(t, s, grantID)
	if status != http.StatusOK || holdsStandToken(body) {
		t.Fatalf("the release of %s = %d, holding a token of the stand: %t; want the earlier release's placeholders and no token", profileP, status, holdsStandToken(body))
	}
	answers = append(answers, unconvertedAnswer{"the release of " + profileP, status, "", false})
	status, body = r.releaseOf(t, r.enrol(t, policyMember), grantID)
	if status != http.StatusForbidden || cipherCode(body) != "NOT_YOURS" || holdsStandToken(body) {
		t.Fatalf("the release of %s's grant by %s = %d %s; want the earlier release's 403 NOT_YOURS and no token", policyOwner, policyMember, status, cipherCode(body))
	}
	answers = append(answers, unconvertedAnswer{"the release by another person", status, cipherCode(body), false})

	// The App operation.
	from = r.mark()
	status, body = r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	r.requireReachedWithAppToken(t, "the App operation on "+widgets, from, status, body, http.MethodGet, installationPath(widgets))
	answers = append(answers, unconvertedAnswer{"the App operation on " + widgets, status, cipherCode(body), true})
	from = r.mark()
	status, body = r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "gadgets"))
	if sent := r.requestsSince(t, from.calls); status != http.StatusForbidden || cipherCode(body) != codeRepositoryNotPermitted || len(sent) != 0 {
		t.Fatalf("the App operation on %s = %d %s, reaching GitHub with %d calls; want the earlier release's 403 %s before anything is signed",
			gadgets, status, body, len(sent), codeRepositoryNotPermitted)
	}
	answers = append(answers, unconvertedAnswer{"the App operation on " + gadgets, status, cipherCode(body), false})

	// The github_app field.
	compact := signAgentSecretRequest(t, s.key, r.URL, "the github_app field", appA)
	status, body = r.call(t, s, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil, "github_app": fieldNarrowing})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "granted" || created.GrantID == nil {
		t.Fatalf("the owner's request for %s with the github_app field = %d %s; want the earlier release's grant at once", appA, status, body)
	}
	status, body = r.call(t, s, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", map[string]any{"github_app": fieldNarrowing})
	released := decode[struct {
		GitHubApp *struct {
			Owner string `json:"owner"`
		} `json:"github_app"`
	}](t, body)
	if status != http.StatusOK || !holdsStandToken(body) || released.GitHubApp == nil || released.GitHubApp.Owner != standAccount {
		t.Fatalf("the release of %s with the github_app field = %d, holding a token: %t, narrowed to %+v; want the earlier release's token outside the airlock, for %s",
			appA, status, holdsStandToken(body), released.GitHubApp, standAccount)
	}
	answers = append(answers, unconvertedAnswer{"the github_app field for " + appA, status, "", false})
	compact = signAgentSecretRequest(t, s.key, r.URL, "the github_app field", appB)
	status, body = r.call(t, s, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil, "github_app": fieldNarrowing})
	why := "BROKER_GITHUB_APP_FIELD_SECRETS does not name " + appB
	if converted {
		why = "no app-field policy of " + appB + " answers this requester at once"
	}
	if status != http.StatusBadRequest || cipherCode(body) != "GITHUB_APP_FIELD_REMOVED" || !strings.Contains(string(body), why) || holdsStandToken(body) {
		t.Fatalf("the request for %s with the github_app field = %d %s; want 400 GITHUB_APP_FIELD_REMOVED saying %q", appB, status, body, why)
	}
	answers = append(answers, unconvertedAnswer{"the github_app field for " + appB, status, cipherCode(body), false})
	return named, answers, grantID
}

// requireSameDecisions drives the five decisions on r and requires them to answer as want and
// named did, and answers how many App-operation decisions the store then holds.
func (r *policyRig) requireSameDecisions(t *testing.T, when string, converted bool, named []namedProfileAnswer, want []unconvertedAnswer) int {
	t.Helper()
	gotNamed, got, _ := r.unconvertedDecisions(t, r.enrol(t, policyOwner), converted)
	if differences := namedProfileDifferences(named, gotNamed); len(differences) != 0 {
		t.Fatalf("%s the named profile answers otherwise:\n%s", when, strings.Join(differences, "\n"))
	}
	if !slices.Equal(want, got) {
		t.Fatalf("%s the five decisions answer %+v; want %+v, as on the earlier release's head", when, got, want)
	}
	return r.appOperationRecords(t)
}

// appOperationRecords is how many App-operation decisions the store holds.
func (r *policyRig) appOperationRecords(t *testing.T) int {
	t.Helper()
	recorded := 0
	for _, row := range r.decisions(t) {
		if row.Route == "app-operation" {
			recorded++
		}
	}
	return recorded
}

// TestAnUnconvertedStoreIsServedAsMainServesIt: a database the earlier release served, its head at
// descriptor version 2 with no conversion, is served by this image as that release serves it until
// its profiles file opts in, and by the policy store alone from the conversion on, with or without
// the field.
//
//  1. The earlier release's head is committed through the store's own commit (unconvertedStart).
//  2. The start at that release's generation, without the field: it serves that head, commits
//     nothing and converts nothing, and a full reload changes neither. The five decisions answer as
//     that release does, each beside its refused neighbour (unconvertedDecisions); the named
//     profile's answers are the recorded ones. A policy change is refused 409 POLICY_NOT_CONVERTED,
//     with nothing written.
//  3. A routine raise, a file without the field: one new revision as the earlier release writes it
//     at that generation (its digest, version 2, no cedar member), nothing converted. The rig's
//     policy store has every reader a conversion needs, so the file alone keeps it from converting.
//     A grant from before releases on, its entry unchanged, as that release does
//     (requests/machine_read.go:423 and :328 at 7e8390595397). The five decisions answer as before,
//     and the old rules record nothing.
//  4. A raise whose file opts in: one conversion, version 3. The grant from before is live, the
//     five decisions answer as before, now each decided and recorded by the policy store.
//  5. A raise that drops the field: converted still, no second conversion, the same answers, each
//     recorded, though the old settings are still set; and a policy change is taken and decides:
//     the App operation its forbid covers is refused, which the settings alone allow.
//
// Its controls are the mutants e2e-unconverted-start-converts (step 2 converts),
// e2e-unconverted-identity-holds-cedar (step 2 commits a revision of its own over the earlier
// release's), e2e-routine-raise-converts (step 3 converts),
// e2e-unconverted-rules-outlive-the-conversion (the settings go on deciding after step 4) and
// e2e-old-rules-return-without-the-field (they decide again at step 5), each of which names this
// test.
func TestAnUnconvertedStoreIsServedAsMainServesIt(t *testing.T) {
	t.Parallel()
	d := unconvertedStart(t)

	// 2. The start at the earlier release's generation.
	r := newPolicyRig(t, unconvertedOptions(t, d.st, unconvertedGeneration))
	r.reloaded(t, func(when string) { r.requireUnconvertedHead(t, when, d.head, 1) })
	s := r.enrol(t, policyOwner)
	named, before, grantID := r.unconvertedDecisions(t, s, false)
	recorded := readNamedProfileRecord(t)
	if why := namedProfileUnrecorded(recorded); why != "" {
		t.Fatalf("%s holds no recording to compare the earlier release's named profile with: %s; record it with %s", namedProfileFile, why, namedProfileRecordCommand)
	}
	if differences := namedProfileDifferences(recorded.Answers, named); len(differences) != 0 {
		t.Fatalf("the named profile on the earlier release's head answers otherwise than recorded at %s:\n%s", recorded.Commit, strings.Join(differences, "\n"))
	}
	if recordedOps := r.appOperationRecords(t); recordedOps != 0 {
		t.Fatalf("the unconverted store recorded %d App-operation decisions; the earlier release records none, since no policy decided them", recordedOps)
	}
	r.requireUnconvertedHead(t, "after the five decisions,", d.head, 1)
	revision, items := r.state(t)
	changes, audit := r.recordedChanges(t)
	forbid := forbidBinding(appA, appOperationsCaller, widgets)
	refused := r.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format, Policies: []policyfile.Policy{forbid}})
	if refused.status != http.StatusConflict || refused.code != "POLICY_NOT_CONVERTED" {
		t.Fatalf("a policy change on the unconverted store = %d %s %+v; want 409 POLICY_NOT_CONVERTED", refused.status, refused.code, refused.refuse)
	}
	r.requireNothingWrittenSince(t, "the refused policy change", revision, items, changes, audit)
	r.requireUnconvertedHead(t, "after the refused policy change,", d.head, 1)

	// 3. A routine raise.
	raised := newPolicyRig(t, unconvertedOptions(t, d.st, unconvertedGeneration+1))
	routine := raised.head(t)
	if want := d.mainDigest(t, unconvertedGeneration+1); routine.Revision != d.head.Revision+1 || routine.SnapshotDigest != want ||
		routine.ConfigurationDigest != d.head.ConfigurationDigest || routine.ProfileGeneration != unconvertedGeneration+1 {
		t.Fatalf("the routine raise committed revision %d of generation %d, digest %s, configuration %s; want revision %d of generation %d as the earlier release writes it, digest %s, configuration %s",
			routine.Revision, routine.ProfileGeneration, routine.SnapshotDigest, routine.ConfigurationDigest,
			d.head.Revision+1, unconvertedGeneration+1, want, d.head.ConfigurationDigest)
	}
	raised.reloaded(t, func(when string) { raised.requireUnconvertedHead(t, when, routine, 2) })
	if status, body := raised.releaseOf(t, s, grantID); status != http.StatusOK || holdsStandToken(body) {
		t.Fatalf("the grant of %s made before the routine raise releases %d after it, holding a token: %t; want it released on, its entry unchanged", profileP, status, holdsStandToken(body))
	}
	if recordedOps := raised.requireSameDecisions(t, "after the routine raise,", false, named, before); recordedOps != 0 {
		t.Fatalf("after the routine raise the store holds %d App-operation decisions; the old rules record none", recordedOps)
	}
	raised.requireUnconvertedHead(t, "after the five decisions at the routine raise,", routine, 2)

	// 4. A raise whose file opts in.
	opted := unconvertedOptions(t, d.st, unconvertedGeneration+2)
	opted.withoutPolicyStore = false
	next := newPolicyRig(t, opted)
	next.reloaded(t, func(when string) { next.requireConvertedHead(t, when, unconvertedGeneration+2, 3) })
	if status, body := next.releaseOf(t, s, grantID); status != http.StatusOK || holdsStandToken(body) {
		t.Fatalf("the grant of %s released before the conversion = %d after it, holding a token: %t; want it still live", profileP, status, holdsStandToken(body))
	}
	convertedOps := next.requireSameDecisions(t, "after the conversion,", true, named, before)
	if convertedOps == 0 {
		t.Fatal("the converted store recorded no App-operation decision, so a count of none before the conversion proves nothing")
	}

	// 5. A raise that drops the field.
	later := newPolicyRig(t, unconvertedOptions(t, d.st, unconvertedGeneration+3))
	later.reloaded(t, func(when string) { later.requireConvertedHead(t, when, unconvertedGeneration+3, 4) })
	if recordedOps := later.requireSameDecisions(t, "after the field was dropped,", true, named, before); recordedOps <= convertedOps {
		t.Fatalf("after the field was dropped the store holds %d App-operation decisions, as many as before (%d); the old rules answered", recordedOps, convertedOps)
	}
	over := later.head(t)
	if applied := later.addPolicies(t, forbid); applied != over.Revision+1 {
		t.Fatalf("the policy change after the field was dropped applied at revision %d; want %d, a new revision over %d", applied, over.Revision+1, over.Revision)
	}
	status, body := later.appOperation(t, later.uiToken, repositoryInstallation(standAccount, "widgets"))
	if read := requireAppRefused(t, "the App operation the taken policy forbids", status, body, "forbid"); !slices.Equal(read.Policies, []string{forbid.ID}) {
		t.Fatalf("the App operation on %s is refused naming %v; want the forbid %s, which the settings alone do not know", widgets, read.Policies, forbid.ID)
	}
	later.oneDecision(t, "the record of the forbid's refusal", func(row decisionRow) bool {
		return row.Route == "app-operation" && row.Path == installationPath(widgets) && !row.Allowed && row.Reason == "forbid" && slices.Equal(row.Policies, []string{forbid.ID})
	})
	later.requireConvertedHead(t, "after the policy change,", unconvertedGeneration+3, 5)
}
