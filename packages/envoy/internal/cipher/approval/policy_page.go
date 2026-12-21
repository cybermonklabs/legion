package approval

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	policyNew           = "/policy/new"
	policyChangesPrefix = "/policy/changes/"
	maxPolicyUpload     = 4 << 20
)

type PolicyChanges interface {
	Propose(ctx context.Context, author, via string, file policyfile.File) (policyfile.Change, error)
	View(ctx context.Context, id uuid.UUID, viewer string) (policyfile.Change, error)
	Confirm(ctx context.Context, id uuid.UUID, author, reportHash string) (policyrev.Head, error)
	Approve(ctx context.Context, id uuid.UUID, approver, reportHash string) error
}

type policyBrowserSessionKey struct{}

// PolicyBrowserSession gives the write transaction the session to check under the person's lock.
func PolicyBrowserSession(ctx context.Context) (store.BrowserSessionRef, bool) {
	ref, ok := ctx.Value(policyBrowserSessionKey{}).(store.BrowserSessionRef)
	return ref, ok
}

func policyWriteContext(ctx context.Context, sess Session) context.Context {
	return context.WithValue(ctx, policyBrowserSessionKey{}, store.BrowserSessionRef{Hash: sha256.Sum256(sess.secret), Login: sess.Login})
}

type policyPageForm struct {
	Action, Label, Token string
	Expires              int64
}

type policyPageView struct {
	chrome
	Change        policyfile.Change
	Stale         bool
	Items, Report string
	Form          *policyPageForm
}

func newPolicyForm(sess Session, path, digest, label string) *policyPageForm {
	expires := time.Now().Add(tokenLifetime).Unix()
	return &policyPageForm{Action: path, Label: label, Token: hex.EncodeToString(policyFormMAC(sess, expires, path, digest)), Expires: expires}
}

func policyFormMAC(sess Session, expires int64, path, digest string) []byte {
	// The action's path separates these forms from secret approvals and from one another.
	return pageMAC(sess.secret, expires, []string{path}, map[string]string{path: digest})
}

func validPolicyForm(r *http.Request, sess Session, path, digest string) bool {
	expires, err := strconv.ParseInt(r.PostForm.Get("expires"), 10, 64)
	token, tokenErr := hex.DecodeString(r.PostForm.Get("token"))
	return err == nil && tokenErr == nil && expires > time.Now().Unix() && hmac.Equal(token, policyFormMAC(sess, expires, path, digest))
}

func (p *Page) ServePolicyNew(w http.ResponseWriter, r *http.Request, sess Session) {
	if !p.policyReady(w, r, sess, policyNew) {
		return
	}
	view := policyPageView{chrome: chrome{Title: "Propose a policy change", Login: sess.Login, Next: policyNew}, Form: newPolicyForm(sess, "/policy/changes", "", "Run dry run")}
	writePage(w, http.StatusOK, "policy_new.html", view)
}

func (p *Page) ServePolicyPropose(w http.ResponseWriter, r *http.Request, sess Session) {
	if !p.sameOrigin(r) {
		refuseOrigin(w)
		return
	}
	if !p.policyReady(w, r, sess, policyNew) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPolicyUpload)
	if err := r.ParseMultipartForm(maxPolicyUpload); err != nil {
		policyFormError(w, http.StatusBadRequest, codeFormUnreadable, "Upload one JSON policy file smaller than 4 MiB.", policyNew)
		return
	}
	defer r.MultipartForm.RemoveAll()
	if !validPolicyForm(r, sess, "/policy/changes", "") {
		policyFormError(w, http.StatusForbidden, codePageTokenInvalid, "Open a new policy form before uploading the file.", policyNew)
		return
	}
	if p.refuseHeld(w, r, sess.Login) {
		return
	}
	if len(r.MultipartForm.File["file"]) != 1 {
		policyFormError(w, http.StatusBadRequest, codeFormUnreadable, "Choose one JSON policy file.", policyNew)
		return
	}
	upload, _, err := r.FormFile("file")
	if err != nil {
		writeUnavailable(w, "open the uploaded policy file", err)
		return
	}
	defer upload.Close()
	file, err := policyfile.Decode(upload)
	if err != nil {
		policyFormError(w, http.StatusBadRequest, "POLICY_INVALID", err.Error(), policyNew)
		return
	}
	file.Revision = ""
	change, err := p.cfg.PolicyChanges.Propose(policyWriteContext(r.Context(), sess), sess.Login, "page", file)
	if err != nil {
		writePolicyError(w, err, "propose the policy change", policyNew)
		return
	}
	redirect(w, http.StatusSeeOther, policyChangesPrefix+change.ID.String())
}

func (p *Page) ServePolicyChange(w http.ResponseWriter, r *http.Request, sess Session) {
	change, path, ok := p.policyView(w, r, sess)
	if !ok {
		return
	}
	view := policyPageView{chrome: chrome{Title: "Policy change", Login: sess.Login, Next: path}, Change: change}
	view.Stale = change.State == "pending" && change.BaseRevision != change.CurrentRevision
	var items, report bytes.Buffer
	encoder := json.NewEncoder(&items)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(change.File); err != nil {
		writeUnavailable(w, "show the proposed content", err)
		return
	}
	if len(change.Report) != 0 {
		if err := json.Indent(&report, change.Report, "", "  "); err != nil {
			writeUnavailable(w, "show the dry-run report", err)
			return
		}
	}
	view.Items, view.Report = items.String(), report.String()
	if change.State == "pending" && !view.Stale && change.ReportHash != "" && view.Report != "" && view.Report != "null" {
		switch {
		case sess.Login == change.Author && len(change.OwnersWaiting) == 0:
			view.Form = newPolicyForm(sess, path+"/confirm", change.ReportHash, "Confirm and apply")
		case sess.Login != change.Author && len(change.OwnersWaiting) > 0:
			view.Form = newPolicyForm(sess, path+"/approve", change.ReportHash, "Approve this report")
		}
	}
	writePage(w, http.StatusOK, "policy_change.html", view)
}

func (p *Page) ServePolicyConfirm(w http.ResponseWriter, r *http.Request, sess Session) {
	p.servePolicyDecision(w, r, sess, "confirm")
}

func (p *Page) ServePolicyApprove(w http.ResponseWriter, r *http.Request, sess Session) {
	p.servePolicyDecision(w, r, sess, "approve")
}

func (p *Page) servePolicyDecision(w http.ResponseWriter, r *http.Request, sess Session, action string) {
	if !p.sameOrigin(r) {
		refuseOrigin(w)
		return
	}
	change, path, ok := p.policyView(w, r, sess)
	if !ok {
		return
	}
	if action == "confirm" && sess.Login != change.Author {
		policyFormError(w, http.StatusForbidden, "POLICY_NOT_AUTHOR", "Only the author can confirm this change.", path)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		policyFormError(w, http.StatusBadRequest, codeFormUnreadable, "The decision form could not be read.", path)
		return
	}
	if change.ReportHash == "" || !validPolicyForm(r, sess, path+"/"+action, change.ReportHash) {
		policyFormError(w, http.StatusForbidden, codePageTokenInvalid, "This form does not match the report for this sign-in. Open the change again to review the report.", path)
		return
	}
	if p.refuseHeld(w, r, sess.Login) {
		return
	}
	ctx := policyWriteContext(r.Context(), sess)
	var err error
	if action == "confirm" {
		_, err = p.cfg.PolicyChanges.Confirm(ctx, change.ID, sess.Login, change.ReportHash)
	} else {
		err = p.cfg.PolicyChanges.Approve(ctx, change.ID, sess.Login, change.ReportHash)
	}
	if err != nil {
		writePolicyError(w, err, action+" the policy change", path)
		return
	}
	redirect(w, http.StatusSeeOther, path)
}

func (p *Page) policyReady(w http.ResponseWriter, r *http.Request, sess Session, next string) bool {
	if p.cfg.PolicyChanges == nil {
		writeMessage(w, http.StatusServiceUnavailable, "", say("Policy changes unavailable", "This broker cannot serve policy changes."))
		return false
	}
	if sess.live() {
		return true
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("sign-in") == "1" {
		p.beginSignInAt(w, r, next, "", false)
	} else {
		writePolicySignedOut(w, next)
	}
	return false
}

func (p *Page) policyView(w http.ResponseWriter, r *http.Request, sess Session) (policyfile.Change, string, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writePolicyNotFound(w)
		return policyfile.Change{}, "", false
	}
	path := policyChangesPrefix + id.String()
	if !p.policyReady(w, r, sess, path) {
		return policyfile.Change{}, "", false
	}
	change, err := p.cfg.PolicyChanges.View(r.Context(), id, sess.Login)
	if err != nil {
		writePolicyError(w, err, "read the policy change", path)
		return policyfile.Change{}, "", false
	}
	return change, path, true
}

func writePolicySignedOut(w http.ResponseWriter, path string) {
	m := say("Not signed in", "Sign in to the secrets broker in this browser to review or change policy.")
	m.Link = &link{Href: path + "?sign-in=1", Text: "Sign in to review policy"}
	writeMessage(w, http.StatusOK, "", m)
}

func policyFormError(w http.ResponseWriter, status int, code, detail, path string) {
	m := say("Policy change refused", detail)
	m.Link = &link{Href: path, Text: "Return to the policy page"}
	writeMessage(w, status, code, m)
}

func writePolicyNotFound(w http.ResponseWriter) {
	writeMessage(w, http.StatusNotFound, "NOT_FOUND", say("Policy change not found", "No policy change is available at this address."))
}

func writePolicyError(w http.ResponseWriter, err error, operation, path string) {
	var refusal interface {
		PolicyRefusal() (status int, code, detail string)
	}
	switch {
	case errors.Is(err, store.ErrBrowserSessionEnded):
		writePolicySignedOut(w, path)
	case errors.Is(err, pgx.ErrNoRows):
		writePolicyNotFound(w)
	case errors.As(err, &refusal):
		status, code, detail := refusal.PolicyRefusal()
		if status == http.StatusNotFound {
			writePolicyNotFound(w)
		} else {
			policyFormError(w, status, code, detail, path)
		}
	default:
		writeUnavailable(w, operation, err)
	}
}
