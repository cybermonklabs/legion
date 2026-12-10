package approval

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const (
	// tokenLifetime is how long a rendered page's decision forms stay good.
	tokenLifetime = time.Hour
	// maxRecords bounds the records one page prints with a button, and so the records one POST
	// may name and the outcomes one page reports.
	maxRecords = 100
	// timeLayout is how the page prints an instant.
	timeLayout = "2006-01-02 15:04:05 UTC"
)

// recordView is one record as the page prints it, every field from the broker's own record.
type recordView struct {
	ID string
	// MachineLogin is a launcher_credential record, decided by its typed code on Dispatch's
	// machine-login page and never here.
	MachineLogin bool
	// Identifiers are the secret names an agent_secret record asks for, or a machine login's host.
	Identifiers []string
	// Enrollment is the requesting enrollment the broker verified; nil for a machine login.
	Enrollment *record.Enrollment
	// EnrollmentSession is the session id that enrollment stated when it enrolled.
	EnrollmentSession string
	// RequestSession is the session id the request itself named, its own unsigned claim, set only
	// when it differs from EnrollmentSession.
	RequestSession string
	Reason         string
	// Lifetime is how long the grant an approval mints lasts, worded to read after both "Lasts
	// once approved" and "Approve gives this session the value of these secrets": "until the
	// session ends", or "for <duration>" when the request signed one.
	Lifetime    string
	RequestedAt string
	ExpiresAt   string
	Approver    string
	// State is the record's state, "expired" too for one past its expiry the sweeper has not
	// ended yet; DecidedBy, DecidedAt and Detail are its decision's. DecidedBy is empty for a
	// record nobody decided; it names the model judge where the judge decided it, and the
	// current policy where the policy made the answer (decidedBy).
	State, DecidedBy, DecidedAt, Detail string
	// DecidedByJudge is whether DecidedBy names the model judge rather than a person. The page
	// prints the two differently: a person's login as it is, and the judge's name as the literal
	// id it is, in the same <code> every other id on the page is in.
	DecidedByJudge bool
	// Pending is a record still waiting for a decision.
	Pending bool
	// MayDecide is whether the signed-in person may decide it (record.MayDecide).
	MayDecide bool
	// Buttons is whether the page offers Approve and Deny for it: a pending agent_secret record
	// the person may decide, and not one the model judge holds.
	Buttons bool
	// JudgeDeciding is whether the model judge holds this record now. The page prints such a
	// record read-only: nobody decides it here until the judge has given it up, and if the judge
	// cannot decide it, it comes back to its person as an ordinary card.
	JudgeDeciding bool
	// Profiles is each profile the record asks for, with the scope an approval grants
	// (profileViewOf); none for a record of stored secrets alone and for a machine login.
	Profiles []profileView
	// Proxied is each stored secret the record asks for that its proxy tag puts behind a kind,
	// served by its own name with no profile, with the scope an approval grants (proxiedViewOf):
	// its kind, the hosts and the requests the kind lets its credential reach.
	Proxied []proxiedView
	// Unproxied is the OAuth scope of each stored secret behind no kind.
	Unproxied []scopeView
	// Projects is one row per requested secret tagged with a Dispatch project: the secret, its
	// project, whether that project is private (or one Dispatch does not hold), and whether the
	// requesting session names it. Empty for a record touching no project, which prints as before.
	Projects []projectRow
	// SessionProjects are the projects the session names: those of the credential that asked and
	// of the one the request hangs off now, which differ after the session moves to another box
	// (requests.RecordDetail.SessionProjects).
	SessionProjects []string
	// Unanswered, when not empty, is the one sentence the page prints for a record Dispatch could
	// not say whether the person may see (requests.ErrProjectAccessUnavailable): the page then
	// prints its id and that sentence and nothing else of it, no button included (unansweredView).
	Unanswered string
	Keys       []wire.KeyDecisionResp
}

// unansweredText is what the page says of a request Dispatch could not answer for, after "the
// secrets broker": in that request's own box and in its outcome line alike.
const unansweredText = "could not ask Dispatch whether you may see this request, so it shows nothing of it and cannot decide it until Dispatch answers. Try again shortly."

// unansweredView is record id as the page prints it when Dispatch could not say whether the
// person may see it: its id and unansweredText, and nothing the record holds, since its names and
// its reason may be a private project's.
func unansweredView(id string) recordView {
	return recordView{ID: id, Unanswered: "The secrets broker " + unansweredText}
}

// unansweredOutcome is the outcome line of record id when Dispatch could not say whether the
// person may see it: its id rather than its names, for the same reason.
func unansweredOutcome(id string) string {
	return id + ": unavailable: the secrets broker " + unansweredText
}

// projectRow is one tagged secret of a record as the page prints it.
type projectRow struct {
	Secret, Project string
	Private, Named  bool
}

// profileView is one profile a record asks for as the page prints it: its name and its source,
// and, for a GitHub profile, its accounts, its repositories, its permissions and the target the
// record narrows it to (for a profile whose value is the App's own token, what that token is
// granted in their place), for a Google profile the scopes its token is minted for, and, for a
// profile behind the proxy, the hosts its credential may go to. A field the profile has none of
// is "", and the page prints no line for it.
type profileView struct {
	Name, Source                                string
	Accounts, Repositories, Permissions, Target string
	// AppToken is what a profile whose github.value is githubname.ValueApp grants, which has no
	// account, repository, permission or target to print: the App's own JSON Web Token, and its
	// default or selected proxy scope. It is "" for every other profile, which prints the four
	// fields before.
	AppToken     string
	GoogleScopes string
	ProxyHosts   string
	ProxyHeaders string
}

// appTokenGrant is the default App JWT scope. A selected operation set replaces it rather than
// adding to it, since the approval must name only the capabilities the proxy admits.
const appTokenGrant = "the App's own JSON Web Token: GET and HEAD under /app on the GitHub API host, for every installation of the App"

// appWebhookDeliveryGrant is the selected scope for this App's delivery list and redelivery.
const appWebhookDeliveryGrant = "the App's own JSON Web Token: only GET /app/hook/deliveries (query keys per_page, cursor, status) and POST /app/hook/deliveries/<decimal-id>/attempts (no query or body) on the GitHub API host. List and redeliver this App's webhook deliveries only, not another App's"

// profileViewOf is p as the page prints it, from the live profiles file, the record's own target
// and the hosts its credential may go to (requests.RecordProfile, hostsWords). A GitHub profile
// that names no repository reaches every one its installations on its accounts reach, and a record
// that names no target asks for the whole profile; the page says both rather than print nothing,
// since each is part of what an approval grants. A profile of the App's own token says its
// default scope (appTokenGrant) or selected scope (appWebhookDeliveryGrant) in place of both
// and of the accounts and permissions, none of which it has.
func profileViewOf(p requests.RecordProfile) profileView {
	v := profileView{Name: p.Name, Source: p.Profile.Source, ProxyHosts: hostsWords(p),
		ProxyHeaders: strings.Join(p.Headers, ", "), GoogleScopes: strings.Join(p.Scopes, ", ")}
	if p.Kind != "" && len(p.Headers) == 0 {
		v.ProxyHeaders = "none: the kind sends no header"
	}
	if block := p.Profile.GitHub; block != nil && block.Value == githubname.ValueApp {
		v.AppToken = appTokenGrant
		if block.Operations == githubname.OperationsWebhookDeliveries {
			v.AppToken = appWebhookDeliveryGrant
		}
	} else if block != nil {
		v.Accounts = strings.Join(block.Accounts, ", ")
		v.Repositories = "every repository the App's installations on these accounts reach"
		if block.Repositories != nil {
			v.Repositories = strings.Join(block.Repositories, ", ")
		}
		levels := make([]string, 0, len(block.Permissions))
		for _, permission := range slices.Sorted(maps.Keys(block.Permissions)) {
			levels = append(levels, permission+": "+block.Permissions[permission])
		}
		v.Permissions = strings.Join(levels, ", ")
		v.Target = cmp.Or(p.Target, "none: the whole profile above")
	}
	if block := p.Profile.Google; block != nil {
		v.GoogleScopes = strings.Join(block.Scopes, ", ")
	}
	return v
}

// proxiedView is one stored secret a record asks for that is served by its own name behind a
// kind, as the page prints it: its name, the kind, the hosts the kind lets its credential go to and
// the requests the kind allows there. Such a secret has no profile, so the kind is the whole of
// where an approval sends its credential.
type proxiedView struct {
	Name, Kind, ProxyHosts, ProxyHeaders, Allow string
}

// proxiedViewOf is p, a stored secret behind a kind with no profile (requests.RecordProfile with
// no Profile), as the page prints it: its kind, the hosts its credential may go to (hostsWords) and
// the kind's allow rows, each as policy.RowWords words a row. A kind with no allow allows any
// request on its hosts, and one with an empty allow none, and the page says each rather than print
// no rows, which would read as the other.
func proxiedViewOf(p requests.RecordProfile) proxiedView {
	v := proxiedView{Name: p.Name, Kind: p.Kind, ProxyHosts: hostsWords(p), ProxyHeaders: strings.Join(p.Headers, ", ")}
	switch {
	case p.Allow == nil:
		v.Allow = "any method on any path of these hosts"
	case len(p.Allow) == 0:
		v.Allow = "none: the kind allows no request"
	default:
		rows := make([]string, len(p.Allow))
		for i, row := range p.Allow {
			rows[i] = policy.RowWords(row)
		}
		v.Allow = strings.Join(rows, ", ")
	}
	return v
}

// hostsWords is the hosts p's credential may go to (requests.RecordProfile.Hosts) as the page
// prints them: none for a name behind no kind, whose credential the release hands to the command,
// and for a profile whose own allow holds no row, which no kind's hosts can be, a line that says
// so rather than no line, which would read as a name behind no proxy.
func hostsWords(p requests.RecordProfile) string {
	switch {
	case p.Kind == "":
		return ""
	case len(p.Hosts) == 0:
		return "none: the profile's allow names no request"
	}
	return strings.Join(p.Hosts, ", ")
}

// scopeView is an unproxied secret's effective OAuth scopes.
type scopeView struct{ Name, Scopes string }

// tokenFields binds every printed record to the digest of the scope it showed.
type tokenFields struct {
	Printed   []string
	Token     string
	Expires   string
	Scopes    []string
	KeyScopes []string
}

// pageView is the record page.
type pageView struct {
	chrome
	// Outcomes are the lines a decision's redirect reports, one per record it decided.
	Outcomes []string
	// Records are the record the URL names, first, and then the other pending agent_secret
	// records the person may decide.
	Records []recordView
	// Unshown counts the pending records left off the page for maxRecords.
	Unshown int
	// Form is the decision forms' hidden fields; ApproveAll is every record Form.Printed names,
	// in page order, for the one "Approve all N shown" form, offered when there are two or more.
	Form            tokenFields
	ApproveAll      []string
	MachineLoginURL string
}

// ServeRecord is GET /approve/{record}: the page for one record. It checks the id's shape, then
// the session, then the record, in that order: a probe from a machine with no person behind it
// must get the sign-in redirect rather than a 404 that tells it whether a record id exists. So an
// id that is not a record id answers 400 whatever the session; with no live session it starts a
// sign-in that returns here, reading no record and naming no login_hint, so the redirect is the
// same for an id a record has as for one none has; and a signed-in person's unknown record id is
// a 404. With a live session, ?switch=1 (a person signing in as someone else) starts a sign-in
// that names the record's approver as login_hint when it names one person: that person already
// reads whether the record exists from the page. The page
// prints the record and every other pending agent_secret record the person may decide, with
// Approve and Deny for each the person may decide and one "Approve all N shown" when N is two or
// more, and, after a decision, one outcome line per decided record, read from the broker's own
// record now. Each secret request is printed with two sentences of its own: what Approve gives
// and for how long, and what Deny and the expiry do. A machine login's record is printed with
// the note that its typed code is decided on Dispatch's machine-login page, and offers no
// button.
//
// A signed-in person the page may show no secret request is refused before any record is read,
// so the answer is the same for an id a record has as for one none has: a person Dispatch calls a
// restricted member, who is no approver of a secret, is answered 403 saying so, and one whose
// member kind the broker cannot learn 503, each with nothing of any record
// (requests.Machine.DecidesSecrets, read as the decision reads it). Each page names the person and
// the record, so the person can sign in as someone else (?switch=1), which then names no
// login_hint, the record unread.
//
// A record Dispatch could not say whether the person may see (requests.ErrProjectAccessUnavailable)
// is that one request unavailable, not the page: it answers 503 with the record's box saying so
// and showing nothing else of it (unansweredView), and the outcome lines and the other pending
// requests print as ever. Its sign-in as someone else names no login_hint, since the approver is
// part of what it does not show; a record the person may not see answers 404 before it, as an id
// no record has. The record is read for the person (requests.Machine.ReadRecordFor), which reads
// whether they may see it from its rows first and the record only after: so a record signed for
// another broker address, which this broker cannot read, answers a person it hides from 404 too.
// Each other pending record is read for the person the same way, though the list just showed it
// them: a record whose secret the policy tagged with a private project since the list read it is
// left off, never printed with a project nobody asked whether they may see.
func (p *Page) ServeRecord(w http.ResponseWriter, r *http.Request, sess Session) {
	id := r.PathValue("record")
	if !record.ValidID(id) {
		writeMessage(w, http.StatusBadRequest, codeRecordIDInput, say("Not a request", "Credential-request record ids are lowercase-hex SHA-256 hashes."))
		return
	}
	switching := r.URL.Query().Get("switch") == "1"
	if !sess.live() {
		p.beginSignIn(w, r, id, "", switching)
		return
	}
	if !p.mayShowRecords(w, r, sess, id, switching) {
		return
	}
	detail, err := p.cfg.Machine.ReadRecordFor(r.Context(), id, sess.Login)
	unanswered := errors.Is(err, requests.ErrProjectAccessUnavailable)
	switch {
	case unanswered:
		slog.Warn("approval page: Dispatch could not say whether the person may see the request", "record", id, "login", sess.Login, "error", err)
		detail = requests.RecordDetail{RecordID: id}
	case errors.Is(err, pgx.ErrNoRows):
		m := say("No such request", "The secrets broker has no credential request "+id+".")
		m.Login = sess.Login
		writeMessage(w, http.StatusNotFound, codeRecordNotFound, m)
		return
	case err != nil:
		writeUnavailable(w, "read the request", err)
		return
	}
	if switching {
		p.beginSignIn(w, r, id, approverHint(detail.Approver), true)
		return
	}

	now := time.Now()
	main, status := unansweredView(id), http.StatusServiceUnavailable
	if !unanswered {
		main, status = p.recordView(detail, sess.Login, now), http.StatusOK
	}
	view := pageView{
		chrome:          chrome{Title: "Approve a secret request", Login: sess.Login, Record: id},
		Records:         []recordView{main},
		MachineLoginURL: p.cfg.MachineLoginURL,
	}
	if view.Outcomes, err = p.outcomes(r.Context(), r.URL.Query().Get("decided"), r.URL.Query().Get("refused"), sess.Login, now, detail, unanswered); err != nil {
		writeUnavailable(w, "read the decided requests", err)
		return
	}
	// printed is each record the page prints with buttons, in page order, and digests the digest
	// of the scope each shows: the one map the token signs and the hidden fields are written from
	// (pageForm).
	var printed []string
	digests := make(map[string]string)
	actions := make(map[string][]requests.PersonKeyScope)
	if main.Buttons {
		printed = append(printed, id)
		digests[id] = detail.ScopeDigest
		actions[id] = actionableKeys(detail)
	}
	pending, err := p.cfg.Machine.PendingForApprover(r.Context(), sess.Login, requests.PendingStates{})
	if err != nil {
		writeUnavailable(w, "list the pending requests", err)
		return
	}
	for _, s := range pending {
		if s.Kind != record.KindAgentSecret || s.RecordID == id {
			continue
		}
		if len(printed) == maxRecords {
			view.Unshown++
			continue
		}
		other, err := p.cfg.Machine.ReadRecordFor(r.Context(), s.RecordID, sess.Login)
		switch {
		case errors.Is(err, pgx.ErrNoRows), errors.Is(err, requests.ErrProjectAccessUnavailable):
			// Listed a moment ago, and since then hidden from the person, or Dispatch could not
			// answer for its projects: left off, as the list itself leaves off such a request.
			continue
		case err != nil:
			writeUnavailable(w, "read a pending request", err)
			return
		}
		if v := p.recordView(other, sess.Login, now); v.Buttons {
			view.Records = append(view.Records, v)
			printed = append(printed, v.ID)
			digests[v.ID] = other.ScopeDigest
			actions[v.ID] = actionableKeys(other)
		}
	}
	if len(printed) > 0 {
		if view.Form, err = pageForm(sess.secret, now.Add(tokenLifetime).Unix(), printed, digests, actions); err != nil {
			writeUnavailable(w, "sign the page's decision form", err)
			return
		}
	}
	if len(printed) > 1 {
		view.ApproveAll = printed
	}
	writePage(w, status, "record.html", view)
}

// The words of the page that shows a signed-in person no secret request (mayShowRecords). The 403
// opens with the restricted-member clause, as every refusal of such a person does
// (projectaccess.NoApprover). The 503 shows no outcome of a decision either, so it says so rather
// than that nothing was decided: a decision made before Dispatch stopped answering stands.
const (
	restrictedViewer = "A person Dispatch calls a restricted member is no approver of a secret, and Dispatch calls you one, so this page shows you no secret request."
	kindUnreadViewer = "The secrets broker could not ask Dispatch whether you may decide secret requests, so this page shows you none, nor what became of a decision you made. Try again shortly."
)

// mayShowRecords reports whether the page may show sess's person a secret request at all, and
// otherwise answers for it, having read no record: a person Dispatch calls a restricted member is
// refused 403 NOT_APPROVER, and one whose member kind the broker cannot learn 503, which writes no
// ERROR line, since Dispatch not answering is no fault of the page's. A person refused here who
// asks to sign in as someone else (switching) is sent to sign in, naming no login_hint: the
// record that would name one is not read. The person's kind is read as the decision reads it
// (requests.Machine.DecidesSecrets), so a page that shows a request offers a decision that reads
// the same answer while it is young, and within projectaccess.RelayedReadBound on the page's clock
// (pageClock), so a Dispatch that does not answer leaves the person waiting no longer than a route
// Dispatch relays: one call to Dispatch may take longer.
func (p *Page) mayShowRecords(w http.ResponseWriter, r *http.Request, sess Session, id string, switching bool) bool {
	read, cancel := p.pageClock().WithTimeout(r.Context(), projectaccess.RelayedReadBound)
	decides, err := p.cfg.Machine.DecidesSecrets(read, sess.Login)
	cancel()
	if err == nil && decides {
		return true
	}
	if switching {
		p.beginSignIn(w, r, id, "", true)
		return false
	}
	if err != nil {
		if r.Context().Err() == nil {
			slog.Warn("approval page: Dispatch could not say whether the person may decide secret requests", "login", sess.Login, "error", err)
		}
		m := say("Unavailable", kindUnreadViewer)
		m.Login, m.Record = sess.Login, id
		writeMessage(w, http.StatusServiceUnavailable, "", m)
		return false
	}
	m := say("Not yours to decide", restrictedViewer)
	m.Login, m.Record = sess.Login, id
	writeMessage(w, http.StatusForbidden, codeRestrictedViewer, m)
	return false
}

// restrictedDecider reports whether Dispatch calls login, the page's signed-in person, a
// restricted member, read as mayShowRecords reads it (requests.Machine.DecidesSecrets, within
// projectaccess.RelayedReadBound on the page's clock). A read that fails reports false: the
// decision asks again, and refuses what it cannot check.
func (p *Page) restrictedDecider(ctx context.Context, login string) bool {
	read, cancel := p.pageClock().WithTimeout(ctx, projectaccess.RelayedReadBound)
	defer cancel()
	decides, err := p.cfg.Machine.DecidesSecrets(read, login)
	return err == nil && !decides
}

// approverHint is approver as a login_hint: the person's own login, and nothing for a shared
// secret, whose approver is anyone signed in, or a group's, whose approver is no one login.
func approverHint(approver string) string {
	if _, group := record.GroupOf(approver); approver == record.AnyoneApprover || approver == record.AggregateApprover || group {
		return ""
	}
	return approver
}

// recordView is detail as the page prints it to login at now.
func (p *Page) recordView(d requests.RecordDetail, login string, now time.Time) recordView {
	v := recordView{
		ID: d.RecordID, MachineLogin: d.Kind == record.KindLauncherCredential,
		Identifiers: d.Identifiers, Enrollment: d.Enrollment,
		EnrollmentSession: d.Session.Enrollment,
		Reason:            d.Reason, Lifetime: "until the session ends",
		RequestedAt: d.RequestedAt.UTC().Format(timeLayout), ExpiresAt: d.ExpiresAt.UTC().Format(timeLayout),
		Approver: approverText(d.Approver), State: d.State,
		MayDecide: record.MayDecide(d.Kind, d.Approver, d.Service, login, p.cfg.Machine.Groups),
	}
	v.Keys = d.Keys
	if d.DecisionMode == "per-key" {
		v.MayDecide = len(d.Keys) > 0
		v.Approver = "each key's authorized approver"
		if len(d.Keys) == 1 {
			v.Approver = approverText(d.Keys[0].Approver)
		}
	}
	if d.Session.Request != "" && d.Session.Request != d.Session.Enrollment {
		v.RequestSession = d.Session.Request
	}
	if d.LifetimeSeconds != nil {
		v.Lifetime = "for " + (time.Duration(*d.LifetimeSeconds) * time.Second).String()
	}
	if d.Decided != nil {
		v.DecidedBy, v.DecidedByJudge = decidedBy(*d.Decided)
		if d.DecisionMode == "per-key" && d.Decided.Actor == record.AggregateActor {
			copy := *d.Decided
			copy.Actor = keyActor(d.Keys)
			copy.Login = strings.TrimPrefix(copy.Actor, "human:")
			if copy.Actor == record.AggregateActor {
				copy.Login = "the recorded key decisions"
			}
			v.DecidedBy, v.DecidedByJudge = decidedBy(copy)
		}
		v.DecidedAt, v.Detail = d.Decided.At.UTC().Format(timeLayout), d.Decided.Detail
	}
	v.Pending = d.State == "pending" && d.ExpiresAt.After(now)
	if d.State == "pending" && !v.Pending {
		v.State = "expired"
	}
	v.JudgeDeciding = v.Pending && d.JudgeDeciding
	v.Buttons = v.Pending && !v.MachineLogin && v.MayDecide && !v.JudgeDeciding
	if d.DecisionMode == "per-key" {
		v.Buttons = slices.ContainsFunc(d.Keys, func(k wire.KeyDecisionResp) bool { return k.Actionable })
		// A sibling still held by the judge does not disable an admitted key
		// already handed to this person.
		v.JudgeDeciding = v.JudgeDeciding && !v.Buttons
	}
	for _, profile := range d.Profiles {
		if profile.Profile == nil {
			if profile.Kind != "" {
				v.Proxied = append(v.Proxied, proxiedViewOf(profile))
			} else if len(profile.Scopes) > 0 {
				v.Unproxied = append(v.Unproxied, scopeView{Name: profile.Name, Scopes: strings.Join(profile.Scopes, ", ")})
			}
			continue
		}
		v.Profiles = append(v.Profiles, profileViewOf(profile))
	}
	v.SessionProjects = d.SessionProjects
	for _, sp := range d.SecretProjects {
		v.Projects = append(v.Projects, projectRow{Secret: sp.Name, Project: sp.Project, Private: sp.Private, Named: slices.Contains(d.SessionProjects, sp.Project)})
	}
	return v
}

// policyDecider is who the page names for an event the current policy answered rather than the
// person or the model judge that pressed Approve: requests.PolicyDeniedActor's own. It is
// worded for a reader instead of printed as the actor string the row holds, since nobody signs
// in as "broker:policy" and every other name this file prints is a login or the judge's id.
const policyDecider = "the current policy"

// decidedBy is who the page says decided a record, read from its terminal event: the model judge
// where the event's actor is the judge's, the current policy where the policy made the answer,
// and the deciding person's login otherwise. It is empty where nobody decided the record — an
// expiry, or a cancellation the requesting session's end wrote — since such an event carries no
// login and neither of those two actors.
//
// The judge's event carries no login at all, on purpose: the person who would otherwise have
// decided is named nowhere in it (decider.eventLogin). Its actor is therefore the only thing
// that names the decider, and a page that read the login alone printed "approved at <time>" with
// nobody beside it. The name this returns for the judge is the one the audit row holds,
// "judge:<model id>", which is also what requests.decided_by keeps and what
// `agent-secrets status` prints under decided_by: one name for the judge everywhere a person
// reads one.
//
// The policy's own denial is where that leaves the judge with no name at all. A judge's approval
// of a request whose session the current policy has dropped from the secret's requesters tag is
// recorded denied under requests.PolicyDeniedActor (applyDecisionAttempt), which overwrites the
// judge's actor, so the event holds neither a login nor a judge actor and the page named nobody.
// The policy is what such an event names, since the policy and not the decider made the answer.
// A person's own approval the policy denies keeps the login of whoever pressed Approve beside
// that same actor, and reads as it always has.
func decidedBy(d requests.RecordDecision) (name string, judge bool) {
	if _, byTheJudge := record.JudgeLogin(d.Actor); byTheJudge {
		return d.Actor, true
	}
	if d.Login == "" && d.Actor == requests.PolicyDeniedActor {
		return policyDecider, false
	}
	return d.Login, false
}

// approverText is who a record's approver field says may decide it.
func approverText(approver string) string {
	if approver == record.AnyoneApprover {
		return "anyone signed in to this broker"
	}
	if group, ok := record.GroupOf(approver); ok {
		return "a member of the group " + group
	}
	return approver
}

// outcomes is one line for each record id the comma-separated decided names, at most maxRecords
// of them, each said from the broker's own record now and never from the URL: an id that is not a
// record id, or names no record, gets none, and nor does a record of a private project login may
// not see (requests.Machine.ReadRecordFor), whose line would print its secrets' names. read is the
// record the page has just read, which a decision's own page always names, so it is not read
// again; readUnanswered says Dispatch could not say whether login may see it. A record Dispatch
// could not answer for gets the line that it is unavailable, naming its id and nothing it holds
// (unansweredOutcome), and the other lines print as ever. refused is the comma-separated id:code
// pairs ServeDecide wrote for the records it could not decide (refusalCodes); a record still
// pending names the reason its code picks, and a pair whose code is not one of them is ignored, so
// the address picks among the broker's own sentences and writes none of its own.
func (p *Page) outcomes(ctx context.Context, decided, refused, login string, now time.Time, read requests.RecordDetail, readUnanswered bool) ([]string, error) {
	codes := make(map[string]string)
	for pair := range strings.SplitSeq(refused, ",") {
		id, code, ok := strings.Cut(pair, ":")
		if _, known := refusalSentences[code]; ok && known && record.ValidID(id) {
			codes[id] = code
		}
	}
	var lines []string
	var seen []string
	for id := range strings.SplitSeq(decided, ",") {
		if !record.ValidID(id) || slices.Contains(seen, id) {
			continue
		}
		if len(seen) == maxRecords {
			break
		}
		seen = append(seen, id)
		if id == read.RecordID && readUnanswered {
			lines = append(lines, unansweredOutcome(id))
			continue
		}
		d := read
		if id != read.RecordID {
			var err error
			d, err = p.cfg.Machine.ReadRecordFor(ctx, id, login)
			switch {
			case errors.Is(err, requests.ErrProjectAccessUnavailable):
				lines = append(lines, unansweredOutcome(id))
				continue
			case errors.Is(err, pgx.ErrNoRows):
				continue
			case err != nil:
				return nil, err
			}
		}
		lines = append(lines, outcome(d, login, now, codes[id], p.cfg.Machine.Groups))
	}
	return lines, nil
}

// outcome says what became of a record a decision named, from its state now, to login, whom
// groups says is or is not a member of a group approver. refusal is the code of why this page's
// decision of it was refused (refusalSentences), empty when it was not.
//
// "already decided: " opens the line whenever somebody other than the reader decided the record,
// the model judge and the current policy included, and whenever the broker refused this page's
// decision of it as already decided (refusedTerminal), a decision of the reader's own included:
// the reader clicked Approve and got the broker's refusal, and what they must read first is that
// the record was already decided and by whom. A record nobody decided — one that expired, or that
// its requesting session withdrew — has no decider to compare, and its own line says what became
// of it.
func outcome(d requests.RecordDetail, login string, now time.Time, refusal string, groups record.Groups) string {
	what := strings.Join(d.Identifiers, ", ") + ": "
	if d.DecisionMode == "per-key" {
		var keys []string
		for _, k := range d.Keys {
			state := k.Result
			if k.Actionable {
				state = "waiting for your decision"
			} else if k.Result == "pending" && k.Controller == "judge" {
				state = "the model judge is deciding"
			}
			keys = append(keys, k.Name+": "+state)
		}
		line := strings.Join(keys, "; ") + "."
		if refusal == refusedTerminal {
			line = "already decided: " + line
		}
		if words := refusalSentences[refusal]; words != "" {
			line += " " + words
		}
		return line
	}
	switch {
	case d.Kind != record.KindAgentSecret:
		return what + "a machine login, which is decided by typing its code on Dispatch's machine-login page."
	case d.Decided == nil && !record.MayDecide(d.Kind, d.Approver, d.Service, login, groups):
		return what + "not yours to decide; only " + approverText(d.Approver) + " may."
	case d.Decided == nil && !d.ExpiresAt.After(now):
		return what + "expired before anyone decided it."
	case d.Decided == nil && refusalSentences[refusal] != "":
		return what + refusalSentences[refusal]
	case d.Decided == nil:
		return what + "still pending; it was not decided."
	}
	by, _ := decidedBy(*d.Decided)
	at := d.Decided.At.UTC().Format(timeLayout)
	if refusal == refusedTerminal || by != "" && by != login {
		what += "already decided: "
	}
	switch d.Decided.Event {
	case "approved":
		if d.Decided.Detail != "" {
			return what + "recorded as denied because the requesting session ended (approved by " + by + " at " + at + ")."
		}
		if d.State == "revoked" {
			return what + "granted by " + by + " at " + at + ", and revoked since."
		}
		return what + "granted (approved by " + by + " at " + at + ")."
	case "denied":
		return what + "denied by " + by + " at " + at + "."
	case "expired":
		return what + "expired at " + at + " before anyone decided it."
	case "cancelled":
		return what + "cancelled at " + at + ": the requesting session withdrew it or ended."
	}
	return what + d.Decided.Event + " at " + at + "."
}

// pageMAC signs the v2 form, its expiry and each record=digest line in page order.
func pageMAC(secret []byte, expires int64, printed []string, digests map[string]string, actions map[string][]requests.PersonKeyScope) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("approve-page/v2\n" + strconv.FormatInt(expires, 10)))
	for _, id := range printed {
		mac.Write([]byte("\n" + id + "=" + digests[id]))
		for _, key := range actions[id] {
			mac.Write([]byte("\nkey=" + keyScopeField(id, key)))
		}
	}
	return mac.Sum(nil)
}

// pageToken is pageMAC hex-encoded.
func pageToken(secret []byte, expires int64, printed []string, digests map[string]string, actions map[string][]requests.PersonKeyScope) string {
	return hex.EncodeToString(pageMAC(secret, expires, printed, digests, actions))
}

// pageForm is the decision form of a page that prints each of printed with buttons, in page
// order, each with digests' digest of the scope it shows: the token signs each record=digest line
// (pageToken) and the hidden scope_digest fields carry the same lines, which ServeDecide reads back
// (scopeDigests). A printed record whose digest is no digest (record.ValidID), an empty one among
// them, is an error naming it, and no form: a form that signed "id=" would be refused on every
// post (PAGE_TOKEN_INVALID).
func pageForm(secret []byte, expires int64, printed []string, digests map[string]string, actions map[string][]requests.PersonKeyScope) (tokenFields, error) {
	scopes := make([]string, len(printed))
	for i, id := range printed {
		digest := digests[id]
		if !record.ValidID(digest) {
			return tokenFields{}, fmt.Errorf("record %s has no scope digest to sign (%q)", id, digest)
		}
		scopes[i] = id + "=" + digest
	}
	var keys []string
	for _, id := range printed {
		for _, key := range actions[id] {
			if !record.ValidID(key.ScopeDigest) {
				return tokenFields{}, fmt.Errorf("record %s key %s has no scope digest to sign (%q)", id, key.Name, key.ScopeDigest)
			}
			keys = append(keys, keyScopeField(id, key))
		}
	}
	return tokenFields{Printed: printed, Token: pageToken(secret, expires, printed, digests, actions), Expires: strconv.FormatInt(expires, 10), Scopes: scopes, KeyScopes: keys}, nil
}

// recordIDs reads a form's record ids, in order and each once, refusing any that is not a record
// id and more than maxRecords.
func recordIDs(values []string) ([]string, bool) {
	var ids []string
	for _, id := range values {
		if !record.ValidID(id) {
			return nil, false
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, len(ids) <= maxRecords
}

// firstRecordID is the first of a form's record ids that is one, for a link the page puts in a
// URL, and "" when the form names none. recordIDs is the decision's own, stricter reading: this
// one only has to find a page to send a person back to.
func firstRecordID(values []string) string {
	for _, id := range values {
		if record.ValidID(id) {
			return id
		}
	}
	return ""
}

// ServeDecide is POST /approve: decide the records a page's form names. It refuses, writing
// nothing, a POST from any other origin (sameOrigin), one whose form cannot be read, and one
// whose token does not bind it to this session and to a printed set holding every record it
// names, or whose token has expired. A POST whose session has lapsed decides nothing either, and
// answers 200 with a page linking the first record the form names (writeSignedOut).
// A signed scope that changed is refused for that record alone with SCOPE_CHANGED. A record the
// broker process could not decide under the committed policy revision, after its one catch-up
// (policy.ErrPolicyStale), stops the form there: it answers 503 POLICY_STALE naming the records it
// committed before and every record it did not decide (writePolicyStale).
// Each record is decided on its own by
// requests.Machine.ApplyPageDecision under the session, so who may decide, the current policy and
// RECORD_TERMINAL stay that function's: a replayed form decides nothing again. It answers 303 to
// the first record's page with the decided ids, whose outcomes that page reads from the records
// themselves.
//
// sess is the session the route read before the body arrived, and a body can be held back for
// as long as the connection stays open, so each record's decision reads the session again in
// its own transaction, under the person's lock (store.HoldBrowserSessionTx): a session ended in
// the meantime — a sign-out, `broker end-sessions`, or the revoke of an account that no longer
// holds the person's address (enroll.Service.RevokePersonSubject) — decides nothing more, and the
// POST answers as a lapsed session's does. The revoke takes that lock too, so a decision either
// commits before the revoke reads the person's sessions, made while the account still held the
// address, or waits for the revoke to commit and decides nothing.
//
// Once the form checks out, and before any record is decided, the hold gate (Config.Hold) is
// asked whether Dispatch holds the signed-in person, so no ask is made under the person's lock
// that each decision takes: a held approver's POST decides nothing and is answered the page's
// refusal, 403 in the broker's own words, and while the gate cannot tell, the same page with 503.
// The hold is asked before the restricted-member read. The record's own page asks nothing.
func (p *Page) ServeDecide(w http.ResponseWriter, r *http.Request, sess Session) {
	if !p.sameOrigin(r) {
		refuseOrigin(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		writeMessage(w, http.StatusBadRequest, codeFormUnreadable, say("Not a decision", "The form could not be read, so nothing was decided."))
		return
	}
	if !sess.live() {
		writeSignedOut(w, r.PostForm["record"])
		return
	}
	form := r.PostForm
	var approve bool
	switch form.Get("decision") {
	case "approve":
		approve = true
	case "deny":
	default:
		writeMessage(w, http.StatusBadRequest, codeDecisionInvalid, say("Not a decision", "A decision is approve or deny, so nothing was decided."))
		return
	}
	printed, printedOK := recordIDs(form["printed"])
	decide, decideOK := recordIDs(form["record"])
	expires, err := strconv.ParseInt(form.Get("expires"), 10, 64)
	token, tokenErr := hex.DecodeString(form.Get("token"))
	digests, digestsOK := scopeDigests(form["scope_digest"])
	actions, actionsOK := printedKeyScopes(form["key_scope"], printed)
	if !printedOK || !decideOK || len(decide) == 0 || err != nil || tokenErr != nil {
		writeMessage(w, http.StatusBadRequest, codeDecisionRecordsInvalid, say("Not a decision", "The form names no request it may decide, so nothing was decided."))
		return
	}
	switch {
	case !digestsOK || !actionsOK || len(digests) != len(printed) || !hmac.Equal(token, pageMAC(sess.secret, expires, printed, digests, actions)):
		writeMessage(w, http.StatusForbidden, codePageTokenInvalid, say("Refused",
			"This form does not match the page the broker made for your sign-in, so nothing was decided. Open the request again."))
		return
	case time.Now().Unix() >= expires:
		writeMessage(w, http.StatusForbidden, codePageExpired, say("Page expired",
			"This page is more than an hour old, so nothing was decided. Open the request again."))
		return
	}
	for _, id := range decide {
		if !slices.Contains(printed, id) {
			writeMessage(w, http.StatusForbidden, codeRecordNotPrinted, say("Refused",
				"This form names a request its page did not print, so nothing was decided. Open the request again."))
			return
		}
	}
	if p.refuseHeld(w, r, sess.Login) {
		return
	}
	// A restricted member decides no secret request; refuse before any scope is disclosed.
	restricted := approve && p.restrictedDecider(r.Context(), sess.Login)
	var ended, stale bool
	var refused, committed []string
	for _, id := range decide {
		outcome, code, made := "refused: "+requests.ErrRestrictedDecider.Error(), refusedRestricted, false
		if !restricted {
			outcome, code, made, ended = p.decide(r.Context(), id, approve, sess, digests[id], actions[id])
		}
		if made {
			committed = append(committed, id)
		}
		slog.Info("approval page decision", "login", sess.Login, "record", id, "decision", form.Get("decision"),
			"outcome", outcome)
		if code == codePolicyStale {
			// This broker process cannot use the committed policy revision, so no record after
			// this one is decided either: the form stops here and answers which it decided.
			stale = true
			break
		}
		if code != "" {
			refused = append(refused, id+":"+code)
		}
		if ended {
			// The session ended after the route read it, so nothing after this record is
			// decided either; what this POST did decide before it is recorded below all the same.
			break
		}
	}
	// One write for the POST, however many records it named, and none at all when it decided
	// none: what GET /signin/status answers is when a person last approved or denied something
	// on a page (status.go), and the rollout's step 3 opens on that answer. A form resent after
	// its records were decided, or one a person may not decide, must leave the time where it was.
	if len(committed) > 0 {
		p.recordDecision(r.Context())
	}
	if ended {
		writeSignedOut(w, decide)
		return
	}
	if stale {
		writePolicyStale(w, decide, committed)
		return
	}
	to := "/approve/" + decide[0] + "?decided=" + strings.Join(decide, ",")
	if len(refused) > 0 {
		to += "&refused=" + strings.Join(refused, ",")
	}
	redirect(w, http.StatusSeeOther, to)
}

// writePolicyStale answers a decision POST that stopped at a record the broker process could not
// decide under the committed policy revision (requests' fence, policy.ErrPolicyStale): 503
// POLICY_STALE, naming the records of decide this POST committed, each in its own transaction
// before it stopped, and every other record of the form, which it did not decide. The person
// sends the form again, or opens the requests again, once the broker has the revision.
func writePolicyStale(w http.ResponseWriter, decide, committed []string) {
	m := say("Policy behind", "The secrets broker's policy is behind the committed policy revision, so it stopped deciding this form. Try again shortly.")
	if len(committed) > 0 {
		m.Lines = append(m.Lines, "Decided: "+strings.Join(committed, ", ")+".")
	}
	var undecided []string
	for _, id := range decide {
		if !slices.Contains(committed, id) {
			undecided = append(undecided, id)
		}
	}
	m.Lines = append(m.Lines, "Not decided: "+strings.Join(undecided, ", ")+".")
	writeMessage(w, http.StatusServiceUnavailable, codePolicyStale, m)
}

// refuseHeld asks the hold gate whether Dispatch holds login, the signed-in approver, and answers
// the page's refusal when it does or cannot tell, reporting whether it refused, by the gate's
// Verdict and in its words (hold.Verdict.Refusal): 403 for hold.Held, and 503 for every kind that
// decides nothing, a held answer the gate could not keep among them, saying why in fixed words and
// logging the gate's own error, which can carry the database's user, name and address, alone. A
// broker with no gate holds nobody.
func (p *Page) refuseHeld(w http.ResponseWriter, r *http.Request, login string) bool {
	v := p.cfg.Hold.Decide(r.Context(), login)
	status, code, words := v.Refusal()
	switch v.Kind {
	case hold.Served:
		return false
	case hold.Held:
		writeMessage(w, status, code, say("Held", words+".", "Nothing was decided."))
	default:
		slog.Error("approval page: whether Dispatch holds the approver cannot be read, so nothing was decided", "login", login, "error", v.Err)
		writeMessage(w, status, code, say("Unavailable", strings.ToUpper(words[:1])+words[1:]+".", "Nothing was decided. Try again shortly."))
	}
	return true
}

// writeSignedOut answers a POST whose session is not live, or ended while it was being decided:
// 200 saying nothing was decided, with a page linking the first record the form names. It is a
// page rather than a redirect to the sign-in provider because the page's Content-Security-Policy
// has form-action 'self', which forbids answering a form post with one, so the person follows
// that link and signs in from the record's own page.
func writeSignedOut(w http.ResponseWriter, records []string) {
	m := say("Not signed in", "Your sign-in to the secrets broker has ended, so nothing was decided.")
	if id := firstRecordID(records); id != "" {
		m.Link = &link{Href: approvePrefix + id, Text: "Open the request again to sign in"}
	} else {
		m.Lines = append(m.Lines, "This form names no request, so open the request's page again from the Inbox to sign in.")
	}
	writeMessage(w, http.StatusOK, "", m)
}

// scopeDigests reads record=digest fields. Repeated copies from the page's
// individual forms must agree; a malformed or conflicting field is invalid.
func scopeDigests(values []string) (map[string]string, bool) {
	digests := make(map[string]string, len(values))
	for _, value := range values {
		id, digest, ok := strings.Cut(value, "=")
		if !ok || !record.ValidID(id) || !record.ValidID(digest) {
			return nil, false
		}
		if prior, repeated := digests[id]; repeated && prior != digest {
			return nil, false
		}
		digests[id] = digest
	}
	return digests, true
}

// refusalSentences is what the page says of a record its decision could not decide, by the code
// decide answered for it: a fixed set, so the address that carries the code to the page it lands
// on picks among these sentences and writes none of its own. A record the decision left pending
// reads one of them in place of "still pending; it was not decided.". Two refusals need no code: a
// record a private project refused the person is hidden from them on the page they land on, as an
// id no record has (requests.Machine.ReadRecordFor), and one Dispatch could not answer for prints its
// own line (unansweredOutcome). A person Dispatch called a restricted member when they decided
// (refusedRestricted) lands on a page that shows them nothing while Dispatch still calls them one
// (mayShowRecords), and reads the sentence wherever it is shown.
var refusalSentences = map[string]string{
	refusedPolicy:      "still pending; it was not decided: the current policy no longer lets you approve it.",
	refusedChain:       "still pending; it was not decided: its approval chain no longer verifies.",
	refusedError:       "still pending; it was not decided: the secrets broker could not decide it. Try again shortly.",
	refusedGroupUnread: "still pending; it was not decided: who may ask for it names a Google group the broker has not read in the last two hours. Approve it again once the group is read.",
	refusedRestricted:  "still pending; it was not decided: Dispatch called you a restricted member, who decides no secret request.",
	refusedScope:       "still pending; it was not decided: the request changed after the page was made. Open the request again to read its current scope.",
	refusedTerminal:    "",
}

// The codes refusalSentences maps, which decide answers.
const (
	refusedPolicy      = "policy"
	refusedChain       = "chain"
	refusedError       = "error"
	refusedGroupUnread = "group-unread"
	refusedRestricted  = "restricted"
	refusedScope       = "SCOPE_CHANGED"
	refusedTerminal    = "already-decided"
)

// codePolicyStale is what decide answers for a record the broker process could not decide under
// the committed policy revision (policy.ErrPolicyStale), and the code the form's 503 answer notes
// (writePolicyStale), which the answer's record counts as HTTP_503 (writeMessage): no per-record
// refusal, since it stops the whole form.
const codePolicyStale = "POLICY_STALE"

// decide decides one record under sess and answers what became of it, for the log, the code of
// why the broker refused to decide it (refusalSentences), empty when it did not refuse or when the
// page it lands on says why already, whether this POST decided it, and whether sess had ended: an
// approval or a denial the broker applied now, which is what the sign-in status's last decision
// counts. A record already decided, expired, gone, or one the session's person may not decide, is
// decided by nobody here, and neither is one whose decision found the session ended
// (store.ErrBrowserSessionEnded). An approval whose target the policy took out before
// the page was made is refused by the current policy (requests.ErrTargetRefused).
// A machine login is decided on Dispatch's page. An approval recorded as a denial answers with that
// decision's own detail, so the person who pressed approve reads which secret refused it and why
// rather than one fixed sentence. A record Dispatch could not say whether the person may see
// (requests.ErrProjectAccessUnavailable) is decided by nobody, and the POST's other records are
// decided as ever: the page it lands on says that one is unavailable. An approval for which
// Dispatch could not say whether the request's person is a restricted member, and any decision for
// which it could not say whether the deciding person is one
// (*projectaccess.MemberKindUncheckable), is decided by nobody either, and its page says it could
// not be decided; neither writes an ERROR line. A deciding person Dispatch calls a restricted
// member decides nothing (requests.ErrRestrictedDecider), and its code says so
// (refusedRestricted). A record of a private project the person may not see is "no such record",
// as for an id no record has (the machine's refusal is pgx.ErrNoRows alone), so the POST tells
// them nothing of it. A refusal record.ErrNotApprover carries for a record whose approver line
// names someone else is said by the page it lands on in its own words ("not yours to decide"), and
// carries no code; one for a record the person may still see and decide is the current policy's —
// its owner, a max-grant or a withheld name moved since the page was printed — or, where a name's
// requesters name a group the broker has not read in the last two hours, that group's
// (requests.ErrRequestersGroupUnread), which the same approval passes once the group is read.
func (p *Page) decide(ctx context.Context, id string, approve bool, sess Session, shownDigest string, keys []requests.PersonKeyScope) (outcome, refusal string, made, ended bool) {
	login := sess.Login
	kind, err := p.cfg.Machine.RecordKind(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "no such record", "", false, false
	case err != nil:
		slog.Error("approval page: read the record's kind", "record", id, "error", err)
		return "error", refusedError, false, false
	case kind != record.KindAgentSecret:
		return "not decided: a machine login", "", false, false
	}
	session := store.BrowserSessionRef{Hash: sha256.Sum256(sess.secret), Login: sess.Login}
	var decision requests.Decision
	if len(keys) > 0 {
		var keyed requests.KeyDecision
		keyed, err = p.cfg.Machine.ApplyPersonKeyDecision(ctx, id, keys, approve, session)
		decision = keyed.Decision
		if err == nil && decision.Detail != "" {
			// A finalization veto can concern a companion. Render the same
			// admitted parent detail as a later GET, never the aggregate reply.
			decision.Detail = ""
			if visible, readErr := p.cfg.Machine.ReadRecordFor(ctx, id, login); readErr == nil && visible.Decided != nil {
				decision.Detail = visible.Decided.Detail
			}
		}
	} else {
		decision, err = p.cfg.Machine.ApplyPageDecision(ctx, id, approve, session, shownDigest)
	}
	switch {
	case err == nil && decision.State == "denied" && approve && decision.Detail != "":
		return "denied: " + decision.Detail, "", true, false
	case err == nil:
		return decision.State, "", true, false
	case errors.Is(err, store.ErrBrowserSessionEnded):
		return "not decided: the sign-in has ended", "", false, true
	case errors.Is(err, pgx.ErrNoRows):
		return "no such record", "", false, false
	case errors.Is(err, requests.ErrExpired):
		return "expired", "", false, false
	case errors.Is(err, requests.ErrTerminal):
		return "already decided", refusedTerminal, false, false
	case errors.Is(err, requests.ErrScopeChanged):
		return "refused: " + err.Error(), refusedScope, false, false
	case errors.Is(err, policy.ErrPolicyStale):
		return "not decided: " + err.Error(), codePolicyStale, false, false
	case errors.Is(err, requests.ErrGrantChainInvalid):
		return "refused: " + err.Error(), refusedChain, false, false
	case errors.Is(err, requests.ErrTargetRefused):
		return "refused: " + err.Error(), refusedPolicy, false, false
	case errors.Is(err, requests.ErrRequestersGroupUnread):
		return "refused: " + err.Error(), refusedGroupUnread, false, false
	case errors.Is(err, requests.ErrRestrictedDecider):
		return "refused: " + err.Error(), refusedRestricted, false, false
	case errors.Is(err, record.ErrNotApprover):
		if d, read := p.cfg.Machine.ReadRecord(ctx, id); read == nil {
			if d.DecisionMode == "per-key" {
				if !slices.ContainsFunc(d.Keys, func(k wire.KeyDecisionResp) bool {
					return record.MayDecide(d.Kind, k.Approver, "", login, p.cfg.Machine.Groups)
				}) {
					return "refused: " + err.Error(), "", false, false
				}
			} else if !record.MayDecide(d.Kind, d.Approver, d.Service, login, p.cfg.Machine.Groups) {
				return "refused: " + err.Error(), "", false, false
			}
		}
		return "refused: " + err.Error(), refusedPolicy, false, false
	case errors.Is(err, requests.ErrProjectAccessUnavailable):
		return "unavailable: " + err.Error(), "", false, false
	case errors.As(err, new(*projectaccess.MemberKindUncheckable)):
		// Dispatch could not say whether the request's person or the deciding person is a
		// restricted member, which a decision asks (requests.Machine.ApplyPageDecision): nothing was
		// decided, and the person decides again once Dispatch answers. Dispatch not answering is no
		// fault of the page's, so no ERROR line; the decision line logs the outcome.
		return "unavailable: " + err.Error(), refusedError, false, false
	case errors.Is(err, requests.ErrJudgeHolds):
		return "refused: the model judge is deciding this request", "", false, false
	}
	slog.Error("approval page: decide the record", "record", id, "error", err)
	return "error", refusedError, false, false
}

func actionableKeys(d requests.RecordDetail) []requests.PersonKeyScope {
	var keys []requests.PersonKeyScope
	for _, k := range d.Keys {
		if k.Actionable {
			keys = append(keys, requests.PersonKeyScope{Name: k.Name, ScopeDigest: k.ScopeDigest})
		}
	}
	slices.SortFunc(keys, func(a, b requests.PersonKeyScope) int { return strings.Compare(a.Name, b.Name) })
	return keys
}

func keyActor(keys []wire.KeyDecisionResp) string {
	actor := ""
	for _, key := range keys {
		if key.Actor == "" {
			continue
		}
		if actor != "" && actor != key.Actor {
			return record.AggregateActor
		}
		actor = key.Actor
	}
	return actor
}

func keyScopeField(id string, key requests.PersonKeyScope) string {
	return id + "=" + base64.RawURLEncoding.EncodeToString([]byte(key.Name)) + "=" + key.ScopeDigest + "=approve,deny"
}

// printedKeyScopes reads exactly the native key/action set the page signed.
// Repeated fields from individual forms agree, as scope_digest fields do.
func printedKeyScopes(values, printed []string) (map[string][]requests.PersonKeyScope, bool) {
	out := make(map[string][]requests.PersonKeyScope)
	for _, value := range values {
		parts := strings.Split(value, "=")
		if len(parts) != 4 || !slices.Contains(printed, parts[0]) || !record.ValidID(parts[2]) || parts[3] != "approve,deny" {
			return nil, false
		}
		name, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil || len(name) == 0 {
			return nil, false
		}
		key := requests.PersonKeyScope{Name: string(name), ScopeDigest: parts[2]}
		previous := slices.IndexFunc(out[parts[0]], func(k requests.PersonKeyScope) bool { return k.Name == key.Name })
		if previous >= 0 {
			if out[parts[0]][previous] != key {
				return nil, false
			}
			continue
		}
		out[parts[0]] = append(out[parts[0]], key)
	}
	for _, keys := range out {
		slices.SortFunc(keys, func(a, b requests.PersonKeyScope) int { return strings.Compare(a.Name, b.Name) })
	}
	return out, true
}
