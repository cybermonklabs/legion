package judge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// ErrNoIssue is Dispatch answering 404 for the key a request's reason named: the key has an
// issue key's form, as record.IssueKeyInReason reads one, and no issue carries it. The judge
// shows the model that no such issue exists rather than handing the request over, so a run tells
// "no such issue" from "Dispatch could not be read" and records the one it met.
var ErrNoIssue = errors.New("dispatch holds no issue with this key")

// ErrNoAsk is Dispatch answering 404 for the ask a request's reason cited: the reference has an
// ask reference's form, as record.AskRefInReason reads one, and no ask carries that id. The judge
// shows the model that no such ask exists, as ErrNoIssue is for the issue.
var ErrNoAsk = errors.New("dispatch holds no ask with this id")

// maxDispatchAnswer bounds what one answer is read of, as the secret minters bound an upstream
// answer (secrets.mintResponseLimit). An issue read is a few KiB, a spec or a plan document a few
// tens or a hundred or two of them, and an issue's asks some tens; a megabyte is past anything
// those routes send for one issue, and an answer past it fails the read rather than being held
// in memory.
const maxDispatchAnswer = 1 << 20

// Dispatch is the broker's read of Dispatch, and it is a read alone. Issue makes four GETs, and
// one more for each further page of the issue's asks, Ask one and Assignee one, and this type
// has no other method, no other verb and no body to send: nothing here writes an ask, a comment,
// a label or a status, and nothing reads a person's own data. Every route they read is authAny
// (each route's file in internal/dispatch/api), and the projected ServiceAccount token Account
// reads authenticates as a service actor holding no scope, which reaches an issue, its documents
// and the asks on it, and nothing that belongs to a person.
type Dispatch struct {
	// BaseURL is the root Dispatch's /api/v1 and /api/v2 paths hang off.
	BaseURL string
	// Account is the broker's own projected ServiceAccount token for Dispatch, read at call
	// time rather than once at boot: the kubelet rewrites such a file in place, and a reader
	// that caches for ciphertoken.AccountTokenCacheTTL picks a rotation up within 30 seconds,
	// so a rotated token reaches the judge with no restart. It is the interface rather than
	// the reader so a test can stand in for it; cmd/cipherd wires
	// ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", the file that setting names).
	Account ciphertoken.Account
	// HTTP is the client every call is made with; a nil client is http.DefaultClient.
	HTTP *http.Client
	// Commit is the commit the broker was built from (cmd/cipherd's buildRelease), which every
	// read names in its User-Agent, `envoy-broker-judge/<commit>`, so Dispatch's access log tells
	// the judge's reads from other callers'; empty names `(devel)`, a build that holds none.
	Commit string
}

// Issue is what the judge reads of one issue: whether the reason's issue is open, what it is
// about, and what was approved of its work (R9).
type Issue struct {
	// Key, Title and Status are the issue as Dispatch shows it.
	Key, Title, Status string
	// Spec is the whole markdown of the issue's spec document, and HasSpec whether Dispatch
	// holds one at all. An issue with no spec document is judged on its key, title and
	// status, and the data object in front of the model says the spec is absent (D14).
	Spec    string
	HasSpec bool
	// Plan is the whole markdown of the issue's plan document (plan.md), PlanVersion the
	// version that markdown is, and HasPlan whether Dispatch holds one at all.
	Plan        string
	PlanVersion int
	HasPlan     bool
	// Approvals are the approvals the issue records, in no order: its spec's and its plan's,
	// and each ask of it that holds an answer.
	Approvals []Approval
}

// Approval is one approval an issue records, as Dispatch records it: the approval of one of its
// documents as of the document's latest version, with the actor Dispatch names for it, or one of
// its answered asks, with its answer. Nothing here infers who gave an approval: By and Answer are
// Dispatch's own fields, and the model reads them as they are.
type Approval struct {
	// Document is the document's name, or the ask's question, which names the documents an
	// approval request covers.
	Document string
	// State is the document approval's state, or the ask's.
	State string
	// Version is the version approved, or the one the approval request covers; 0 for none.
	Version int
	// By is who gave a document's approval (the approval's by), nil for an ask and for a
	// document nobody approved yet.
	By *Actor
	// AskID is the ask a document's approval was given through, "" for one given with none.
	AskID string
	// Reason is a document review's reason, "" for none.
	Reason string
	// Answer is an ask's answer, nil for a document's approval.
	Answer *Answer
	// At is when the approval or the answer was given, zero for none; the model is shown the
	// approvals newest first.
	At time.Time
}

// Actor is who gave a document's approval, as Dispatch records one (model.Actor): its kind and
// id (a user and their login, or a session and its id), whether a credential itself proved them,
// and, where a credential acted for its person, the act that names the agent. Its members carry
// Dispatch's own names, so the model reads them as Dispatch records them.
type Actor struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Proven bool   `json:"proven"`
	Act    *Act   `json:"act,omitempty"`
}

// Act names the agent that acted for a person, as Dispatch records it (model.ActorAct): the
// session a broker-issued token proved, the personal token presented, and the scopes the
// credential held. A person's own act at a browser carries none.
type Act struct {
	Session       string   `json:"session,omitempty"`
	SessionProven bool     `json:"session_proven,omitempty"`
	TokenID       string   `json:"token_id,omitempty"`
	TokenName     string   `json:"token_name,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
}

// Answer is an ask's answer, as Dispatch records it (model.AskAnswer): the options chosen and the
// text written; User, the login of the person whose answer it is; and Act, the agent that gave it
// for that person, nil for the person's own answer at a browser. The answer is the person's
// either way, so User names them in both, and Act alone tells the two apart.
type Answer struct {
	Selected []string `json:"selected"`
	Text     string   `json:"text"`
	User     string   `json:"user"`
	Act      *Act     `json:"act,omitempty"`
}

// The slugs of the two documents Issue reads of an issue: its spec and its plan.
const (
	specSlug = "spec"
	planSlug = "plan-md"
)

// Issue reads one issue, then, side by side, its spec and its plan document, each with its
// approval (GET /api/v2/issues/{key}/artifacts?slug={slug}&include=text, the successor v1's
// artifacts/{slug}/text names), and its answered asks (GET
// /api/v2/issues/{key}/asks?state=answered, the successor v1's /issues/{key}/asks names), read
// page by page to the list's end (list), so nothing of the plan or of the approvals is left out.
// The issue itself must be there: a 404 is ErrNoIssue and every other answer that is not 200 is
// an error, since a judge that cannot tell whether the issue is open decides nothing, and the
// other reads are not made. A document the issue does not hold is no error: the list answers no
// row for its slug, and HasSpec or HasPlan stays false. Every other failure of the three reads,
// an answer that is not 200, one that is no JSON of the route's shape, and a list that ends
// before its total, is an error, which hands the request to its person with no model call.
//
// Every call carries the token Account reads, which is asked for before the first of them: a
// deployment whose token cannot be read makes no call at all, and a token file that holds
// nothing is that same refusal and never an empty bearer for Dispatch to turn down.
func (d Dispatch) Issue(ctx context.Context, key string) (Issue, error) {
	token, err := d.Account.Read()
	if err != nil {
		return Issue{}, err
	}
	// Only these three fields of the issue read are decoded. The route answers the whole
	// issue with its artifacts, children and open asks (api.issueDetail), and the judge reads
	// none of that, nor the assignee, which Assignee decodes on its own so the shape of one
	// cannot break the other's read.
	var row struct {
		Key    string `json:"key"`
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	if err := d.readIssue(ctx, issueURL(d.BaseURL, key), token, key, &row); err != nil {
		return Issue{}, err
	}
	issue := Issue{Key: row.Key, Title: row.Title, Status: row.Status}

	var (
		spec, plan                document
		asks                      []Approval
		specErr, planErr, asksErr error
		wg                        sync.WaitGroup
	)
	wg.Go(func() { spec, specErr = d.document(ctx, token, key, specSlug) })
	wg.Go(func() { plan, planErr = d.document(ctx, token, key, planSlug) })
	wg.Go(func() { asks, asksErr = d.answeredAsks(ctx, token, key) })
	wg.Wait()
	if err := cmp.Or(specErr, planErr, asksErr); err != nil {
		return Issue{}, err
	}
	issue.Spec, issue.HasSpec = spec.markdown, spec.present
	issue.Plan, issue.PlanVersion, issue.HasPlan = plan.markdown, plan.version, plan.present
	for _, doc := range []document{spec, plan} {
		if doc.present {
			issue.Approvals = append(issue.Approvals, doc.approval)
		}
	}
	issue.Approvals = append(issue.Approvals, asks...)
	return issue, nil
}

// document is one document of an issue as Issue reads it: its markdown and the version that
// markdown is, its approval, and whether the issue holds it at all.
type document struct {
	markdown string
	version  int
	approval Approval
	present  bool
}

// listLimit is the page Issue asks the issue's asks list for, within the 200 Dispatch's v2 lists
// take (api.maxListLimit). A server may answer fewer, and list steps by what each page held.
const listLimit = 100

// list reads every item of the v2 list at endpoint, whose query names what it lists: page by page,
// each at the offset of the items read so far, until it has read as many as the list's total. A
// page that answers no item before then is an error, as is every answer that is not 200, so a
// list is never taken for whole when it is not. what names the list in an error.
func (d Dispatch) list(ctx context.Context, endpoint, token, what string) ([]json.RawMessage, error) {
	var items []json.RawMessage
	for {
		var page struct {
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total"`
		}
		paged := endpoint + "&" + url.Values{"limit": {strconv.Itoa(listLimit)}, "offset": {strconv.Itoa(len(items))}}.Encode()
		switch status, err := d.get(ctx, paged, token, &page); {
		case err != nil:
			return nil, err
		case status != http.StatusOK:
			return nil, fmt.Errorf("dispatch answered %d for %s", status, what)
		}
		items = append(items, page.Items...)
		switch {
		case len(items) >= page.Total:
			return items, nil
		case len(page.Items) == 0:
			return nil, fmt.Errorf("dispatch answered no item at offset %d of %s, whose total is %d", len(items), what, page.Total)
		}
	}
}

// document reads the issue's document slug names, with its text and its approval, from the v2
// list of the issue's artifacts filtered to that slug. An issue holds at most one artifact under
// a slug (the artifacts table's unique issue key and slug), so the list's first page holds the
// whole of it, and the read names no limit: Dispatch refuses one past 20 with include=text, which
// renders each row whole (api.includedPageMax). A list that holds no row, or a row that holds no
// markdown (a file or an image under that name), is the issue holding no such document.
func (d Dispatch) document(ctx context.Context, token, key, slug string) (document, error) {
	what := fmt.Sprintf("the %s of issue %s", slug, key)
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	endpoint := strings.TrimSuffix(d.BaseURL, "/") + "/api/v2/issues/" + url.PathEscape(key) +
		"/artifacts?" + url.Values{"slug": {slug}, "include": {"text"}}.Encode()
	switch status, err := d.get(ctx, endpoint, token, &page); {
	case err != nil:
		return document{}, err
	case status != http.StatusOK:
		return document{}, fmt.Errorf("dispatch answered %d for %s", status, what)
	case len(page.Items) == 0:
		return document{}, nil
	}
	// Only these fields of the row are decoded: its name, its markdown and the version that
	// markdown is, and its approval as of its latest version (model.ArtifactApproval), with its
	// actor as Dispatch records it.
	var item struct {
		Name     string  `json:"name"`
		Markdown *string `json:"markdown"`
		Version  *int    `json:"version"`
		Approval *struct {
			State   string     `json:"state"`
			Version *int       `json:"version"`
			By      *Actor     `json:"by"`
			At      *time.Time `json:"at"`
			Reason  *string    `json:"reason"`
			AskID   *string    `json:"ask_id"`
		} `json:"approval"`
	}
	if err := json.Unmarshal(page.Items[0], &item); err != nil {
		return document{}, fmt.Errorf("dispatch's answer for %s could not be read: %w", what, err)
	}
	if item.Markdown == nil {
		return document{}, nil
	}
	doc := document{markdown: *item.Markdown, present: true, approval: Approval{Document: item.Name, State: "draft"}}
	if item.Version != nil {
		doc.version = *item.Version
	}
	if a := item.Approval; a != nil {
		doc.approval.State, doc.approval.By = a.State, a.By
		if a.Version != nil {
			doc.approval.Version = *a.Version
		}
		if a.At != nil {
			doc.approval.At = *a.At
		}
		if a.Reason != nil {
			doc.approval.Reason = *a.Reason
		}
		if a.AskID != nil {
			doc.approval.AskID = *a.AskID
		}
	}
	return doc, nil
}

// answeredAsks reads the issue's answered asks (GET /api/v2/issues/{key}/asks?state=answered)
// as approvals the issue records, each with its answer as Dispatch records it: the person it is
// the answer of, and the act naming the agent that gave it for them, where one did.
func (d Dispatch) answeredAsks(ctx context.Context, token, key string) ([]Approval, error) {
	what := "the answered asks of issue " + key
	items, err := d.list(ctx, strings.TrimSuffix(d.BaseURL, "/")+"/api/v2/issues/"+url.PathEscape(key)+
		"/asks?"+url.Values{"state": {"answered"}}.Encode(), token, what)
	if err != nil {
		return nil, err
	}
	answered := make([]Approval, 0, len(items))
	for _, raw := range items {
		// Only these fields of each ask are decoded: its state and question, the document
		// version an approval request covers, and its answer (model.AskAnswer) with when it
		// was given.
		var row struct {
			State    string `json:"state"`
			Question string `json:"question"`
			Approval *struct {
				Version int `json:"version"`
			} `json:"approval"`
			Answer *struct {
				Answer
				At time.Time `json:"at"`
			} `json:"answer"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, fmt.Errorf("dispatch's answer for %s could not be read: %w", what, err)
		}
		approval := Approval{Document: row.Question, State: row.State}
		if row.Answer != nil {
			approval.Answer, approval.At = &row.Answer.Answer, row.Answer.At
		}
		if row.Approval != nil {
			approval.Version = row.Approval.Version
		}
		answered = append(answered, approval)
	}
	return answered, nil
}

// Assignee is the person the issue key names is assigned to, "" for an issue nobody is: the
// broker lists a Legion pod's request for a shared secret in that person's Inbox, the pod's claim
// naming the issue (requests.Machine.Assignees). It reads the issue alone, one GET under the
// token Account reads, decodes its assignee and nothing else, and answers ErrNoIssue and every
// other failure as Issue does. A null assignee decodes as "".
func (d Dispatch) Assignee(ctx context.Context, key string) (string, error) {
	token, err := d.Account.Read()
	if err != nil {
		return "", err
	}
	var row struct {
		Assignee string `json:"assignee"`
	}
	if err := d.readIssue(ctx, issueURL(d.BaseURL, key), token, key, &row); err != nil {
		return "", err
	}
	return row.Assignee, nil
}

// issueURL is the address of the issue key names under baseURL.
func issueURL(baseURL, key string) string {
	return strings.TrimSuffix(baseURL, "/") + "/api/v1/issues/" + url.PathEscape(key)
}

// readIssue makes the one issue GET Issue and Assignee share, decoding into what each of them
// reads of it: a 404 is ErrNoIssue and every other answer that is not 200 an error.
func (d Dispatch) readIssue(ctx context.Context, endpoint, token, key string, into any) error {
	switch status, err := d.get(ctx, endpoint, token, into); {
	case err != nil:
		return err
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNoIssue, key)
	case status != http.StatusOK:
		return fmt.Errorf("dispatch answered %d for issue %s", status, key)
	}
	return nil
}

// Ask is what the judge reads of one ask: which issue it belongs to, whether it is answered,
// and the whole of the exchange a person decided — the question, the options it offered, and
// the answer's own author, options and text. The model is shown the question with the answer,
// since an answer's meaning is in the question it answers.
type Ask struct {
	// ID, IssueKey and State are the ask as Dispatch shows it. State is one of open,
	// answered and resolved (model.SearchAsk.State); the model reads it with the rest, and
	// a key's guidance says which it needs.
	ID, IssueKey, State string
	// Question is the ask's text, Options the labels it offered, AnsweredBy the login of
	// the person who answered, Selected the option labels they chose and Text what they
	// wrote. The last three are empty for an ask nobody has answered.
	Question   string
	Options    []string
	AnsweredBy string
	Selected   []string
	Text       string
}

// Ask reads one ask. A 404 is ErrNoAsk — an id Dispatch holds no ask for, which the model is
// shown as not found — and every other answer that is not 200 is an error, which hands the
// request to its person.
// It carries the token Account reads, asked for before the call, so a deployment whose token
// cannot be read makes no call at all.
func (d Dispatch) Ask(ctx context.Context, id string) (Ask, error) {
	token, err := d.Account.Read()
	if err != nil {
		return Ask{}, err
	}
	endpoint := strings.TrimSuffix(d.BaseURL, "/") + "/api/v1/asks/" + url.PathEscape(id)
	// Only these fields of the ask are decoded. The route answers the ask with its replies,
	// its edits, its followers and where its anchor stands (api.askRead), and the judge reads
	// none of that: an answer is the person's decision, and a thread under it is not.
	var row struct {
		Ask struct {
			ID       string  `json:"id"`
			IssueKey *string `json:"issue_key"`
			State    string  `json:"state"`
			Question string  `json:"question"`
			Options  []struct {
				Label string `json:"label"`
			} `json:"options"`
			Answer *struct {
				User     string   `json:"user"`
				Selected []string `json:"selected"`
				Text     *string  `json:"text"`
			} `json:"answer"`
		} `json:"ask"`
	}
	switch status, err := d.get(ctx, endpoint, token, &row); {
	case err != nil:
		return Ask{}, err
	case status == http.StatusNotFound:
		return Ask{}, fmt.Errorf("%w: %s", ErrNoAsk, id)
	case status != http.StatusOK:
		return Ask{}, fmt.Errorf("dispatch answered %d for ask %s", status, id)
	}
	ask := Ask{ID: row.Ask.ID, State: row.Ask.State, Question: row.Ask.Question}
	if row.Ask.IssueKey != nil {
		ask.IssueKey = *row.Ask.IssueKey
	}
	for _, option := range row.Ask.Options {
		ask.Options = append(ask.Options, option.Label)
	}
	if answer := row.Ask.Answer; answer != nil {
		ask.AnsweredBy, ask.Selected = answer.User, answer.Selected
		if answer.Text != nil {
			ask.Text = *answer.Text
		}
	}
	return ask, nil
}

// get makes one authorized GET and, on 200 alone, decodes as much of the answer as into names.
// It hands back whatever status came, so each caller decides for itself which of them is a
// failure; a call that was never answered, and a 200 whose body is past maxDispatchAnswer or is
// not the JSON into expects, is an error.
func (d Dispatch) get(ctx context.Context, endpoint, token string, into any) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, fmt.Errorf("the judge's Dispatch read could not be built: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	commit := d.Commit
	if commit == "" {
		commit = "(devel)"
	}
	request.Header.Set("User-Agent", "envoy-broker-judge/"+commit)
	client := d.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	answer, err := client.Do(request)
	if err != nil {
		return 0, fmt.Errorf("dispatch did not answer: %w", err)
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		// A refusal's body says nothing a run acts on. It is drained to the same bound
		// rather than read, so the connection goes back to the pool.
		_, _ = io.Copy(io.Discard, io.LimitReader(answer.Body, maxDispatchAnswer))
		return answer.StatusCode, nil
	}
	if err := json.NewDecoder(io.LimitReader(answer.Body, maxDispatchAnswer)).Decode(into); err != nil {
		return answer.StatusCode, fmt.Errorf("dispatch's answer could not be read: %w", err)
	}
	return answer.StatusCode, nil
}
