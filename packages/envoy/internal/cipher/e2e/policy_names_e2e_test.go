package e2e

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

// policyWrites is what a proposal, or the change it becomes, writes of the policy. rows counts each
// credential, profile and policy row once when it is added and once more when it is closed.
type policyWrites struct{ changes, revisions, audits, rows int }

func (r *policyRig) writes(t *testing.T) policyWrites {
	t.Helper()
	return policyWritesIn(t, r.Store)
}

func policyWritesIn(t *testing.T, st *store.Store) policyWrites {
	t.Helper()
	var held policyWrites
	if err := st.Pool.QueryRow(testwait.Context(t), `select (select count(*) from policy_changes),
		(select count(*) from policy_revisions), (select count(*) from audit where kind like 'policy%'),
		(select count(*) + count(removed_revision) from cedar_credentials) +
		(select count(*) + count(removed_revision) from cedar_profiles) +
		(select count(*) + count(removed_revision) from cedar_policies)`).
		Scan(&held.changes, &held.revisions, &held.audits, &held.rows); err != nil {
		t.Fatalf("count what the policy holds: %v", err)
	}
	return held
}

// personMachine is a person's own machine, logged in to Cipher, whose key signs the policy commands.
type personMachine struct {
	client     *ciphertest.Client
	key        *ecdsa.PrivateKey
	credential string
}

// machineOf logs a machine of person in as `agent-secrets login` does, its approval included: Cipher
// takes a policy command from no machine whose login has no record.
func (r *policyRig) machineOf(t *testing.T, person string) personMachine {
	t.Helper()
	client := ciphertest.NewClient(t, r.URL, strings.TrimPrefix(r.URL, "http://"))
	client.UIToken, client.DPoP = r.uiToken, cipherclient.NewDPoPTransport
	key := ciphertest.NewSigningKey(t)
	login := client.DeviceLogin(t, key, person, "policy-box")
	return personMachine{client: client, key: key, credential: client.ApproveMachineLogin(t, person, login.UserCode)}
}

func (m personMachine) call(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return m.client.Launcher(t, m.key, m.credential, method, path, body)
}

// propose sends file as `agent-secrets policy propose` sends it.
func (m personMachine) propose(t *testing.T, file policyfile.File) (int, []byte) {
	t.Helper()
	return m.call(t, http.MethodPost, "/v1/policy/changes", policyfile.Submission{File: file, Via: "command"})
}

// proposed is the pending change a proposal the broker takes becomes.
func (m personMachine) proposed(t *testing.T, file policyfile.File) policyfile.Change {
	t.Helper()
	status, body := m.propose(t, file)
	if status != http.StatusCreated {
		t.Fatalf("the proposal = %d %s; want 201", status, body)
	}
	return decode[policyfile.Change](t, body)
}

// TestAPolicyFileOfAWrongNameWritesNothing sends each wrong name of a policy file over HTTP, to the
// launcher API and as the page's upload: one misspelled, one in another case and one written twice,
// among the file's own names and inside a profile, a policy, a credential and the removals. Each is
// refused 400 by its path before anything is written: no pending change, no revision, no row and no
// audit row. The control is the same file spelled right, which each entry records as one pending
// change.
func TestAPolicyFileOfAWrongNameWritesNothing(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})

	owner := r.machineOf(t, policyOwner)
	browser := ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)
	signInToPolicyPage(t, browser, "/policy/new", policyOwner)
	form := browser.Get(t, "/policy/new")
	if form.Status != http.StatusOK {
		t.Fatalf("the page's form for a policy file answered %d: %s", form.Status, form.Body)
	}
	token, expires := policyFormValue(t, form.Body, "token"), policyFormValue(t, form.Body, "expires")

	text, err := json.Marshal(noteOnWidgets)
	if err != nil {
		t.Fatal(err)
	}
	right := `"profiles":[{"name":"WIDGETS_NAMES","credential":"` + appA + `","proxy_kind":"github","github":{"accounts":["` + standAccount +
		`"],"repositories":["` + widgets + `"],"permissions":{"contents":"read","metadata":"read"}}}],` +
		`"policies":[{"id":"widgets/names","text":` + string(text) + `}]}`

	for _, entry := range []struct {
		name     string
		accepted int
		send     func(members string) (status int, answer string)
	}{
		{"the launcher API", http.StatusCreated, func(members string) (int, string) {
			status, body := owner.call(t, http.MethodPost, "/v1/policy/changes",
				json.RawMessage(`{"format":"cipher-policy/1","via":"api",`+members))
			var refusal struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(body, &refusal); err != nil {
				t.Fatalf("the API answered %d with no JSON: %s", status, body)
			}
			return status, refusal.Error
		}},
		{"the page", http.StatusSeeOther, func(members string) (int, string) {
			return uploadPolicyFile(t, r.URL, browser.Cookie(t, pageSessionCookie), token, expires, `{"format":"cipher-policy/1",`+members)
		}},
	} {
		before := r.writes(t)
		for _, name := range []struct{ right, wrong, want string }{
			{`"repositories"`, `"repository"`, `unknown field "repository" in github`},
			{`"repositories"`, `"Repositories"`, `unknown field "Repositories" in github`},
			{`"repositories"`, `"repositories":[],"repositories"`, `field "repositories" is written twice in profiles.0.github`},
			{`"policies"`, `"Policies"`, `unknown field "Policies"`},
			{`"policies"`, `"policies":[],"policies"`, `field "policies" is written twice`},
			{`"text"`, `"Text"`, `unknown field "Text" in policies.0`},
			{`"profiles"`, `"credentials":[{"name":"OTHER_APP","Store_id":"stores/other"}],"profiles"`, `unknown field "Store_id" in credentials.0`},
			{`"profiles"`, `"remove":{"policies":[],"policies":["widgets/old"]},"profiles"`, `field "policies" is written twice in remove`},
		} {
			wrong := strings.Replace(right, name.right, name.wrong, 1)
			if wrong == right {
				t.Fatalf("the file does not hold %s", name.right)
			}
			if status, answer := entry.send(wrong); status != http.StatusBadRequest || !strings.Contains(answer, name.want) {
				t.Errorf("%s answered a file with %s %d %q; want 400 saying %s", entry.name, name.wrong, status, answer, name.want)
			}
			if now := r.writes(t); now != before {
				t.Fatalf("%s took a file with %s and left %+v; want nothing written, %+v", entry.name, name.wrong, now, before)
			}
		}
		if status, answer := entry.send(right); status != entry.accepted {
			t.Fatalf("%s answered the file spelled right %d %q; want %d", entry.name, status, answer, entry.accepted)
		}
		before.changes++
		if now := r.writes(t); now != before {
			t.Fatalf("%s took the file spelled right and left %+v; want one pending change more and nothing else, %+v", entry.name, now, before)
		}
	}
}

// uploadPolicyFile sends file as the page's own form does, from the page's origin and as the browser
// that holds cookie, and answers the status and the page's words, their HTML escapes read.
func uploadPolicyFile(t *testing.T, broker, cookie, token, expires, file string) (status int, answer string) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range map[string]string{"token": token, "expires": expires} {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	part, err := form.CreateFormFile("file", "policy.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, file); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, broker+"/policy/changes", &body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", form.FormDataContentType())
	request.Header.Set("Origin", broker)
	request.AddCookie(&http.Cookie{Name: pageSessionCookie, Value: cookie})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("upload the policy file: %v", err)
	}
	defer response.Body.Close()
	page, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the page's answer: %v", err)
	}
	return response.StatusCode, html.UnescapeString(string(page))
}
