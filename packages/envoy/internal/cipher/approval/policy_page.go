package approval

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/policywrite"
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
	Replay        *policyReplayView
	NotCompared   *policyNotComparedView
	// CountsUnreadable is set where the report carries a counts member this build cannot read.
	// The page says so and offers no decision: nil for the replay and for the uncompared cases
	// would print neither, which reads as a clean replay and a complete comparison that nobody
	// computed.
	CountsUnreadable bool
	Scopes           []policyScopeView
	Wider            []policyScopeWider
	// ScopesUnreadable is set where the report carries a scope section this build cannot read,
	// and ScopesPartlyUnread where the dry run itself could not read one side of an entry. The
	// page says so in either case: a reader who saw no section, or an entry with no values, would
	// take a change that may widen a profile for one that changes nothing.
	ScopesUnreadable   bool
	ScopesPartlyUnread bool
	Unproxied          []policyUnproxiedView
	// UnproxiedUnreadable is set where the report carries that member in a shape this build
	// cannot read. The page says so rather than showing none: a reader shown no profile would
	// take every affected profile for one whose requests Cipher still carries.
	UnproxiedUnreadable bool
	Form                *policyPageForm
}

// policyNotComparedView is what the dry run could not compare, which the report carries in its
// counts. A report that compared fewer cases than it read cannot show every loss or gain of
// access, so the page says how many and why rather than leaving the reader to find them in the
// report's JSON.
type policyNotComparedView struct {
	// Count is a number of cases: one name that one session asked for, or one recorded request.
	// The page names the unit, since a count whose object a reader has to infer is how a number
	// about one thing comes to be read as a number about another.
	Count int `json:"count"`
	// Names is how many distinct secret names those cases are of, which the dry run gives
	// whenever Count is above zero. The page prints it beside the count where it is there, and
	// the count alone where it is not, rather than printing a zero it was never given.
	Names int `json:"names"`
	// Cases is one line for each of them, in the dry run's own words, such as
	// "GITHUB_APP.read, 3 sessions: <why>". The page shows each line as it came and reads nothing
	// out of it.
	Cases []string `json:"cases"`
}

func (v *policyNotComparedView) Any() bool { return v != nil && v.Count > 0 }

// policyReplayView is the dry run's request-decision replay, which the report carries in its
// counts. A window that dropped records cannot show every case a change alters, so the page says
// so rather than leaving the reader to read it out of the report's JSON.
type policyReplayView struct {
	State   string
	Dropped int64
	Since   time.Time
}

func (v *policyReplayView) Unknown() bool { return v != nil && v.State == policywrite.ReplayUnknown }

// policyCountsRead is what the page learned from the report's counts: the replay, the cases the
// dry run could not compare, and whether the member could be read at all. The last is apart from
// the other two because a counts member this build cannot decode is not a report with a clean
// replay and a complete comparison — it is a report whose replay and comparison nobody here can
// state, and answering nil for both would print neither, which reads as the clean answer.
type policyCountsRead struct {
	Replay      *policyReplayView
	NotCompared *policyNotComparedView
	Readable    bool
}

func policyCountsOf(report json.RawMessage) policyCountsRead {
	if len(report) == 0 {
		return policyCountsRead{Readable: true}
	}
	var read struct {
		Counts struct {
			// The members the dry run writes its replay and its uncompared cases under
			// (policywrite's report counts). A name that does not match leaves every page reading
			// a clean replay and a complete comparison, which are the two states it must never
			// invent, so the tests below read a report a producer wrote.
			Replay      *policyReplayView      `json:"request_decision_replay"`
			NotCompared *policyNotComparedView `json:"not_compared"`
		} `json:"counts"`
	}
	if err := json.Unmarshal(report, &read); err != nil {
		var held struct {
			Counts json.RawMessage `json:"counts"`
		}
		if json.Unmarshal(report, &held) != nil || len(held.Counts) == 0 {
			return policyCountsRead{Readable: true}
		}
		return policyCountsRead{}
	}
	return policyCountsRead{Replay: read.Counts.Replay, NotCompared: read.Counts.NotCompared, Readable: true}
}

// policyScopeView is one profile whose scope this change alters, as the dry run read it. The page
// shows these before the replayed decisions: a change can widen what a profile reaches while no
// recorded decision changes at all, and a reader who saw only the decisions would take that for a
// change that does nothing.
type policyScopeView struct {
	Profile    string           `json:"profile"`
	Credential string           `json:"credential"`
	Wider      []string         `json:"wider"`
	Before     *policyScopeSide `json:"before"`
	After      *policyScopeSide `json:"after"`
	// BeforeUnread and AfterUnread say why that side of the change could not be read, and are set
	// only where its scope is null. A stored row nobody can read must not stop its owner
	// repairing it, so the dry run reports the reason instead of refusing the change, and the
	// page shows that reason rather than a side that reads as served by nothing.
	BeforeUnread string `json:"before_unread"`
	AfterUnread  string `json:"after_unread"`
	// Lines is the before-and-after table the page prints, in words, built once when the report
	// is read; none where neither side could be read, since a table of empties is no reading.
	Lines []policyScopeRow `json:"-"`
	// Unread is each reason this entry carries, labelled by its side.
	Unread []string `json:"-"`
}

// policyScopeSide is what a profile reaches on one side of the change. A nil side is a profile
// the change adds or removes.
type policyScopeSide struct {
	Accounts     []string          `json:"accounts"`
	Repositories policyScopeList   `json:"repositories"`
	Permissions  map[string]string `json:"permissions"`
	Allow        policyScopeList   `json:"allow"`
	Released     string            `json:"released"`
	Tier         string            `json:"tier"`
	Placement    string            `json:"placement"`
	Kind         *policyScopeKind  `json:"kind"`
}

// policyScopeKind is the proxy kind a profile is served behind, written whole, so the reader sees
// what moved when a profile changes kinds.
type policyScopeKind struct {
	Name    string          `json:"name"`
	Hosts   []string        `json:"hosts"`
	Headers []string        `json:"headers"`
	Ways    []string        `json:"ways"`
	Allow   policyScopeList `json:"allow"`
}

// policyScopeRow is one line of a profile's before-and-after table.
type policyScopeRow struct{ Label, Before, After string }

// policyScopeWider is one sentence saying that a profile reaches more than it did, with the
// profile it is about. These come first on the page, since they are the reason to refuse.
type policyScopeWider struct{ Profile, Credential, Says string }

// policyScopeList is a list the report writes as null, as an empty list, or as entries. The two
// empties mean opposite things here — no limit against nothing allowed — so the page keeps them
// apart, and prints neither as the word null.
type policyScopeList struct {
	Set   bool
	Items []string
}

func (l *policyScopeList) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		*l = policyScopeList{}
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	l.Set, l.Items = true, make([]string, len(items))
	for i, item := range items {
		var text string
		if json.Unmarshal(item, &text) == nil {
			l.Items[i] = text
			continue
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, item); err != nil {
			return err
		}
		l.Items[i] = compact.String()
	}
	return nil
}

// words is the list in a reader's words: every where the report wrote null, none where it wrote
// an empty list, and the entries themselves otherwise.
func (l policyScopeList) words(every, none string) string {
	if !l.Set {
		return every
	}
	return policyScopeWords(l.Items, none)
}

func policyScopeWords(items []string, none string) string {
	if len(items) == 0 {
		return none
	}
	return strings.Join(items, ", ")
}

func policyScopePermissions(permissions map[string]string) string {
	if len(permissions) == 0 {
		return "no permission"
	}
	words := make([]string, 0, len(permissions))
	for _, name := range slices.Sorted(maps.Keys(permissions)) {
		words = append(words, name+": "+permissions[name])
	}
	return strings.Join(words, ", ")
}

func policyScopeKindOf(side policyScopeSide, of func(policyScopeKind) string, none string) string {
	if side.Kind == nil {
		return none
	}
	return of(*side.Kind)
}

// policyScopeFields are the lines of one profile's table, in the order a reader reads them: what a
// token of the profile reaches, then where a request under it may go.
var policyScopeFields = []struct {
	Label string
	Of    func(policyScopeSide) string
}{
	{"Accounts", func(s policyScopeSide) string { return policyScopeWords(s.Accounts, "no account") }},
	{"Repositories", func(s policyScopeSide) string {
		return s.Repositories.words("every repository of the installation", "no repository")
	}},
	{"Permissions", func(s policyScopeSide) string { return policyScopePermissions(s.Permissions) }},
	{"Requests allowed", func(s policyScopeSide) string {
		return s.Allow.words("every request the kind allows", "no request")
	}},
	{"Hands out", func(s policyScopeSide) string { return cmp.Or(s.Released, "not said") }},
	{"Tier", func(s policyScopeSide) string { return cmp.Or(s.Tier, "not said") }},
	{"Placement", func(s policyScopeSide) string { return cmp.Or(s.Placement, "not said") }},
	{"Proxy kind", func(s policyScopeSide) string {
		return policyScopeKindOf(s, func(k policyScopeKind) string { return cmp.Or(k.Name, "none") }, "none")
	}},
	{"Kind hosts", func(s policyScopeSide) string {
		return policyScopeKindOf(s, func(k policyScopeKind) string { return policyScopeWords(k.Hosts, "no host") }, "none")
	}},
	{"Kind headers", func(s policyScopeSide) string {
		return policyScopeKindOf(s, func(k policyScopeKind) string { return policyScopeWords(k.Headers, "no header") }, "none")
	}},
	{"Kind ways", func(s policyScopeSide) string {
		return policyScopeKindOf(s, func(k policyScopeKind) string { return policyScopeWords(k.Ways, "no way") }, "none")
	}},
	{"Kind allows", func(s policyScopeSide) string {
		return policyScopeKindOf(s, func(k policyScopeKind) string {
			return k.Allow.words("every request the kind reaches", "no request")
		}, "none")
	}},
}

// policyScopeAbsent is what a side with no scope reads as: the reason it could not be read where
// the dry run gave one, and otherwise the profile having been added or removed. The two are
// different answers, and a page that printed "not served before" for a row it simply could not
// read would tell an approver that a live profile is new.
func policyScopeAbsent(unread, absent string) string {
	if unread != "" {
		return "could not be read"
	}
	return absent
}

func policyScopeLines(scope policyScopeView) []policyScopeRow {
	if scope.Before == nil && scope.After == nil {
		return nil
	}
	rows := make([]policyScopeRow, 0, len(policyScopeFields))
	for _, field := range policyScopeFields {
		row := policyScopeRow{
			Label:  field.Label,
			Before: policyScopeAbsent(scope.BeforeUnread, "not served before"),
			After:  policyScopeAbsent(scope.AfterUnread, "no longer served"),
		}
		if scope.Before != nil {
			row.Before = field.Of(*scope.Before)
		}
		if scope.After != nil {
			row.After = field.Of(*scope.After)
		}
		rows = append(rows, row)
	}
	return rows
}

// policyScopeUnread is the reasons one entry carries, each labelled by the side it is about.
func policyScopeUnread(scope policyScopeView) []string {
	var out []string
	if scope.BeforeUnread != "" {
		out = append(out, "Before: "+scope.BeforeUnread)
	}
	if scope.AfterUnread != "" {
		out = append(out, "After: "+scope.AfterUnread)
	}
	return out
}

// policyScopesRead is what the page learned from the report's profile_scopes: the entries, the
// sentences saying a profile reaches more, whether the member itself could be read, and whether
// every entry was read on both sides. The last two are apart because they are different answers:
// a member this build cannot decode at all, against a side the dry run itself could not read.
type policyScopesRead struct {
	Scopes     []policyScopeView
	Wider      []policyScopeWider
	Readable   bool
	PartlyRead bool
}

// policyScopesOf reads the report's profile_scopes. A report that holds the member in a shape this
// build cannot read answers no scopes and Readable false, which the page shows as a warning:
// showing none would read as a change that alters no profile.
func policyScopesOf(report json.RawMessage) policyScopesRead {
	if len(report) == 0 {
		return policyScopesRead{Readable: true}
	}
	var read struct {
		Scopes []policyScopeView `json:"profile_scopes"`
	}
	if err := json.Unmarshal(report, &read); err != nil {
		var held struct {
			Scopes json.RawMessage `json:"profile_scopes"`
		}
		if json.Unmarshal(report, &held) != nil || len(held.Scopes) == 0 {
			return policyScopesRead{Readable: true}
		}
		return policyScopesRead{}
	}
	out := policyScopesRead{Scopes: read.Scopes, Readable: true}
	for i := range read.Scopes {
		scope := &out.Scopes[i]
		scope.Lines = policyScopeLines(*scope)
		scope.Unread = policyScopeUnread(*scope)
		if len(scope.Unread) != 0 {
			out.PartlyRead = true
		}
		for _, says := range scope.Wider {
			out.Wider = append(out.Wider, policyScopeWider{Profile: scope.Profile, Credential: scope.Credential, Says: says})
		}
	}
	return out
}

// policyUnproxiedView is one profile that hands its token to the session, as the dry run read it.
// Cipher decides such a profile once, at its grant, and sees none of the requests made with its
// token, so a policy that reads a request's method, path or type limits nothing there. The page
// says so beside the policy: a person approving a change must not read a request-only policy as a
// restriction on a token Cipher will never see again.
type policyUnproxiedView struct {
	Profile    string `json:"profile"`
	Credential string `json:"credential"`
	// HandedOver is each way this profile's token leaves Cipher, in the dry run's own words. A
	// profile can leave by more than one at once, and the page names each.
	HandedOver  []string                `json:"handed_over"`
	Scope       *policyScopeSide        `json:"scope"`
	ScopeUnread string                  `json:"scope_unread"`
	NotEnforced []policyNotEnforcedView `json:"not_enforced"`
	// Lines is what the token reaches, in words, built once when the report is read.
	Lines []policyValueRow `json:"-"`
}

// policyNotEnforcedView is one policy that covers such a profile and the request attributes it
// reads that hold nothing for it.
type policyNotEnforcedView struct {
	Policy string   `json:"policy"`
	Fields []string `json:"fields"`
}

// Says is the fields in a reader's words, in the order the report gave them.
func (v policyNotEnforcedView) Says() string {
	return policyScopeWords(v.Fields, "nothing of a request")
}

// policyValueRow is one line of what a handed-over token reaches.
type policyValueRow struct{ Label, Value string }

// policyUnproxiedRead is what the page learned from the report's unproxied_profiles: the entries,
// and whether the member could be read at all. A member this build cannot decode answers no
// entries and false, which the page shows as a warning: showing none would read as a change
// whose every affected profile is one Cipher still carries the requests of.
type policyUnproxiedRead struct {
	Profiles []policyUnproxiedView
	Readable bool
}

func policyUnproxiedOf(report json.RawMessage) policyUnproxiedRead {
	if len(report) == 0 {
		return policyUnproxiedRead{Readable: true}
	}
	var read struct {
		Profiles []policyUnproxiedView `json:"unproxied_profiles"`
	}
	if err := json.Unmarshal(report, &read); err != nil {
		var held struct {
			Profiles json.RawMessage `json:"unproxied_profiles"`
		}
		if json.Unmarshal(report, &held) != nil || len(held.Profiles) == 0 {
			return policyUnproxiedRead{Readable: true}
		}
		return policyUnproxiedRead{}
	}
	out := policyUnproxiedRead{Profiles: read.Profiles, Readable: true}
	for i := range out.Profiles {
		out.Profiles[i].Lines = policyTokenLines(out.Profiles[i].Scope)
	}
	return out
}

// policyTokenLines is what one handed-over token reaches, in the same words and the same order as
// the before-and-after table, so a reader compares the two sections without translating between
// them. A scope that could not be read has no lines: its reason stands in their place.
func policyTokenLines(scope *policyScopeSide) []policyValueRow {
	if scope == nil {
		return nil
	}
	rows := make([]policyValueRow, 0, len(policyScopeFields))
	for _, field := range policyScopeFields {
		rows = append(rows, policyValueRow{Label: field.Label, Value: field.Of(*scope)})
	}
	return rows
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
	counts := policyCountsOf(change.Report)
	view.Replay, view.NotCompared, view.CountsUnreadable = counts.Replay, counts.NotCompared, !counts.Readable
	scopes := policyScopesOf(change.Report)
	view.Scopes, view.Wider = scopes.Scopes, scopes.Wider
	view.ScopesUnreadable, view.ScopesPartlyUnread = !scopes.Readable, scopes.PartlyRead
	unproxied := policyUnproxiedOf(change.Report)
	view.Unproxied, view.UnproxiedUnreadable = unproxied.Profiles, !unproxied.Readable
	// A decision is made on what the page showed. Where a member of the report could not be read,
	// the page shows a warning in its place and offers no button: confirming or approving there
	// would be a decision taken on a report nobody was shown, and proposing the change again
	// costs its author one command.
	unread := view.CountsUnreadable || view.ScopesUnreadable || view.UnproxiedUnreadable
	if !unread && change.State == "pending" && !view.Stale && change.ReportHash != "" && view.Report != "" && view.Report != "null" {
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
	// Whether this person is signed in does not depend on whether the broker holds a policy
	// store, and a caller who is not signed in learns nothing from one that does not: the
	// sign-in is answered first, and a signed-in person is told that the store is missing.
	if !sess.live() {
		if r.Method == http.MethodGet && r.URL.Query().Get("sign-in") == "1" {
			p.beginSignInAt(w, r, next, "", false)
		} else {
			writePolicySignedOut(w, next)
		}
		return false
	}
	if p.cfg.PolicyChanges == nil {
		writeMessage(w, http.StatusServiceUnavailable, "", say("Policy changes unavailable", "This broker cannot serve policy changes."))
		return false
	}
	return true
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
	case errors.Is(err, policyfile.ErrChangeNotFound), errors.Is(err, pgx.ErrNoRows):
		writePolicyNotFound(w)
	case errors.Is(err, store.ErrPolicyChangeNotAuthor):
		policyFormError(w, http.StatusForbidden, "POLICY_NOT_AUTHOR", "Only the author can confirm this change.", path)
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
