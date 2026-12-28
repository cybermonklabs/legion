package approval

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	policyAuthor     = "ada@example.com"
	policyOwner      = "grace@example.com"
	policyOther      = "lin@example.com"
	policyTestOrigin = "https://cipher.example.com"
)

type policyPageService struct {
	change                        policyfile.Change
	proposed, confirmed, approved int
	via, author, hash             string
	file                          policyfile.File
	browser                       store.BrowserSessionRef
}

func (f *policyPageService) Propose(_ context.Context, author, via string, file policyfile.File) (policyfile.Change, error) {
	f.proposed++
	f.author, f.via, f.file = author, via, file
	return f.change, nil
}

func (f *policyPageService) View(_ context.Context, id uuid.UUID, viewer string) (policyfile.Change, error) {
	if id != f.change.ID || (viewer != policyAuthor && viewer != policyOwner) {
		return policyfile.Change{}, pgx.ErrNoRows
	}
	return f.change, nil
}

func (f *policyPageService) Confirm(ctx context.Context, _ uuid.UUID, author, hash string) (policyrev.Head, error) {
	f.confirmed++
	f.author, f.hash = author, hash
	f.browser, _ = PolicyBrowserSession(ctx)
	return policyrev.Head{}, nil
}

func (f *policyPageService) Approve(ctx context.Context, _ uuid.UUID, owner, hash string) error {
	f.approved++
	f.author, f.hash = owner, hash
	f.browser, _ = PolicyBrowserSession(ctx)
	return nil
}

func policyPageFixture() (*Page, *policyPageService) {
	f := &policyPageService{change: policyfile.Change{
		ID:    uuid.MustParse("ba07b778-de62-4bbe-849f-d97d9573a1e9"),
		State: "pending", Author: policyAuthor, Via: "command", BaseRevision: 12, CurrentRevision: 12,
		File:       policyfile.File{Format: policyfile.Format, Policies: []policyfile.Policy{{ID: "widgets/read", Text: "permit(principal, action, resource);"}}},
		ReportHash: "a357af1", Report: []byte(`{"base_revision":"12","counts":{"request_decision_replay":{"state":"complete","dropped":0,"since":"2026-12-20T09:30:00Z"},"grants":9},"entries":[{"repository":"acme/widgets","before":"github.tools","after":"none"}]}`),
		OwnersWaiting: []string{policyOwner}, Approvals: []policyfile.Approval{{Owner: "group:owners@example.com", Approver: "pat@example.com"}},
	}}
	return &Page{cfg: Config{PolicyChanges: f}, origin: policyTestOrigin}, f
}

func policyBrowser(login string) Session {
	return Session{Login: login, secret: bytes.Repeat([]byte(login[:1]), 32)}
}

func policyRequest(method, path string, changeID uuid.UUID, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, path, body)
	r.SetPathValue("id", changeID.String())
	if method == http.MethodPost {
		r.Header.Set("Origin", policyTestOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return r
}

func TestPolicyPageShowsExactChangeAndMovedRevision(t *testing.T) {
	p, f := policyPageFixture()
	f.change.CurrentRevision = 15
	w := httptest.NewRecorder()
	p.ServePolicyChange(w, policyRequest("GET", "/policy/changes/"+f.change.ID.String(), f.change.ID, nil), policyBrowser(policyAuthor))
	for _, want := range []string{policyAuthor, "command", "Base revision", "12", "Current revision", "15", "stale: propose again", "widgets/read", "permit(principal, action, resource);", "acme/widgets", policyOwner, "pat@example.com", "group:owners@example.com"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("page does not show %q: %s", want, w.Body.String())
		}
	}
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `/confirm"`) {
		t.Fatalf("stale proposal: status %d, body %s", w.Code, w.Body.String())
	}
}

// A dry run whose window dropped request decisions cannot show every case the change alters. The
// reader has to be told that before they confirm, so the warning is what this pins, and the one
// sentence this test fixes; the rest of the page's wording is not asserted.
func TestPolicyPageWarnsWhenTheDryRunMissedRequestDecisions(t *testing.T) {
	report := func(state string, dropped int) []byte {
		return []byte(`{"counts":{"request_decision_replay":{"state":"` + state + `","dropped":` +
			strconv.Itoa(dropped) + `,"since":"2026-12-20T09:30:00Z"},"grants":0},"entries":[]}`)
	}
	// This test fixes these words: they are the warning a reader needs, not incidental wording.
	const warning = "Cipher dropped request decisions since 2026-12-20 09:30:00Z, so this report may miss cases"
	page := func(t *testing.T, r []byte) string {
		t.Helper()
		p, f := policyPageFixture()
		f.change.Report = r
		w := httptest.NewRecorder()
		p.ServePolicyChange(w, policyRequest("GET", "/policy/changes/"+f.change.ID.String(), f.change.ID, nil), policyBrowser(policyAuthor))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if got := page(t, report("UNKNOWN", 3)); !strings.Contains(got, warning) {
		t.Errorf("a window that dropped 3 records does not warn the reader: %s", got)
	}
	// The control: a clean window must not warn, so the warning follows the report's own state
	// rather than appearing on every page. Without this a page that always warned would pass.
	if got := page(t, report("complete", 0)); strings.Contains(got, warning) {
		t.Errorf("a clean window warns of dropped records anyway: %s", got)
	}
	// A report that carries no replay at all must not warn either, since nothing says it is
	// incomplete.
	if got := page(t, []byte(`{"counts":{"grants":0},"entries":[]}`)); strings.Contains(got, warning) {
		t.Errorf("a report with no replay state warns of dropped records: %s", got)
	}
}

func TestPolicyDecisionsBindTheSignedInPersonAndReport(t *testing.T) {
	for _, tc := range []struct {
		name, render, post, action string
		moved                      bool
		want                       int
	}{
		{"author confirms", policyAuthor, policyAuthor, "confirm", false, http.StatusSeeOther},
		{"owner approves", policyOwner, policyOwner, "approve", false, http.StatusSeeOther},
		{"non-author cannot confirm", policyAuthor, policyOwner, "confirm", false, http.StatusForbidden},
		{"approval token cannot confirm", policyOwner, policyOwner, "confirm", false, http.StatusForbidden},
		{"old report cannot confirm", policyAuthor, policyAuthor, "confirm", true, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, f := policyPageFixture()
			if tc.render == policyAuthor {
				f.change.OwnersWaiting = nil
			}
			id := f.change.ID
			path := "/policy/changes/" + id.String()
			page := httptest.NewRecorder()
			p.ServePolicyChange(page, policyRequest("GET", path, id, nil), policyBrowser(tc.render))
			form := policyForm(t, page.Body.String())
			if tc.moved {
				f.change.ReportHash = "another report"
			}
			w := httptest.NewRecorder()
			r := policyRequest("POST", path+"/"+tc.action, id, strings.NewReader(form.Encode()))
			if tc.action == "approve" {
				p.ServePolicyApprove(w, r, policyBrowser(tc.post))
			} else {
				p.ServePolicyConfirm(w, r, policyBrowser(tc.post))
			}
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if tc.want == http.StatusSeeOther {
				if f.confirmed+f.approved != 1 || f.author != tc.post || f.hash != "a357af1" {
					t.Fatalf("service received %+v", f)
				}
				if want := (store.BrowserSessionRef{Login: tc.post, Hash: sha256.Sum256(policyBrowser(tc.post).secret)}); f.browser != want {
					t.Fatalf("service received session %+v, want %+v", f.browser, want)
				}
			} else if f.confirmed+f.approved != 0 {
				t.Fatal("refused form reached the policy writer")
			}
		})
	}
}

func TestPolicyPagesDoNotRevealAnotherPersonsChange(t *testing.T) {
	p, f := policyPageFixture()
	for _, action := range []string{"", "/approve", "/confirm"} {
		var hidden string
		for _, id := range []uuid.UUID{f.change.ID, uuid.New()} {
			path := "/policy/changes/" + id.String() + action
			w := httptest.NewRecorder()
			sess := policyBrowser(policyOther)
			switch action {
			case "":
				p.ServePolicyChange(w, policyRequest("GET", path, id, nil), sess)
			case "/approve":
				p.ServePolicyApprove(w, policyRequest("POST", path, id, strings.NewReader("token=invalid&expires=0")), sess)
			case "/confirm":
				p.ServePolicyConfirm(w, policyRequest("POST", path, id, strings.NewReader("token=invalid&expires=0")), sess)
			}
			if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "acme/widgets") {
				t.Fatalf("%s disclosed change: %d %s", action, w.Code, w.Body.String())
			}
			if hidden != "" && hidden != w.Body.String() {
				t.Fatalf("%s distinguishes unauthorized and unknown ids", action)
			}
			hidden = w.Body.String()
		}
	}
}

func TestPolicyPageMachineProofDoesNotSignInBrowser(t *testing.T) {
	p, f := policyPageFixture()
	w := httptest.NewRecorder()
	r := policyRequest("GET", "/policy/changes/"+f.change.ID.String(), f.change.ID, nil)
	r.Header.Set("Proof", "machine-launcher-proof")
	sess, ok := p.Authenticate(w, r)
	if !ok {
		t.Fatal("authentication gave no response to page")
	}
	p.ServePolicyChange(w, r, sess)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Not signed in") || strings.Contains(w.Body.String(), "acme/widgets") {
		t.Fatalf("machine proof: status %d, body %s", w.Code, w.Body.String())
	}
}

func TestPolicyNewFormUploadsFileAsPage(t *testing.T) {
	p, f := policyPageFixture()
	sess := policyBrowser(policyAuthor)
	page := httptest.NewRecorder()
	p.ServePolicyNew(page, policyRequest("GET", "/policy/new", uuid.Nil, nil), sess)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `action="/policy/changes"`) || !strings.Contains(page.Body.String(), `type="file"`) {
		t.Fatalf("new form: %d %s", page.Code, page.Body.String())
	}
	form := policyForm(t, page.Body.String())
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for key, vals := range form {
		if err := m.WriteField(key, vals[0]); err != nil {
			t.Fatal(err)
		}
	}
	part, err := m.CreateFormFile("file", "widgets.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(`{"format":"cipher-policy/1","remove":{"policies":["widgets/read"]}}`)); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := policyRequest("POST", "/policy/changes", uuid.Nil, &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	p.ServePolicyPropose(w, r, sess)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/policy/changes/"+f.change.ID.String() || f.proposed != 1 || f.author != policyAuthor || f.via != "page" || len(f.file.Remove.Policies) != 1 || f.file.Remove.Policies[0] != "widgets/read" {
		t.Fatalf("new proposal: %d %s, service received %+v", w.Code, w.Body.String(), f)
	}
}

func policyForm(t *testing.T, body string) url.Values {
	t.Helper()
	values := url.Values{}
	for _, key := range []string{"token", "expires"} {
		out := regexp.MustCompile(`name="` + key + `" value="([^"]+)"`).FindStringSubmatch(body)
		if len(out) != 2 {
			t.Fatalf("no hidden %s in %s", key, body)
		}
		values.Set(key, out[1])
	}
	return values
}
