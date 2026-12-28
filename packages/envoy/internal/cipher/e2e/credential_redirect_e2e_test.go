package e2e

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/policywrite"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two Apps of this file and their two owners, each with an App id and a key of its own, so
// which App signed is read from the token on the wire and never from a name in the policy.
//
// Ada's is a github-app-kms credential and Grace's a plain github-app, the two types a GitHub App
// is served under. The pair is what makes the redirect reachable: a row of Ada's that names the
// other type and Grace's address is the row that a load trusting the row's address would read from
// (e2e-credential-location-from-row.patch), and Grace's value parses only at Grace's own
// type.
const (
	redirectAda   = "ADA_APP"
	redirectGrace = "GRACE_APP"

	redirectAdaRead   = "ADA_READ"
	redirectGraceRead = "GRACE_READ"

	redirectAdaOwner   = policyOwner
	redirectGraceOwner = "grace@example.com"

	redirectAdaAppID   = "501"
	redirectGraceAppID = "502"

	// The one Cloud KMS key version Ada's value names, and the one the deployment binds her secret
	// to (BROKER_KMS_APP_SECRETS).
	redirectAdaKeyVersion = "projects/acme/locations/us-central1/keyRings/github-apps/cryptoKeys/ada-app/cryptoKeyVersions/1"

	// The refusal of a change that writes a fact of the secret store (policywrite's storeFacts).
	codePolicyInvalid     = "POLICY_INVALID"
	reasonCredentialStore = "credential-store-fact"
)

// redirectKeys are the two Apps' keys, one pair for the test binary, since making a 2048-bit key
// costs more than a scenario that uses it. Ada's is the key Cloud KMS holds for her key version;
// Grace's is the one her stored value holds. Neither is ever printed.
var redirectKeys = sync.OnceValue(func() map[string]*rsa.PrivateKey {
	keys := map[string]*rsa.PrivateKey{}
	for _, name := range []string{redirectAda, redirectGrace} {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		keys[name] = key
	}
	return keys
})

// redirectApps are the two Apps as their trusted sources say them: the App id each stored value
// names, and the public half of the key that signs for it. Nothing here is read from a row.
func redirectApps() map[string]struct {
	appID string
	key   *rsa.PublicKey
} {
	keys := redirectKeys()
	return map[string]struct {
		appID string
		key   *rsa.PublicKey
	}{
		redirectAda:   {redirectAdaAppID, &keys[redirectAda].PublicKey},
		redirectGrace: {redirectGraceAppID, &keys[redirectGrace].PublicKey},
	}
}

// redirectSecrets are the two stored secrets. Ada's github-app-kms value holds her App id and her
// key version and no key; Grace's github-app value holds her App id and her key.
func redirectSecrets() []memory.Secret {
	ada := policytest.TypeSecret(redirectAda, redirectAdaOwner, policy.TierAgent, policy.TypeGitHubAppKMS,
		mustJSON(map[string]string{"app_id": redirectAdaAppID, "kms_key_version": redirectAdaKeyVersion}))
	grace := policytest.TypeSecret(redirectGrace, redirectGraceOwner, policy.TierAgent, policy.TypeGitHubApp,
		redirectGraceValue(redirectKeys()[redirectGrace]))
	secrets := []memory.Secret{policytest.Proxied(ada, "github"), policytest.Proxied(grace, "github")}
	for _, secret := range secrets {
		secret.Tags[policy.TagGitHubOwners] = standAccount
	}
	return secrets
}

// redirectGraceValue is the stored value of Grace's App with key as its private key.
func redirectGraceValue(key *rsa.PrivateKey) string {
	encoded := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return mustJSON(map[string]string{"app_id": redirectGraceAppID, "private_key": string(encoded)})
}

func mustJSON(fields map[string]string) string {
	encoded, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

// redirectProfile is an installations-valued profile of credential: the form the proxy mints a
// token for at the request, so each request of a scenario carries a mint whose App token is read.
func redirectProfile(name, credential string) string {
	return `{"name": "` + name + `", "source": "` + credential + `", "github": {"value": "installations", ` +
		`"accounts": ["` + standAccount + `"], "permissions": {"contents": "read", "metadata": "read"}}}`
}

// redirectOptions is the deployment of this file: the two Apps, their two owners, a profile of
// each, and the caller dispatch bound to Ada's App for App operations.
func redirectOptions() policyRigOptions {
	keys := map[string]*rsa.PublicKey{}
	for _, app := range redirectApps() {
		keys[app.appID] = app.key
	}
	return policyRigOptions{
		noApps:  true,
		secrets: redirectSecrets(),
		owners:  map[string]string{redirectAda: redirectAdaOwner, redirectGrace: redirectGraceOwner},
		profiles: []string{
			redirectProfile(redirectAdaRead, redirectAda),
			redirectProfile(redirectGraceRead, redirectGrace),
		},
		appOperations:   map[string]config.AppOperationBinding{appOperationsCaller: {Source: redirectAda, AppID: redirectAdaAppID}},
		appRepositories: map[string][]string{appOperationsAccount: {widgets}},
		kms:             kmsStandIn{redirectAdaKeyVersion: redirectKeys()[redirectAda]},
		kmsKeyVersions:  map[string]string{redirectAda: redirectAdaKeyVersion},
		appKeys:         keys,
	}
}

// redirectMark is where the stand-in services and the store's value reads stood at one moment.
type redirectMark struct {
	stand standMark
	reads int
}

func (r *policyRig) redirectMark() redirectMark {
	return redirectMark{stand: r.mark(), reads: r.reads.count()}
}

// signedApp is one App JSON Web Token a stand-in service received: whose key verifies it and the
// App its iss names. Nothing here holds the token.
type signedApp struct {
	credential, appID, method, path string
}

// appTokensSince is every App JSON Web Token the stand-in services received after from, read from
// the requests they recorded and verified against each App's public key. A bearer neither key
// verifies, an installation token, carries no identity of its own and is left out.
func (r *policyRig) appTokensSince(from standMark) []signedApp {
	var seen []proxyrulestest.Request
	seen = append(seen, r.api.Requests()[from.api:]...)
	seen = append(seen, r.git.Requests()[from.git:]...)
	seen = append(seen, r.mint.Requests()[from.mint:]...)
	var signed []signedApp
	for _, request := range seen {
		token, bearer := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer ")
		if !bearer {
			continue
		}
		for credential, app := range redirectApps() {
			if issuer, _, err := proxyrulestest.AppJWTClaims(app.key, strings.TrimSpace(token)); err == nil {
				signed = append(signed, signedApp{credential: credential, appID: issuer, method: request.Method, path: request.Path})
			}
		}
	}
	return signed
}

// requireSignedOnlyBy requires that every App token the services received after from is signed
// by credential's own key as its own App, and that there was one: a step that signed nothing says
// nothing about whose App signs.
func (r *policyRig) requireSignedOnlyBy(t *testing.T, what string, from redirectMark, credential string) {
	t.Helper()
	want := redirectApps()[credential].appID
	signed := r.appTokensSince(from.stand)
	if len(signed) == 0 {
		t.Fatalf("%s: no App token reached GitHub; want %s's key to sign as App %s", what, credential, want)
	}
	for _, token := range signed {
		if token.credential != credential || token.appID != want {
			t.Fatalf("%s: %s %s carried an App token signed by %s's key as App %s; want %s's key as App %s",
				what, token.method, token.path, token.credential, token.appID, credential, want)
		}
	}
}

// requireReadOnlyAt requires that every value the broker read after from was read at source, and
// that there was one: the read is what a redirect makes before it signs (valueReads).
func (r *policyRig) requireReadOnlyAt(t *testing.T, what string, from redirectMark, source string) {
	t.Helper()
	read := r.reads.since(from.reads)
	if len(read) == 0 {
		t.Fatalf("%s: the broker read no value; want it to read %s's own secret", what, source)
	}
	for _, at := range read {
		if at != source {
			t.Fatalf("%s: the broker read a value at %s; want every read at %s", what, at, source)
		}
	}
}

// requireServedFrom requires that the live set serves credential from its own stored secret, as
// the store's listing of that name says it: the source every release of it reads and the
// App-operations route signs by (policy.Set.CredentialSource).
func (r *policyRig) requireServedFrom(t *testing.T, what, credential, secretType, source string) {
	t.Helper()
	gotType, gotSource, served := r.Policy.Get().CredentialSource(credential)
	if !served || gotType != secretType || gotSource != source {
		t.Fatalf("%s: the set serves %s as a %q at %q (served: %t); want a %q at %q, its own stored secret",
			what, credential, gotType, gotSource, served, secretType, source)
	}
}

// standCallSince is the stand's first call of method and path after from.
func (r *policyRig) standCallSince(from standMark, method, path string) (proxyrulestest.GitHubCall, bool) {
	for _, call := range r.Stand.Calls()[from.calls:] {
		if call.Method == method && call.Path == path {
			return call, true
		}
	}
	return proxyrulestest.GitHubCall{}, false
}

// adaWorks is the whole of what Ada's App does, as one step: her new grant releases, a request
// under it reaches the stand under a token her own App minted, and an App operation bound to her
// App reaches GitHub. Every App token the step sent must be her App's, signed by her key, and
// every value it read must be read at her own secret, source.
func (r *policyRig) adaWorks(t *testing.T, what string, s session, source string) {
	t.Helper()
	from := r.redirectMark()
	_, password, held, _ := r.under(t, s, redirectAdaRead)
	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	if call, seen := r.standCallSince(from.stand, http.MethodGet, readWidgets); status != http.StatusOK || !seen || !call.Minted {
		t.Fatalf("%s: the read of %s under %s answered %d (code %q) and reached GitHub under a minted token: %t; want it served",
			what, widgets, redirectAdaRead, status, cipherCode(body), seen && call.Minted)
	}
	r.requireSignedOnlyBy(t, what+": the grant's read", from, redirectAda)
	r.requireReadOnlyAt(t, what+": the grant's read", from, source)

	from = r.redirectMark()
	status, body = r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	if _, seen := r.standCallSince(from.stand, http.MethodGet, installationPath(widgets)); !seen || cipherCode(body) != "" {
		t.Fatalf("%s: the App operation on %s answered %d (code %q) and reached GitHub: %t; want it sent as the bound App",
			what, widgets, status, cipherCode(body), seen)
	}
	r.requireSignedOnlyBy(t, what+": the App operation", from, redirectAda)
	r.requireReadOnlyAt(t, what+": the App operation", from, source)
}

// graceWorks is Grace's own App under her own grant: the control that the reading above sees her
// key when her key signs, and the part of the deployment a row of Ada's must leave alone.
func (r *policyRig) graceWorks(t *testing.T, what string, source string) {
	t.Helper()
	from := r.redirectMark()
	_, password, held, _ := r.under(t, r.enrol(t, redirectGraceOwner), redirectGraceRead)
	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	if call, seen := r.standCallSince(from.stand, http.MethodGet, readWidgets); status != http.StatusOK || !seen || !call.Minted {
		t.Fatalf("%s: the read of %s under %s answered %d (code %q); want Grace's own App to serve it", what, widgets, redirectGraceRead, status, cipherCode(body))
	}
	r.requireSignedOnlyBy(t, what, from, redirectGrace)
	r.requireReadOnlyAt(t, what, from, source)
}

// redirectRows are the live credential rows of the two Apps as the head exports them.
func (r *policyRig) redirectRows(t *testing.T) (ada, grace policyrev.CredentialRow) {
	t.Helper()
	rows, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the head: %v", err)
	}
	found := 0
	for _, row := range rows.Credentials {
		switch row.Name {
		case redirectAda:
			ada, found = row, found+1
		case redirectGrace:
			grace, found = row, found+1
		}
	}
	if found != 2 || ada.StoreID == "" || ada.StoreID == grace.StoreID {
		t.Fatalf("the head holds %d of the two rows, at the addresses %q and %q; want both, each at its own address", found, ada.StoreID, grace.StoreID)
	}
	if ada.Attributes.Legacy[policy.TagType] != policy.TypeGitHubAppKMS || grace.Attributes.Legacy[policy.TagType] != policy.TypeGitHubApp {
		t.Fatalf("the rows hold the types %q and %q; want the two GitHub App types, the pair a redirect needs",
			ada.Attributes.Legacy[policy.TagType], grace.Attributes.Legacy[policy.TagType])
	}
	return ada, grace
}

// redirectForms are the three rows of Ada's that would have Cipher sign with Grace's key, by name:
// Grace's address, the other GitHub App type, and both, each with the fields it writes. The type
// of a GitHub App is its row's type tag; the kind of both types is github-app, as the conversion
// writes it (policywrite's rowKind). Only the last reaches Grace's key on a load that trusts the
// row's address; the first two are refused or ignored all the same, since neither is Ada's to
// write.
var redirectForms = []string{"the other owner's address", "the other GitHub App type", "both"}

func redirectForm(name string, ada, grace policyrev.CredentialRow) (row policyrev.CredentialRow, fields []string) {
	row = ada
	row.Attributes.Legacy = maps.Clone(ada.Attributes.Legacy)
	switch name {
	case redirectForms[0]:
		row.StoreID, fields = grace.StoreID, []string{"store_id"}
	case redirectForms[1]:
		row.Attributes.Legacy[policy.TagType], fields = grace.Attributes.Legacy[policy.TagType], []string{policy.TagType}
	case redirectForms[2]:
		row.StoreID, row.Attributes.Legacy[policy.TagType] = grace.StoreID, grace.Attributes.Legacy[policy.TagType]
		fields = []string{"store_id", policy.TagType}
	default:
		panic("redirectForm: no form " + name)
	}
	return row, fields
}

// changeAnswer is the broker's answer to a proposal through the API: the change it recorded, or
// the refusal with its detail, each problem and each item it names.
type changeAnswer struct {
	status int
	change policyfile.Change
	code   string
	detail string
	refuse []policywrite.Problem
	items  []string
}

// proposeOverAPI proposes file through POST /v1/policy/changes from the author's own logged-in
// machine, the entry a command and a script reach.
func (r *policyRig) proposeOverAPI(t *testing.T, author string, file policyfile.File) changeAnswer {
	t.Helper()
	status, body := r.machineOf(t, author).call(t, http.MethodPost, "/v1/policy/changes",
		policyfile.Submission{File: file, Via: "api"})
	answer := changeAnswer{status: status}
	if status == http.StatusCreated {
		answer.change = decode[policyfile.Change](t, body)
		return answer
	}
	refusal := decode[struct {
		Code     string                `json:"code"`
		Error    string                `json:"error"`
		Problems []policywrite.Problem `json:"problems"`
		Items    []string              `json:"items"`
	}](t, body)
	answer.code, answer.detail, answer.refuse, answer.items = refusal.Code, refusal.Error, refusal.Problems, refusal.Items
	return answer
}

// confirmOnThePage confirms change as its author does, in the browser on its own page.
func (r *policyRig) confirmOnThePage(t *testing.T, author string, change policyfile.Change) int {
	t.Helper()
	path := "/policy/changes/" + change.ID.String()
	browser := ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)
	signInToPolicyPage(t, browser, path, author)
	page := browser.Get(t, path)
	if page.Status != http.StatusOK {
		t.Fatalf("the change page answered %d, want 200", page.Status)
	}
	return browser.FromPage(t, path+"/confirm", url.Values{
		"token": {policyFormValue(t, page.Body, "token")}, "expires": {policyFormValue(t, page.Body, "expires")},
	}).Status
}

// recordedChanges is how many policy changes are recorded, of any state: a change refused in the
// validation is recorded as none.
func (r *policyRig) recordedChanges(t *testing.T) (changes, audit int) {
	t.Helper()
	if err := r.Store.Pool.QueryRow(testwait.Context(t),
		`select (select count(*) from policy_changes), (select count(*) from audit)`).Scan(&changes, &audit); err != nil {
		t.Fatalf("count the recorded policy changes and audit rows: %v", err)
	}
	return changes, audit
}

// TestARedirectIsRefusedThroughTheWritePath covers the write path: Ada, who owns her App and
// may write its row, cannot point it at Grace's stored secret. Each of the three edits is refused
// through the API as a fact of the store, naming each field it writes, with nothing recorded and
// nothing committed, and Ada's App goes on signing as her own after it. Where the broker takes the
// edit instead, the test goes on to the author's confirmation on the page and to what her App
// then signs as, so a build without the rule shows the redirect itself and not only its admission.
//
// The control is an edit of a field the store does not say, on the same row, through the same
// entry: the write path takes it, so the three refusals are of the redirect and not of every edit.
func TestARedirectIsRefusedThroughTheWritePath(t *testing.T) {
	t.Parallel()
	for _, form := range redirectForms {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			r := newPolicyRig(t, redirectOptions())
			ada, grace := r.redirectRows(t)
			row, fields := redirectForm(form, ada, grace)
			s := r.enrol(t, redirectAdaOwner)
			own := policytest.Source(redirectAda)
			r.adaWorks(t, "before the edit", s, own)
			r.graceWorks(t, "Grace's own App before the edit", policytest.Source(redirectGrace))

			revision, items := r.state(t)
			changes, audit := r.recordedChanges(t)
			from := r.redirectMark()
			answer := r.proposeOverAPI(t, redirectAdaOwner, policyfile.File{
				Format: policyfile.Format, Credentials: []policyrev.CredentialRow{row},
			})
			if answer.status == http.StatusCreated {
				t.Errorf("the edit writing %s was taken as the change %s; want it refused 400 %s", form, answer.change.ID, codePolicyInvalid)
				if status := r.confirmOnThePage(t, redirectAdaOwner, answer.change); status != http.StatusSeeOther {
					t.Fatalf("the author's confirmation of the edit writing %s on the page answered %d", form, status)
				}
				if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
					t.Fatalf("load the policy after the confirmed edit: %v", err)
				}
				r.adaWorks(t, "after the confirmed edit writing "+form, s, own)
				return
			}
			if answer.status != http.StatusBadRequest || answer.code != codePolicyInvalid {
				t.Fatalf("the edit writing %s answered %d %s; want 400 %s", form, answer.status, answer.code, codePolicyInvalid)
			}
			var named []string
			for _, problem := range answer.refuse {
				if problem.Reason != reasonCredentialStore || problem.Item != "credential "+redirectAda {
					t.Fatalf("the edit writing %s was refused with %+v; want each problem a %s of credential %s",
						form, problem, reasonCredentialStore, redirectAda)
				}
				for _, field := range fields {
					if strings.HasPrefix(problem.Detail, field+" ") && !slices.Contains(named, field) {
						named = append(named, field)
					}
				}
			}
			if len(named) != len(fields) {
				t.Fatalf("the edit writing %s was refused naming %v of the fields it writes, %v (problems %+v); want each named",
					form, named, fields, answer.refuse)
			}
			if now, nowItems := r.state(t); now != revision || nowItems != items {
				t.Fatalf("the refused edit left revision %d and %d applied items (were %d and %d); want neither moved", now, nowItems, revision, items)
			}
			if nowChanges, nowAudit := r.recordedChanges(t); nowChanges != changes || nowAudit != audit {
				t.Fatalf("the refused edit left %d recorded changes and %d audit rows (were %d and %d); it is refused before anything is recorded",
					nowChanges, nowAudit, changes, audit)
			}
			if signed := r.appTokensSince(from.stand); len(signed) != 0 {
				t.Fatalf("the refused edit sent %d App tokens to GitHub, the first %+v; a refusal in the validation signs nothing", len(signed), signed[0])
			}
			r.adaWorks(t, "after the refused edit", s, own)
		})
	}

	t.Run("the control, an edit of what the policy says", func(t *testing.T) {
		t.Parallel()
		r := newPolicyRig(t, redirectOptions())
		ada, _ := r.redirectRows(t)
		revision, _ := r.state(t)
		row := ada
		row.Attributes.Accounts = append(slices.Clone(ada.Attributes.Accounts), "acme-two")
		answer := r.proposeOverAPI(t, redirectAdaOwner, policyfile.File{
			Format: policyfile.Format, Credentials: []policyrev.CredentialRow{row},
		})
		if answer.status != http.StatusCreated {
			t.Fatalf("an edit of the row's accounts answered %d %s %+v; want it taken, the entry the three refusals went through", answer.status, answer.code, answer.refuse)
		}
		if status := r.confirmOnThePage(t, redirectAdaOwner, answer.change); status != http.StatusSeeOther {
			t.Fatalf("the author's confirmation of the accounts edit answered %d, want 303", status)
		}
		if now, _ := r.state(t); now != revision+1 {
			t.Fatalf("the accounts edit left the head at revision %d, want %d", now, revision+1)
		}
	})
}

// TestAStoredRedirectNeverSignsAsTheOtherOwner covers the load: each of the three rows is already
// stored, and loaded by a new process over the
// same database. Ada's App is still served from Ada's own secret and signs as her App, no value is
// read at Grace's address, nothing is signed with Grace's key in Ada's name, and Grace's own grant
// goes on working.
//
// Its control is e2e/testdata/mutants/e2e-credential-location-from-row.patch, a load that trusts
// the row's address, which names this test in its `# must fail:` line.
func TestAStoredRedirectNeverSignsAsTheOtherOwner(t *testing.T) {
	t.Parallel()
	for _, form := range redirectForms {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			first := newPolicyRig(t, redirectOptions())
			ada, grace := first.redirectRows(t)
			row, _ := redirectForm(form, ada, grace)
			// Ada's App first, so a build that serves nobody cannot read as this protection.
			first.adaWorks(t, "before the row was written", first.enrol(t, redirectAdaOwner), policytest.Source(redirectAda))
			written, err := json.Marshal(row.Attributes)
			if err != nil {
				t.Fatal(err)
			}
			tag, err := first.Store.Pool.Exec(testwait.Context(t),
				`update cedar_credentials set store_id = $2, attributes = $3::jsonb where name = $1 and removed_revision is null`,
				redirectAda, row.StoreID, string(written))
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("write the stored row of %s: %v (%d rows)", redirectAda, err, tag.RowsAffected())
			}

			options := redirectOptions()
			options.store = first.Store
			r := newPolicyRig(t, options)
			// What went on the wire first, so a build that reads the row shows whose key signed.
			r.adaWorks(t, "the new process over the row written with "+form, r.enrol(t, redirectAdaOwner), policytest.Source(redirectAda))
			r.requireServedFrom(t, "the new process over the row written with "+form,
				redirectAda, policy.TypeGitHubAppKMS, policytest.Source(redirectAda))
			r.graceWorks(t, "Grace's own App beside the row written with "+form, policytest.Source(redirectGrace))
		})
	}
}

// TestARedirectedRowFollowsItsOwnNameAcrossAStoreMove is the control for a real move: the store is
// kept under another prefix, where every credential's address is another string, and Ada's row
// still records the first prefix's. The load follows the listing of her own name, so her App goes
// on working from its new place, from which a row's address may never be told apart by reading
// the row (cmd/cipherd's TestSecondPrefixCarriesGrantsAcrossAStoreMove makes the same move between
// two broker processes). The new prefix is a new configuration, so the process that reads it is
// at the next profiles generation.
func TestARedirectedRowFollowsItsOwnNameAcrossAStoreMove(t *testing.T) {
	t.Parallel()
	const moved = "example/moved-secrets/"
	first := newPolicyRig(t, redirectOptions())
	first.adaWorks(t, "before the move", first.enrol(t, redirectAdaOwner), policytest.Source(redirectAda))
	recorded, _ := first.redirectRows(t)

	options := redirectOptions()
	options.store, options.prefix = first.Store, moved
	options.profilesFile = policytest.NextGeneration(t, first.Policy, policytest.KindsFileOf(policyKinds, options.profiles...))
	options.secrets = nil
	for _, secret := range redirectSecrets() {
		secret.Name = moved + strings.TrimPrefix(secret.Name, policytest.Prefix)
		options.secrets = append(options.secrets, secret)
	}
	r := newPolicyRig(t, options)
	adaSource, graceSource := movedSource(t, moved, redirectAda), movedSource(t, moved, redirectGrace)
	if adaSource == recorded.StoreID {
		t.Fatalf("Ada's row records %q, the address under the new prefix; the move must leave the row behind it", recorded.StoreID)
	}
	r.adaWorks(t, "after the move", r.enrol(t, redirectAdaOwner), adaSource)
	r.requireServedFrom(t, "after the move", redirectAda, policy.TypeGitHubAppKMS, adaSource)
	r.graceWorks(t, "Grace's own App after the move", graceSource)
}

// movedSource is the address the memory store keeps name at under prefix.
func movedSource(t *testing.T, prefix, name string) string {
	t.Helper()
	slug, err := policy.NameToSlug(name)
	if err != nil {
		t.Fatalf("%s names no secret: %v", name, err)
	}
	return memory.Source(prefix + slug)
}

// TestAReplacedKeyNobodyReadIsUsedOnceThePolicyMoves: the private key of an App is replaced in the secret
// store, outside Cipher, and nothing lists or rereads it. The proxy goes on with the token it holds, which the
// old key was used for. Then the policy changes in a way that leaves the grant alone. The next call reads the
// App's value again: the token is asked for with a JSON Web Token the new key signed, it is another token than
// before, and the call carries it. Nothing is signed with the old key.
//
// The profile's value is a bare installation token, the one form whose token Cipher holds for every release of
// one scope.
//
// Its control is the source mutant e2e-scope-token-outlives-its-key.
func TestAReplacedKeyNobodyReadIsUsedOnceThePolicyMoves(t *testing.T) {
	t.Parallel()
	const profile = "GRACE_READ_TOKEN"
	ctx := testwait.Context(t)
	replacement, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("make the App's next key: %v", err)
	}
	options := redirectOptions()
	options.profiles = append(options.profiles, `{"name": "`+profile+`", "source": "`+redirectGrace+`", "github": {"value": "token", `+
		`"accounts": ["`+standAccount+`"], "permissions": {"contents": "read", "metadata": "read"}}}`)
	r := newPolicyRig(t, options)
	from := r.redirectMark()
	grant := r.hold(t, r.enrol(t, redirectGraceOwner), profile)
	client := r.client(grant.password)
	t.Cleanup(client.CloseIdleConnections)
	// call is one read under the grant, which must be carried once under a token Cipher minted: that
	// token's digest.
	call := func(what string) string {
		t.Helper()
		sent := len(r.Stand.Calls())
		got := readHeld(ctx, client, grant.placeholder, readWidgets)
		reached := r.requestsSince(t, sent)
		if got.err != nil || got.status != http.StatusOK || len(reached) != 1 || !reached[0].Minted {
			t.Fatalf("%s = %+v and reached GitHub as %+v; want 200 from one call under a minted token", what, got, reached)
		}
		return reached[0].TokenSHA256
	}
	// stored is the version the secret store has of the App's value now.
	stored := func() string {
		t.Helper()
		listing, err := r.Secrets.Describe(ctx, policytest.ID(redirectGrace), secretstore.ReadOptions{})
		if err != nil || listing.Version == "" {
			t.Fatalf("the secret store describes %s at the version %q, %v; want one", redirectGrace, listing.Version, err)
		}
		return listing.Version
	}

	first := call("the first call")
	r.requireSignedOnlyBy(t, "the first call", from, redirectGrace)

	listed, before := r.Policy.Get().ValueVersion(profile), stored()
	secret, held := r.Secrets.Get(policytest.ID(redirectGrace))
	if !held || listed == "" {
		t.Fatalf("the store holds %s: %t, and the policy lists its value at the version %q; want both", redirectGrace, held, listed)
	}
	secret.Value = redirectGraceValue(replacement)
	r.Secrets.Put(secret)
	if now := stored(); now == before {
		t.Fatalf("the store describes %s at the version %q before and after its key was replaced; want it moved", redirectGrace, now)
	}
	from = r.redirectMark()
	if token := call("a call after the key was replaced"); token != first {
		t.Fatal("a call after the key was replaced carried another token than the first; want the one the proxy holds")
	}
	if now := r.redirectMark(); now.reads != from.reads || now.stand.mint != from.stand.mint {
		t.Fatalf("a call after the key was replaced read the values at %v and sent the minter's GitHub %d requests; want none of either",
			r.reads.since(from.reads), now.stand.mint-from.stand.mint)
	}
	if now := r.Policy.Get().ValueVersion(profile); now != listed {
		t.Fatalf("the policy lists the value at the version %q and listed it at %q before the key was replaced; this test rests on a replacement nobody read", now, listed)
	}

	committed := r.addPolicies(t, policyfile.Policy{ID: "ada/not-on-widgets",
		Text: `forbid (principal, action == Action::"use", resource == Profile::"` + redirectAdaRead + `") when { ` + targetIsWidgets + ` };`})
	if published := r.Policy.Get().Head.Revision; published >= committed {
		t.Fatalf("the process publishes revision %d and the change is %d; this test rests on a change it was not told of", published, committed)
	}
	from = r.redirectMark()
	if token := call("the call after the policy moved"); token == first {
		t.Fatal("the call after the policy moved carried the token of the replaced key; want a token that is not that one")
	}
	if signed := r.appTokensSince(from.stand); len(signed) != 0 {
		t.Fatalf("after the policy moved GitHub received %+v, signed by a key from before the replacement; want none", signed)
	}
	asked := 0
	for _, request := range r.mint.Requests()[from.stand.mint:] {
		token, _ := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer ")
		if strings.Count(token, ".") != 2 {
			continue // an installation token, which no key signs
		}
		if issuer, _, err := proxyrulestest.AppJWTClaims(&replacement.PublicKey, strings.TrimSpace(token)); err != nil || issuer != redirectGraceAppID {
			t.Fatalf("%s %s after the policy moved carries no App token of App %s signed by the replacement key: App %q, %v",
				request.Method, request.Path, redirectGraceAppID, issuer, err)
		}
		if request.Method == http.MethodPost && strings.HasSuffix(request.Path, "/access_tokens") {
			asked++
		}
	}
	if asked != 1 {
		t.Fatalf("the call after the policy moved asked GitHub for %d tokens; want one", asked)
	}
	r.requireReadOnlyAt(t, "the call after the policy moved", from, policytest.Source(redirectGrace))
}

// valueReads is the secret store as a release and the App-operations route read it, recording every
// source a value was read at: the read a redirect makes before it signs. stall, where a test set it
// (stallAt), runs before each read of its source: that read answers its error, and goes on where it has none.
type valueReads struct {
	Reader secretstore.Reader

	mu      sync.Mutex
	seen    []string
	stalled string
	stall   func(ctx context.Context) error
}

func (v *valueReads) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	v.mu.Lock()
	v.seen = append(v.seen, source)
	var stall func(ctx context.Context) error
	if source == v.stalled {
		stall = v.stall
	}
	v.mu.Unlock()
	if stall != nil {
		if err := stall(ctx); err != nil {
			return "", err
		}
	}
	return v.Reader.Read(ctx, source, opts)
}

// stallAt has stall run before every later read of source.
func (v *valueReads) stallAt(source string, stall func(ctx context.Context) error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.stalled, v.stall = source, stall
}

func (v *valueReads) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.seen)
}

// since is every source a value was read at after the first n reads, in order.
func (v *valueReads) since(n int) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.seen[n:])
}

// kmsStandIn is Cloud KMS as this file holds it: one key for each key version, which signs in this
// process. A version it holds no key of signs nothing, as a key version the deployment cannot use.
type kmsStandIn map[string]*rsa.PrivateKey

func (k kmsStandIn) Signer(version string) githubappjwt.Signer {
	return kmsStandInSigner{key: k[version]}
}

func (k kmsStandIn) Fingerprint(_ context.Context, version string) (string, error) {
	key, held := k[version]
	if !held {
		return "", fmt.Errorf("the stand-in holds no key version %s", version)
	}
	sum := sha256.Sum256(x509.MarshalPKCS1PublicKey(&key.PublicKey))
	return fmt.Sprintf("%x", sum), nil
}

type kmsStandInSigner struct{ key *rsa.PrivateKey }

func (s kmsStandInSigner) SignRS256(_ context.Context, digest [32]byte) ([]byte, error) {
	if s.key == nil {
		return nil, errors.New("the stand-in holds no key of that version")
	}
	return rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, digest[:])
}

// answerAppByKey answers GET /app as GitHub does for an App JSON Web Token: 200 with the id of the
// App whose key verifies it and which its iss names, and 401 for a token no key of keys verifies
// as the App it names. The stand verifies one key and answers no id (GitHubOptions.AppKey), and a
// KMS App's first signature is checked against the id GitHub answers (secrets' checkApp).
func answerAppByKey(next proxyrulestest.Answer, keys map[string]*rsa.PublicKey) proxyrulestest.Answer {
	return func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if seen.Path != "/app" || seen.Method != http.MethodGet {
			return next(w, r, seen)
		}
		token, _ := strings.CutPrefix(seen.Header.Get("Authorization"), "Bearer ")
		for appID, key := range keys {
			issuer, signedFor, err := proxyrulestest.AppJWTClaims(key, strings.TrimSpace(token))
			id, idErr := strconv.ParseInt(appID, 10, 64)
			if err != nil || idErr != nil || issuer != appID || signedFor <= 0 {
				continue
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]int64{"id": id})
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return true
	}
}
