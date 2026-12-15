package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/xdgstate"
)

// ghKeyedWindow is how far back a run of a keyed write looks for what an earlier attempt of it
// made, and how long an attempt with no answer stays one to look for.
const ghKeyedWindow = 15 * time.Minute

// ghKeyedKeep is how long a session's journal keeps an attempt, and a journal no session wrote.
const ghKeyedKeep = 24 * time.Hour

// ghKeyedSettle is how long after an attempt's latest send a run of it again waits before it looks
// for what that send made: GitHub can answer a request of its own timeout (10 s) and make the
// comment, or the run, after that answer.
const ghKeyedSettle = 15 * time.Second

// ghKeyedLook is how long a run waits between looks.
const ghKeyedLook = 5 * time.Second

// ghKeyedLag is how long after an attempt's latest send a run of it keeps looking for what that
// send made before it sends again, since a run that sent again on the first list holding nothing
// would make the comment, or start the workflow, twice. The 79 s the bound is taken from is the
// lag this deployment measured on GitHub's list of a workflow's runs after a dispatch
// (`.github/scripts/dispatch-worker-image.sh`), which is this bound's own object for a dispatch
// and a borrowed one for a comment, whose list nobody has measured. It bounds how long the relay
// holds the agent's own gh, which waits for this answer.
const ghKeyedLag = 180 * time.Second

// ghKeyedSkew is the margin a look takes against GitHub's own clock: a comment or a run GitHub
// stamped a little before this box's reading of the send is still looked at.
const ghKeyedSkew = time.Minute

// ghKeyedJournalBound bounds a journal write made after gh has GitHub's answer, which gh's exit
// must not cut short (the relay's close waits for this handler).
const ghKeyedJournalBound = 10 * time.Second

// ghKeyedPages bounds the pages of comments a run reads for an earlier attempt's.
const ghKeyedPages = 10

// ghKeyedCommentsPage is how many comments a page of either read holds. GitHub's REST page of 100
// issue comments has measured about 13 KB a comment, which a page of 100 can take past the
// relay's read bound (ghRelayReplayBound).
const ghKeyedCommentsPage = 20

// ghCommentRuneBound is GitHub's bound on a comment's text, which it refuses a longer body with
// ("Body is too long (maximum is 65536 characters)").
const ghCommentRuneBound = 65536

// ghKeyedMarkerRunes is how many characters the marker a keyed comment ends with takes.
const ghKeyedMarkerRunes = len("\n\n<!-- legion-key: ") + 16 + len(" -->")

// ghIssueComments is the REST path of an issue's or a pull request's comments, holding its owner.
var ghIssueComments = regexp.MustCompile(`^/repos/([^/]+)/[^/]+/issues/[0-9]+/comments$`)

// ghAddCommentCall is the one call of addComment a run keys: of the variable `$input`, under no
// alias, which a query holds once. gh's own CommentCreate (`gh pr comment`, `gh issue comment`)
// sends that call.
var ghAddCommentCall = regexp.MustCompile(`addComment\s*\(\s*input\s*:\s*\$input\s*\)`)

// ghWorkflowDispatches is the REST path of a workflow's dispatch: the repository's path, and the
// workflow's id or file name.
var ghWorkflowDispatches = regexp.MustCompile(`^(/repos/[^/]+/[^/]+)/actions/workflows/([^/]+)/dispatches$`)

// ghRunsPage is how many runs a page of the run list holds: a page of 100 has measured about
// 13 KB a run, which takes a full page past the relay's read bound (ghRelayReplayBound).
const ghRunsPage = 20

// ghCommentEdgeNode is the one shape of an addComment answer a run rebuilds from the comment an
// earlier attempt made: commentEdge's node and some of its fields, which ghCommentNodeFields
// names. gh's own CommentCreate selects its url alone.
var ghCommentEdgeNode = regexp.MustCompile(`addComment\s*\(\s*input\s*:\s*\$input\s*\)\s*\{\s*commentEdge\s*\{\s*node\s*\{([^{}]*)\}\s*\}\s*\}`)

// ghCommentNodeFields are the fields of a comment ghCommentEdgeNode's node may select.
var ghCommentNodeFields = map[string]bool{"id": true, "url": true, "body": true, "createdAt": true, "databaseId": true}

// ghKeyedComments is the query that reads a subject's comments for an earlier attempt's, a page at
// a time, newest first: a page before the cursor $before, or the newest page where it is null.
const ghKeyedComments = `query LegionKeyedComments($id: ID!, $page: Int!, $before: String) { node(id: $id) { ` +
	`... on Issue { comments(last: $page, before: $before) { pageInfo { hasPreviousPage startCursor } nodes { id url body createdAt databaseId } } } ` +
	`... on PullRequest { comments(last: $page, before: $before) { pageInfo { hasPreviousPage startCursor } nodes { id url body createdAt databaseId } } } } }`

// errGhKeyedRead is a read of a keyed write's earlier attempt that did not reach GitHub, or whose
// answer was lost, cut at the read bound or could not be read.
var errGhKeyedRead = errors.New("the read did not reach GitHub, or its answer could not be read")

// errGhKeyedRefused is a GraphQL read of a keyed write's earlier attempt that GitHub refused, with
// an error of a type of its own (ghGraphQLRefused), as it answers its rate limit (RATE_LIMITED): a
// read again cannot change that until the limit resets, so the look ends at once.
var errGhKeyedRefused = errors.New("GitHub refused the read")

// ghGraphQLError is an error of a GraphQL answer. GitHub gives each error it answers for a type
// (FORBIDDEN, NOT_FOUND, RATE_LIMITED), and its own timeout none.
type ghGraphQLError struct {
	Type string `json:"type"`
}

// ghGraphQLRefused says whether errors are GitHub's refusal: there is one, and every one carries a
// type.
func ghGraphQLRefused(errors []ghGraphQLError) bool {
	for _, failure := range errors {
		if failure.Type == "" {
			return false
		}
	}
	return len(errors) > 0
}

// ghKeyedWrites is one agent session's journal of the comments and workflow dispatches `legion gh`
// relays, which GitHub takes no idempotency key for (REST `POST
// /repos/{owner}/{repo}/issues/{n}/comments`, GraphQL addComment, REST `POST
// /repos/{owner}/{repo}/actions/workflows/{id}/dispatches`): a write whose answer never reached
// gh cannot be told from one GitHub never took. Each write gets a key, the SHA-256 of the session,
// its target and its content, and each attempt of it an id of 16 random hex digits, which the
// write carries to GitHub. A comment's body ends with the hidden marker `<!-- legion-key: <id> -->`,
// which shows in the comment's raw markdown and carries nothing of the session, the issue or the
// text. A dispatch sends the id as the input request_id, where the workflow declares that input at
// the ref, and the workflow's run-name puts it in its run's title. The journal holds each key's
// attempts, each written before it is sent, and marks one answered once gh has an answer that says
// what GitHub did with it. While an attempt is being sent, its call holds a lock on it
// (lockAttempt), so two identical writes at the same moment are two attempts. A write whose
// earlier attempt has no answer and is held by no call keeps that attempt's id and first looks for
// what that attempt made (look): a comment carrying its marker, or a run of the workflow at the ref
// whose title holds its id. It answers gh with that instead of writing again. A write after an
// answered one is a deliberate second write: it gets an id of its own, so a run of it again never
// takes the first one's comment or run for its own.
//
// The journal is `<state home>/legion-gh/writes/<session>.json`, kept by the rules every store of
// `legion gh` holds (gh_state.go). A session with no id, or a state home that is not absolute, has
// none, and its writes are relayed as they are.
type ghKeyedWrites struct {
	dir, session string
	uid          int
	now          func() time.Time
	stderr       io.Writer
	// ownersDir is LEGION_GH_OWNERS_DIR, the GitHub App bundle the daemon writes from its
	// configured installations: a comment on a repository of an owner it holds no directory for
	// is relayed as the agent wrote it (ours).
	ownersDir string
	// opened runs in lockAttempt between the open of an attempt's lock file and its flock: nothing,
	// where a test ends another call.
	opened func()
}

func newGhKeyedWrites(env map[string]string, stderr io.Writer) *ghKeyedWrites {
	session := agentSession(env)
	base := xdgstate.StateHome(func(name string) string { return env[name] })
	if session == "" || !filepath.IsAbs(base) {
		return nil
	}
	return &ghKeyedWrites{dir: filepath.Join(base, "legion-gh", "writes"), session: session, uid: os.Getuid(), now: time.Now,
		stderr: stderr, ownersDir: env["LEGION_GH_OWNERS_DIR"], opened: func() {}}
}

// ours says whether owner is one this deployment holds a bundle for, by the rule `legion gh`
// routes every call with (ghroute.DirFor): the owner's directory under the bundle, lower-cased,
// read through any link, as a pod's Secret volume shows each owner as a link into its `..data`.
// So the owners keyed and the owners routed cannot differ. A name starting with a dot is no
// GitHub login, and the kubelet's own `..data` and `..<timestamp>` are none. A comment of any
// other repository carries no marker and goes out byte for byte as the agent wrote it: a marker
// shows in a comment's raw markdown, and a comment an outside reader is shown is sent as it was
// approved.
func (w *ghKeyedWrites) ours(owner string) bool {
	if owner == "" || w.ownersDir == "" || strings.HasPrefix(owner, ".") || strings.ContainsAny(owner, `/\`) {
		return false
	}
	_, err := ghroute.DirFor(w.ownersDir, strings.ToLower(owner), "")
	return err == nil
}

// ghKeyedWrite is one keyed write the relay is about to send.
type ghKeyedWrite struct {
	writes *ghKeyedWrites
	// key names the write in the journal, and attempt is its attempt: its id and when it was
	// last sent.
	key     string
	attempt ghKeyedAttempt
	// path is a REST post's comments path; subject and fields are a GraphQL addComment's subject
	// and the fields its answer's node selects.
	path, subject string
	fields        []string
	// earlier says the attempt was sent before, within ghKeyedWindow, and has no answer.
	earlier bool
	// seen is the head of the answer gh was given, up to ghRelayReplayBound, which a GraphQL
	// write reads to tell an addComment GitHub made from one it refused (made).
	seen bytes.Buffer
	// sending is the lock the call holds on its attempt while it sends it (lockAttempt), given
	// back by done.
	sending *os.File
	// dispatch is a keyed workflow dispatch's, and original the body the agent's gh sent for it,
	// which refused sends again where GitHub refuses the keyed one.
	dispatch *ghDispatch
	original []byte
}

// ghDispatch is a keyed workflow dispatch: the repository's REST path, the workflow's id or file
// name, the ref, and whether gh asked for the run's details in the answer (return_run_details).
type ghDispatch struct {
	repo, workflow, ref string
	details             bool
}

// ghKeyedJournal is a session's journal file: each key's attempts, oldest first; whether a
// workflow declares the input request_id at a ref, by ghWorkflowKey, as read within ghKeyedWindow;
// and the file of each workflow named by its id, by the repository's path and the workflow.
type ghKeyedJournal struct {
	Writes    map[string][]ghKeyedAttempt `json:"writes"`
	Workflows map[string]ghWorkflowRead   `json:"workflows,omitempty"`
	Paths     map[string]string           `json:"paths,omitempty"`
}

type ghKeyedAttempt struct {
	ID string `json:"id"`
	// First is when the attempt was first sent, which the look-back of every run of it starts at
	// (floor), and Sent when it was last sent, which the settle and the bound count from.
	First    time.Time `json:"first,omitempty"`
	Sent     time.Time `json:"sent"`
	Answered bool      `json:"answered"`
}

// floor is where every look of the attempt starts: its first send, less the margin for GitHub's
// own clock. It never follows a later send, so a run of the write that was cut short still leaves
// the comment, or the run, the first send made inside the next run's reading.
func (k *ghKeyedWrite) floor() time.Time {
	first := k.attempt.First
	if first.IsZero() {
		first = k.attempt.Sent
	}
	return first.Add(-ghKeyedSkew)
}

// ghWorkflowRead is a read of a workflow's file at a ref: when, and whether its workflow_dispatch
// declares the input request_id.
type ghWorkflowRead struct {
	Read      time.Time `json:"read"`
	RequestID bool      `json:"request_id"`
}

// prepare keys request, a POST gh sent for GitHub's API through r whose body ghRelayReplayable
// kept, where it is a comment on a repository of one of the deployment's own owners (ours), or a
// dispatch of a workflow that declares request_id: it journals the attempt and puts the attempt's
// id in the body. It answers nil, and leaves request as it was, for any other request, a comment
// of any other owner, a body it cannot read as one of those, a GraphQL document whose one
// unaliased addComment of `$input` it does not find, a text the marker would take past GitHub's
// bound, a dispatch whose workflow declares no request_id at its ref or that names one itself, and
// a session with no journal. A journal it cannot write, or a workflow it cannot read, is reported
// on stderr, and the write goes on unkeyed.
//
// A REST post names its owner in its path. A GraphQL addComment names a subject id alone, so the
// owner is the one the call itself routes to (ghCallOwner, as `gh pr comment` resolves it); a call
// that names no repository runs with GH_CONFIG_DIR, the default owner's directory, and takes that
// owner.
func (w *ghKeyedWrites) prepare(r *ghRelay, request *http.Request) *ghKeyedWrite {
	if w == nil || request.Method != http.MethodPost || !strings.EqualFold(request.URL.Hostname(), "api.github.com") || request.GetBody == nil {
		return nil
	}
	// The path decides before the body is read: gh's own reads are GraphQL POSTs too.
	comments := ghIssueComments.FindStringSubmatch(request.URL.Path)
	dispatch := ghWorkflowDispatches.FindStringSubmatch(request.URL.Path)
	if comments == nil && dispatch == nil && request.URL.Path != "/graphql" {
		return nil
	}
	owner := r.owner.call.owner
	if comments != nil {
		owner = comments[1]
	}
	if dispatch == nil && !w.ours(owner) {
		return nil
	}
	reader, err := request.GetBody()
	if err != nil {
		return nil
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil
	}
	write := &ghKeyedWrite{writes: w}
	var mark func() []byte
	switch {
	case comments != nil:
		write.path = request.URL.Path
		mark = write.readREST(body)
	case dispatch != nil:
		write.dispatch = &ghDispatch{repo: dispatch[1], workflow: dispatch[2]}
		mark = write.readDispatch(r, request, body)
	case bytes.Contains(body, []byte("addComment")):
		mark = write.readAddComment(body)
	}
	if mark == nil {
		return nil
	}
	if write.attempt, write.earlier, write.sending, err = w.begin(request.Context(), write.key); err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: the write could not be journaled, so a run of it again after a lost answer may make it twice: %v\n", err)
		return nil
	}
	marked := mark()
	if marked == nil {
		write.done()
		return nil
	}
	request.Body = io.NopCloser(bytes.NewReader(marked))
	request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(marked)), nil }
	request.ContentLength = int64(len(marked))
	request.Header.Set("Content-Length", strconv.Itoa(len(marked)))
	return write
}

// readREST reads body as a REST comment post, a JSON object whose "body" member is the comment's
// text, and keys the write by its path and that text. It answers what makes the body to send,
// with the text ended by the attempt's marker, or nil where body holds no such text.
func (k *ghKeyedWrite) readREST(body []byte) func() []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return nil
	}
	text, keyed := k.keyBy(fields, strings.ToLower(k.path))
	if !keyed {
		return nil
	}
	return func() []byte {
		if !k.end(fields, text) {
			return nil
		}
		marked, err := json.Marshal(fields)
		if err != nil {
			return nil
		}
		return marked
	}
}

// ghAddsOneComment says whether query holds one call of addComment, of the variable `$input` and
// under no alias: the one shape a run can rebuild an answer for. A query with another call, or
// with the call under an alias (`posted: addComment(…)`) or as a field of another name, is not
// one.
func ghAddsOneComment(query string) bool {
	calls := ghAddCommentCall.FindAllStringIndex(query, 2)
	if strings.Count(query, "addComment") != 1 || len(calls) != 1 {
		return false
	}
	before := strings.TrimRight(query[:calls[0][0]], " \t\n\r")
	return before == "" || !strings.ContainsAny(before[len(before)-1:], ":_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
}

// readAddComment is readREST for a GraphQL request whose query holds one unaliased addComment of
// the variable `$input` (ghAddCommentCall), which names the comment's subject and its text, and
// whose answer selects only fields of the comment the relay can rebuild (ghCommentEdgeNode): the
// write is keyed by its subject. Any other document is left as it is, since its answer could not
// be rebuilt in the shape it asked for, and a key would only hold a run of it again for nothing.
func (k *ghKeyedWrite) readAddComment(body []byte) func() []byte {
	var document map[string]json.RawMessage
	var query string
	if json.Unmarshal(body, &document) != nil || json.Unmarshal(document["query"], &query) != nil || !ghAddsOneComment(query) {
		return nil
	}
	var variables, input map[string]json.RawMessage
	if json.Unmarshal(document["variables"], &variables) != nil || json.Unmarshal(variables["input"], &input) != nil ||
		json.Unmarshal(input["subjectId"], &k.subject) != nil || k.subject == "" {
		return nil
	}
	if match := ghCommentEdgeNode.FindStringSubmatch(query); match != nil {
		k.fields = strings.FieldsFunc(match[1], func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' })
		for _, field := range k.fields {
			if !ghCommentNodeFields[field] {
				k.fields = nil
				break
			}
		}
	}
	if k.fields == nil {
		return nil
	}
	text, keyed := k.keyBy(input, k.subject)
	if !keyed {
		return nil
	}
	return func() []byte {
		if !k.end(input, text) {
			return nil
		}
		var err error
		if variables["input"], err = json.Marshal(input); err != nil {
			return nil
		}
		if document["variables"], err = json.Marshal(variables); err != nil {
			return nil
		}
		marked, err := json.Marshal(document)
		if err != nil {
			return nil
		}
		return marked
	}
}

// keyBy keys the write by the session, scope and the comment's text, fields' "body", and answers
// that text. It answers false where fields hold no text, and where the marker would take the text
// past GitHub's bound (ghCommentRuneBound), which would make GitHub refuse a comment it takes
// today.
func (k *ghKeyedWrite) keyBy(fields map[string]json.RawMessage, scope string) (string, bool) {
	var text string
	if json.Unmarshal(fields["body"], &text) != nil || text == "" ||
		utf8.RuneCountInString(text)+ghKeyedMarkerRunes > ghCommentRuneBound {
		return "", false
	}
	sum := sha256.Sum256([]byte(k.writes.session + "\x00" + scope + "\x00" + text))
	k.key = hex.EncodeToString(sum[:])
	return text, true
}

// end sets fields' "body" to text, the comment's text keyBy read, ended with the attempt's marker.
func (k *ghKeyedWrite) end(fields map[string]json.RawMessage, text string) bool {
	ended, err := json.Marshal(text + k.marker())
	if err != nil {
		return false
	}
	fields["body"] = ended
	return true
}

// marker is the hidden line a keyed comment's body ends with.
func (k *ghKeyedWrite) marker() string {
	return "\n\n<!-- legion-key: " + k.attempt.ID + " -->"
}

// begin answers the attempt of the write key to send, whether it was sent before, and the lock the
// call holds on it while it is sent (lockAttempt). It takes the key's oldest attempt that was sent
// within ghKeyedWindow, has no answer, and is held by no other call: that attempt's send was lost
// or cut short, so this run looks for what it made. An attempt another call holds is being sent at
// this moment, and is no lost one. Where no attempt is taken, the write is a new attempt with an id
// of its own, journaled beside the key's others, so two identical writes at the same moment are
// two writes. It is the one update that sweeps the journals of other sessions, so a write's answer
// takes the lock for its own journal alone.
func (w *ghKeyedWrites) begin(ctx context.Context, key string) (ghKeyedAttempt, bool, *os.File, error) {
	var attempt ghKeyedAttempt
	var sending *os.File
	earlier := false
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return attempt, false, nil, err
	}
	var lockErr error
	err := w.update(ctx, true, func(journal *ghKeyedJournal, now time.Time) {
		// An answered attempt, or one past the window, is never taken again: it goes, and with it
		// the journal keeps only the attempts a run of the write could still take.
		attempts := slices.DeleteFunc(journal.Writes[key], func(old ghKeyedAttempt) bool {
			return old.Answered || now.Sub(old.Sent) >= ghKeyedWindow
		})
		journal.Writes[key] = attempts
		for _, open := range attempts {
			if sending, lockErr = w.lockAttempt(open.ID); lockErr != nil || sending != nil {
				attempt, earlier = open, sending != nil
				return
			}
		}
		fresh := ghKeyedAttempt{ID: hex.EncodeToString(id), First: now, Sent: now}
		if sending, lockErr = w.lockAttempt(fresh.ID); lockErr == nil && sending == nil {
			lockErr = fmt.Errorf("the lock of a new attempt is held")
		}
		if lockErr == nil {
			attempt = fresh
			journal.Writes[key] = append(attempts, fresh)
		}
	})
	if err == nil {
		err = lockErr
	}
	if err != nil {
		if sending != nil {
			_ = sending.Close()
		}
		return ghKeyedAttempt{}, false, nil, err
	}
	return attempt, earlier, sending, nil
}

// lockAttempt takes, without waiting, the lock on the attempt id that a call holds while it sends
// that attempt: a flock on `<id>.sending` in the journal directory. It answers the lock's file, or
// nil where another call holds it. The kernel gives the lock back when its holder exits, so an
// attempt whose call was killed is held by no one. It runs only under the directory's lock (update),
// as does every removal of a lock file (the sweep), so the file it locks is the one its path names.
func (w *ghKeyedWrites) lockAttempt(id string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(w.dir, id+".sending"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	w.opened()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return file, nil
}

// done gives back the lock the write holds on its attempt, once its call has GitHub's answer or
// has given up on it. The journal holds the attempt's state by then, so a call that takes the
// attempt after done finds it answered, or open after a lost answer. It leaves the lock's file to
// the sweep (update): a file removed outside the directory's lock could be the one another call
// has just opened and is about to lock, while a third creates a new one and takes the same attempt.
func (k *ghKeyedWrite) done() {
	if k == nil || k.sending == nil {
		return
	}
	_ = k.sending.Close()
	k.sending = nil
}

// resending stamps the attempt as sent now, keeping its id and its first send: a run that looked
// for the comment an earlier send made and found none sends that attempt again, and the window,
// the settle and the bound of the next run count from this send, while its look-back still starts
// at the first send (floor). A failure is reported on stderr: the write still goes out, and the
// attempt keeps the time of its earlier send.
func (k *ghKeyedWrite) resending(ctx context.Context) {
	if err := k.writes.update(ctx, false, func(journal *ghKeyedJournal, now time.Time) {
		if ctx.Err() != nil {
			// The lock is taken even after cancellation (ghFlockContext), and a call that is
			// going away sends nothing to stamp.
			return
		}
		attempts := journal.Writes[k.key]
		for i, latest := range attempts {
			if latest.ID == k.attempt.ID && !latest.Answered {
				attempts[i].Sent = now
				k.attempt = attempts[i]
			}
		}
	}); err != nil {
		fmt.Fprintf(k.writes.stderr, "legion gh: this write's send could not be journaled, so a run of it again may look for it from the earlier send: %v\n", err)
	}
}

// observe keeps the head of the answer gh is given, up to the relay's read bound, for a GraphQL
// write, whose answer says whether GitHub made the comment (made).
func (k *ghKeyedWrite) observe(answer []byte) {
	if k == nil || k.subject == "" || k.seen.Len() >= ghRelayReplayBound {
		return
	}
	k.seen.Write(answer[:min(len(answer), ghRelayReplayBound-k.seen.Len())])
}

// settled says whether the answer gh was given says what GitHub did with the write, so the attempt
// is closed and a run of it again writes afresh with an id of its own. There are three outcomes:
//
//   - made: a 2xx for a REST post, and for a GraphQL addComment a 200 whose `data.addComment` is
//     not null;
//   - refused: a 4xx, and a GraphQL 200 whose `data.addComment` is null and whose every error
//     carries a `type`, as GitHub answers a mutation it refused (FORBIDDEN, NOT_FOUND). GitHub
//     made no comment, so the next run of the write posts at once and looks for nothing;
//   - unknown: a 5xx, an answer that was lost, and a GraphQL 200 whose errors carry no `type`,
//     which is GitHub's own timeout. The attempt stays open, so the next run of it looks for the
//     comment this one may have made.
func (k *ghKeyedWrite) settled(status int) bool {
	switch {
	case k.dispatch != nil:
		// An answer below 500 says what GitHub did with the dispatch: it started the run, or it
		// refused the dispatch and started none.
		return status < 500
	case status/100 == 4:
		return true
	case status/100 != 2:
		return false
	case k.subject == "":
		return true
	case status != http.StatusOK:
		return false
	}
	var answer struct {
		Data struct {
			AddComment json.RawMessage `json:"addComment"`
		} `json:"data"`
		Errors []ghGraphQLError `json:"errors"`
	}
	if json.Unmarshal(k.seen.Bytes(), &answer) != nil {
		return false
	}
	if len(answer.Data.AddComment) > 0 && string(answer.Data.AddComment) != "null" {
		return true
	}
	return ghGraphQLRefused(answer.Errors)
}

// answered marks the write's attempt answered, where GitHub's answer settled it (settled). A
// journal it cannot write is reported on the journal's stderr. Its ctx outlives gh, so a journal
// whose lock another `legion gh` holds is still written (ghKeyedJournalBound).
func (k *ghKeyedWrite) answered(ctx context.Context, status int) {
	if k == nil || !k.settled(status) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ghKeyedJournalBound)
	defer cancel()
	if err := k.writes.update(ctx, false, func(journal *ghKeyedJournal, _ time.Time) {
		attempts := journal.Writes[k.key]
		for i := range attempts {
			if attempts[i].ID == k.attempt.ID {
				attempts[i].Answered = true
			}
		}
	}); err != nil {
		fmt.Fprintf(k.writes.stderr, "legion gh: the write's answer could not be journaled, so a deliberate second write of it may be answered with this one: %v\n", err)
	}
}

// update changes the session's journal under the journal directory's lock: it reads the journal,
// drops the attempts sent and the workflow reads made before ghKeyedKeep, applies change and
// writes it whole. With sweep it also removes the journal of any other session no attempt has
// changed for ghKeyedKeep, and the lock file of any attempt no call holds (lockAttempt); a file it
// cannot remove is reported on stderr and the update stands, since the session's own journal is
// written by then.
func (w *ghKeyedWrites) update(ctx context.Context, sweep bool, change func(*ghKeyedJournal, time.Time)) error {
	return ghWithDirLock(ctx, w.dir, w.uid, func() error {
		name := w.session + ".json"
		journal := ghKeyedJournal{Writes: map[string][]ghKeyedAttempt{}}
		file, _, err := ghOpenPrivate(w.dir, name, w.uid)
		switch {
		case err == nil:
			data, readErr := io.ReadAll(io.LimitReader(file, 1<<20))
			file.Close()
			if readErr != nil || json.Unmarshal(data, &journal) != nil || journal.Writes == nil {
				journal = ghKeyedJournal{Writes: map[string][]ghKeyedAttempt{}}
			}
		case !os.IsNotExist(err):
			return err
		}
		if journal.Workflows == nil {
			journal.Workflows = map[string]ghWorkflowRead{}
		}
		if journal.Paths == nil {
			journal.Paths = map[string]string{}
		}
		now := w.now()
		for key, attempts := range journal.Writes {
			kept := slices.DeleteFunc(attempts, func(attempt ghKeyedAttempt) bool { return now.Sub(attempt.Sent) > ghKeyedKeep })
			if len(kept) == 0 {
				delete(journal.Writes, key)
			} else {
				journal.Writes[key] = kept
			}
		}
		for key, read := range journal.Workflows {
			if now.Sub(read.Read) > ghKeyedKeep {
				delete(journal.Workflows, key)
			}
		}
		change(&journal, now)
		data, err := json.Marshal(journal)
		if err != nil {
			return err
		}
		if err := ghReplaceFile(filepath.Join(w.dir, name), ".writes-", data); err != nil {
			return err
		}
		if !sweep {
			return nil
		}
		entries, err := os.ReadDir(w.dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if id, ok := strings.CutSuffix(entry.Name(), ".sending"); ok {
				if held, err := w.lockAttempt(id); err == nil && held != nil {
					if err := os.Remove(held.Name()); err != nil && !os.IsNotExist(err) {
						fmt.Fprintf(w.stderr, "legion gh: the lock of an attempt no call holds could not be removed: %v\n", err)
					}
					_ = held.Close()
				}
				continue
			}
			session, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || session == w.session || !sessionIDRule.MatchString(session) {
				continue
			}
			other, info, err := ghOpenPrivate(w.dir, entry.Name(), w.uid)
			if err != nil {
				continue
			}
			other.Close()
			if now.Sub(info.ModTime()) > ghKeyedKeep {
				if err := os.Remove(filepath.Join(w.dir, entry.Name())); err != nil && !os.IsNotExist(err) {
					fmt.Fprintf(w.stderr, "legion gh: a journal of a session that has ended could not be removed: %v\n", err)
				}
			}
		}
		return nil
	})
}

// recover answers gh, through w, with what an earlier attempt of the write made (look), and marks
// the write answered: nothing is sent again. The attempt made a comment carrying its marker, or a
// run of the workflow at the ref whose title holds its id. It reads with upstream's credential,
// each read counted as the call's (observe). It answers false where it answered nothing: the
// attempt was not sent before, GitHub holds nothing that carries its id, or the reads failed, which
// it reports on stderr. It then stamps the attempt as sent again (resending), and the write goes
// out.
func (k *ghKeyedWrite) recover(r *ghRelay, w http.ResponseWriter, upstream *http.Request) bool {
	if k == nil || !k.earlier {
		return false
	}
	status, answer, err := k.look(r, upstream)
	if upstream.Context().Err() != nil {
		// gh has gone away, so nothing of this call is sent: the attempt keeps the time of the
		// send that was made, which the next run of the write looks from.
		return false
	}
	if err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: could not read whether an earlier attempt of this write reached GitHub, so it is sent: %v\n", err)
	}
	if status == 0 {
		k.resending(upstream.Context())
		return false
	}
	k.seen.Reset()
	k.observe(answer)
	ghKeyedAnswer(w, status, answer)
	k.answered(upstream.Context(), status)
	return true
}

// look waits until the attempt's latest send is ghKeyedSettle old and looks for what that send
// made, then looks again every ghKeyedLook until it finds it or that send is ghKeyedLag old:
// GitHub's lists have lagged a write it had taken by as much as 79 s, and a write sent again in
// that window would be made twice. A read that did not reach GitHub, or that GitHub answered with
// a 5xx, is no answer, and is made again in the same way, since a lost answer and a failed read
// come from the same troubled moment of GitHub's. It answers the status and body gh is given in
// GitHub's place, or the status 0 where GitHub holds nothing carrying the attempt's id, with the
// error of the last read where it failed, and the error of a read GitHub refused at once: a 4xx,
// or a GraphQL answer whose every error carries a type (errGhKeyedRefused).
func (k *ghKeyedWrite) look(r *ghRelay, upstream *http.Request) (int, []byte, error) {
	read := k.recoverREST
	switch {
	case k.dispatch != nil:
		read = k.recoverDispatch
	case k.path == "":
		read = k.recoverGraphQL
	}
	for next := k.attempt.Sent.Add(ghKeyedSettle); ; next = k.writes.now().Add(ghKeyedLook) {
		if err := k.wait(upstream.Context(), next); err != nil {
			return 0, nil, err
		}
		status, answer, err := read(r, upstream)
		if status != 0 || err != nil && !ghKeyedReadAgain(err) {
			return status, answer, err
		}
		if !k.writes.now().Before(k.attempt.Sent.Add(ghKeyedLag)) {
			return 0, nil, err
		}
	}
}

// ghKeyedReadAgain says whether err, a keyed write's failed read, is one to make again: a read
// that did not reach GitHub or whose answer could not be read (errGhKeyedRead), or one GitHub
// answered with a 5xx.
func ghKeyedReadAgain(err error) bool {
	var status ghKeyedStatus
	return errors.Is(err, errGhKeyedRead) || errors.As(err, &status) && status >= http.StatusInternalServerError
}

// ghKeyedStatus is the status GitHub answered a keyed write's read with, where it is not 200.
type ghKeyedStatus int

func (s ghKeyedStatus) Error() string {
	return "GitHub answered " + strconv.Itoa(int(s))
}

// wait waits until until, or until ctx ends, which it answers.
func (k *ghKeyedWrite) wait(ctx context.Context, until time.Time) error {
	rest := until.Sub(k.writes.now())
	if rest <= 0 {
		return nil
	}
	return backoff.Sleep(ctx, rest)
}

// ghKeyedAnswer writes status and body, JSON where there is one, as the answer gh reads in place
// of GitHub's, and flushes it, so gh has the whole answer before the write is marked answered.
func ghKeyedAnswer(w http.ResponseWriter, status int, body []byte) {
	if len(body) > 0 {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
	w.WriteHeader(status)
	if len(body) > 0 {
		if _, err := w.Write(body); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	if err := http.NewResponseController(w).Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// readDispatch reads body as a dispatch of the workflow k.dispatch names, which prepare read from
// the request's path, a JSON object with the ref and the inputs, and keys the write by the
// repository, the workflow, the ref and the inputs, where the workflow declares the input
// request_id at the ref (declares) and the inputs name none themselves. It answers what makes the
// body to send, with request_id the attempt's id, or nil: a dispatch it does not key is sent as it
// is, since GitHub refuses one that carries an input its workflow does not declare.
func (k *ghKeyedWrite) readDispatch(r *ghRelay, request *http.Request, body []byte) func() []byte {
	var document map[string]json.RawMessage
	var ref string
	if json.Unmarshal(body, &document) != nil || json.Unmarshal(document["ref"], &ref) != nil || ref == "" {
		return nil
	}
	inputs := map[string]json.RawMessage{}
	if raw := document["inputs"]; len(raw) > 0 && string(raw) != "null" && json.Unmarshal(raw, &inputs) != nil {
		return nil
	}
	if _, named := inputs["request_id"]; named {
		return nil
	}
	dispatch := k.dispatch
	dispatch.ref = ref
	_ = json.Unmarshal(document["return_run_details"], &dispatch.details)
	declared, err := k.writes.declares(r, request, dispatch)
	if err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: could not read whether the workflow takes a request_id, so the dispatch is sent with no key: %v\n", err)
		return nil
	}
	if !declared {
		return nil
	}
	canonical, err := json.Marshal(inputs)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256([]byte(k.writes.session + "\x00" + strings.ToLower(dispatch.repo) + "\x00" + dispatch.workflow + "\x00" + ref + "\x00" + string(canonical)))
	k.key, k.original = hex.EncodeToString(sum[:]), body
	return func() []byte {
		var err error
		if inputs["request_id"], err = json.Marshal(k.attempt.ID); err != nil {
			return nil
		}
		if document["inputs"], err = json.Marshal(inputs); err != nil {
			return nil
		}
		keyed, err := json.Marshal(document)
		if err != nil {
			return nil
		}
		return keyed
	}
}

// ghWorkflowKey names a dispatch's workflow at its ref in the journal.
func ghWorkflowKey(dispatch *ghDispatch) string {
	return strings.ToLower(dispatch.repo) + "/" + dispatch.workflow + "@" + dispatch.ref
}

// declares says whether dispatch's workflow declares the input request_id at its ref. A read of
// the last ghKeyedWindow, kept in the journal, answers it; otherwise it reads the workflow's file
// at the ref (`GET /repos/{owner}/{repo}/contents/{path}?ref=`), and keeps what it read. A workflow
// the dispatch names by its id is first read for its file's path (`GET
// /repos/{owner}/{repo}/actions/workflows/{id}`) once, which the journal keeps as well. A 422 to a
// keyed dispatch drops the kept read (refused).
func (w *ghKeyedWrites) declares(r *ghRelay, upstream *http.Request, dispatch *ghDispatch) (bool, error) {
	key, workflow := ghWorkflowKey(dispatch), strings.ToLower(dispatch.repo)+"/"+dispatch.workflow
	var kept *bool
	var path string
	if err := w.update(upstream.Context(), false, func(journal *ghKeyedJournal, now time.Time) {
		if read, found := journal.Workflows[key]; found && now.Sub(read.Read) < ghKeyedWindow {
			kept = &read.RequestID
		}
		path = journal.Paths[workflow]
	}); err != nil {
		return false, err
	}
	if kept != nil {
		return *kept, nil
	}
	if path == "" && (strings.HasSuffix(dispatch.workflow, ".yml") || strings.HasSuffix(dispatch.workflow, ".yaml")) {
		path = ".github/workflows/" + dispatch.workflow
	}
	if path == "" {
		body, err := ghKeyedRead(r, upstream, http.MethodGet, dispatch.repo+"/actions/workflows/"+dispatch.workflow, nil)
		if err != nil {
			return false, err
		}
		var read struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(body, &read) != nil || read.Path == "" {
			return false, errGhKeyedRead
		}
		path = read.Path
	}
	body, err := ghKeyedRead(r, upstream, http.MethodGet,
		dispatch.repo+"/contents/"+strings.ReplaceAll(url.PathEscape(path), "%2F", "/")+"?ref="+url.QueryEscape(dispatch.ref), nil)
	if err != nil {
		return false, err
	}
	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if json.Unmarshal(body, &file) != nil || file.Encoding != "base64" {
		return false, errGhKeyedRead
	}
	text, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil {
		return false, errGhKeyedRead
	}
	declared := ghDeclaresRequestID(text)
	err = w.update(upstream.Context(), false, func(journal *ghKeyedJournal, now time.Time) {
		journal.Workflows[key] = ghWorkflowRead{Read: now, RequestID: declared}
		journal.Paths[workflow] = path
	})
	return declared, err
}

// refusedForKey says whether status is a 422 to a keyed dispatch. GitHub answers 422 to a dispatch
// carrying an input its workflow does not declare, which the relay's request_id is where its kept
// read of the workflow has gone stale, and to other faults of the dispatch the relay cannot tell
// from that one, so it treats every such 422 as possibly its key's (refused).
func (k *ghKeyedWrite) refusedForKey(status int) bool {
	return k != nil && k.dispatch != nil && status == http.StatusUnprocessableEntity
}

// refused answers a 422 to a keyed dispatch (refusedForKey), whose send started no run. It drops
// the kept read of the workflow, marks the attempt answered, and sends the agent's own body once,
// unkeyed, answering with GitHub's answer to it, which the relay gives gh in place of the 422:
// where the key caused the 422 the dispatch goes through, and where the agent's own dispatch did,
// GitHub answers it again. A send of its own that fails before GitHub answers ends the handler,
// as the relay ends it for a transport failure of its own: that send may have reached GitHub, and
// gh must see the call fail rather than a 422 that may name an input the agent never wrote.
func (k *ghKeyedWrite) refused(r *ghRelay, upstream *http.Request) *http.Response {
	if err := k.writes.update(upstream.Context(), false, func(journal *ghKeyedJournal, _ time.Time) {
		delete(journal.Workflows, ghWorkflowKey(k.dispatch))
	}); err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: the workflow's read could not be dropped from the journal: %v\n", err)
	}
	k.answered(upstream.Context(), http.StatusUnprocessableEntity)
	request, err := http.NewRequestWithContext(upstream.Context(), http.MethodPost, upstream.URL.String(), bytes.NewReader(k.original))
	if err != nil {
		r.failed(upstream, err)
		panic(http.ErrAbortHandler)
	}
	request.Header = upstream.Header.Clone()
	request.Header.Set("Content-Length", strconv.Itoa(len(k.original)))
	request.ContentLength = int64(len(k.original))
	response, err := r.transport.RoundTrip(request)
	r.owner.call.observe(r.kind, request, response, err)
	if err != nil {
		r.failed(request, err)
		panic(http.ErrAbortHandler)
	}
	return response
}

// ghDeclaresRequestID says whether workflow, a workflow file, declares the input request_id under
// `on.workflow_dispatch.inputs`. A file that does not parse declares none.
func ghDeclaresRequestID(workflow []byte) bool {
	var document yaml.Node
	if yaml.Unmarshal(workflow, &document) != nil || len(document.Content) != 1 {
		return false
	}
	node := document.Content[0]
	for _, name := range []string{"on", "workflow_dispatch", "inputs", "request_id"} {
		if node = ghYAMLMember(node, name); node == nil {
			return false
		}
	}
	return true
}

// ghYAMLMember is the value of mapping's member name, or nil where mapping is no mapping or holds
// no such member.
func ghYAMLMember(mapping *yaml.Node, name string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == name {
			return mapping.Content[i+1]
		}
	}
	return nil
}

// recoverDispatch looks once for the run the attempt's dispatch made: it lists the workflow's
// dispatched runs at the ref created since the attempt's send less the clock margin, a page of
// ghRunsPage at a time, and takes the lowest run whose title holds the attempt's id, the
// workflow's run-name putting it there. look waits and looks again. It answers the status and body
// GitHub answers a dispatch with: 200 with the run's id and URLs where gh asked for them, else
// 204; or status 0 where no run holds the id.
func (k *ghKeyedWrite) recoverDispatch(r *ghRelay, upstream *http.Request) (int, []byte, error) {
	branch := strings.TrimPrefix(strings.TrimPrefix(k.dispatch.ref, "refs/heads/"), "refs/tags/")
	created := ">=" + k.floor().UTC().Format(time.RFC3339)
	type run struct {
		ID           int64  `json:"id"`
		DisplayTitle string `json:"display_title"`
		URL          string `json:"url"`
		HTMLURL      string `json:"html_url"`
	}
	var found *run
	for page := 1; page <= ghKeyedPages; page++ {
		query := url.Values{"event": {"workflow_dispatch"}, "branch": {branch}, "created": {created},
			"per_page": {strconv.Itoa(ghRunsPage)}, "page": {strconv.Itoa(page)}}
		body, err := ghKeyedRead(r, upstream, http.MethodGet, k.dispatch.repo+"/actions/workflows/"+k.dispatch.workflow+"/runs?"+query.Encode(), nil)
		if err != nil {
			return 0, nil, err
		}
		var listed struct {
			Runs []run `json:"workflow_runs"`
		}
		if json.Unmarshal(body, &listed) != nil {
			return 0, nil, errGhKeyedRead
		}
		for i, candidate := range listed.Runs {
			if strings.Contains(candidate.DisplayTitle, k.attempt.ID) && (found == nil || candidate.ID < found.ID) {
				found = &listed.Runs[i]
			}
		}
		if len(listed.Runs) < ghRunsPage {
			break
		}
	}
	switch {
	case found == nil:
		return 0, nil, nil
	case !k.dispatch.details:
		return http.StatusNoContent, nil, nil
	}
	answer, err := json.Marshal(struct {
		ID      int64  `json:"workflow_run_id"`
		URL     string `json:"run_url"`
		HTMLURL string `json:"html_url"`
	}{found.ID, found.URL, found.HTMLURL})
	return http.StatusOK, answer, err
}

// recoverREST reads the issue's comments updated since the attempt's send, less the clock margin
// (ghKeyedSkew), a page at a time, and answers the one whose body ends with the attempt's marker,
// as GitHub wrote it, or the status 0 where none holds it.
func (k *ghKeyedWrite) recoverREST(r *ghRelay, upstream *http.Request) (int, []byte, error) {
	since := k.floor().UTC().Format(time.RFC3339)
	marker := k.marker()
	for page := 1; page <= ghKeyedPages; page++ {
		query := url.Values{"since": {since}, "per_page": {strconv.Itoa(ghKeyedCommentsPage)}, "page": {strconv.Itoa(page)}}
		body, err := ghKeyedRead(r, upstream, http.MethodGet, k.path+"?"+query.Encode(), nil)
		if err != nil {
			return 0, nil, err
		}
		var comments []json.RawMessage
		if json.Unmarshal(body, &comments) != nil {
			return 0, nil, errGhKeyedRead
		}
		for _, comment := range comments {
			var fields struct {
				Body string `json:"body"`
			}
			if json.Unmarshal(comment, &fields) == nil && strings.HasSuffix(fields.Body, marker) {
				return http.StatusCreated, comment, nil
			}
		}
		if len(comments) < ghKeyedCommentsPage {
			return 0, nil, nil
		}
	}
	return 0, nil, nil
}

// recoverGraphQL reads the subject's comments (ghKeyedComments), a page of ghKeyedCommentsPage at
// a time and newest first, back to the attempt's first send less the clock margin, and answers the
// addComment answer of the one whose body ends with the attempt's marker, its node holding the
// fields the mutation selected, or the status 0 where there is none. A keyed mutation selects only
// fields it can rebuild (readAddComment).
func (k *ghKeyedWrite) recoverGraphQL(r *ghRelay, upstream *http.Request) (int, []byte, error) {
	oldest := k.floor()
	marker := k.marker()
	before := ""
	for page := 1; page <= ghKeyedPages; page++ {
		variables := map[string]any{"id": k.subject, "page": ghKeyedCommentsPage}
		if before != "" {
			variables["before"] = before
		}
		request, err := json.Marshal(map[string]any{"query": ghKeyedComments, "variables": variables})
		if err != nil {
			return 0, nil, err
		}
		body, err := ghKeyedRead(r, upstream, http.MethodPost, "/graphql", request)
		if err != nil {
			return 0, nil, err
		}
		var answer struct {
			Data struct {
				Node struct {
					Comments struct {
						PageInfo struct {
							HasPreviousPage bool   `json:"hasPreviousPage"`
							StartCursor     string `json:"startCursor"`
						} `json:"pageInfo"`
						Nodes []map[string]json.RawMessage `json:"nodes"`
					} `json:"comments"`
				} `json:"node"`
			} `json:"data"`
			Errors []ghGraphQLError `json:"errors"`
		}
		switch {
		case json.Unmarshal(body, &answer) != nil:
			return 0, nil, errGhKeyedRead
		case ghGraphQLRefused(answer.Errors):
			return 0, nil, errGhKeyedRefused
		case len(answer.Errors) > 0:
			return 0, nil, errGhKeyedRead
		}
		comments := answer.Data.Node.Comments
		older := false
		for _, node := range comments.Nodes {
			var text string
			var created time.Time
			if json.Unmarshal(node["body"], &text) != nil || json.Unmarshal(node["createdAt"], &created) != nil {
				continue
			}
			if created.Before(oldest) {
				older = true
				continue
			}
			if strings.HasSuffix(text, marker) {
				return http.StatusOK, k.addCommentAnswer(node), nil
			}
		}
		if older || !comments.PageInfo.HasPreviousPage || comments.PageInfo.StartCursor == "" {
			return 0, nil, nil
		}
		before = comments.PageInfo.StartCursor
	}
	return 0, nil, nil
}

// addCommentAnswer is the answer an addComment of the comment node makes, holding the fields the
// mutation selected.
func (k *ghKeyedWrite) addCommentAnswer(node map[string]json.RawMessage) []byte {
	var built bytes.Buffer
	built.WriteString(`{"data":{"addComment":{"commentEdge":{"node":{`)
	for i, field := range k.fields {
		if i > 0 {
			built.WriteByte(',')
		}
		name, _ := json.Marshal(field)
		built.Write(name)
		built.WriteByte(':')
		built.Write(node[field])
	}
	built.WriteString(`}}}}}`)
	return built.Bytes()
}

// ghKeyedRead sends one of a keyed write's own reads to GitHub's API through r's transport, with
// upstream's credential and headers, counts it as the call's, and answers its body where GitHub
// answered 200. It answers errGhKeyedRead where the read did not reach GitHub, its answer could
// not be read or its answer is past the relay's read bound, and the status GitHub answered
// otherwise (ghKeyedStatus).
func ghKeyedRead(r *ghRelay, upstream *http.Request, method, target string, body []byte) ([]byte, error) {
	request, err := http.NewRequestWithContext(upstream.Context(), method, "https://"+upstream.URL.Host+target, bytes.NewReader(body))
	if err != nil {
		return nil, errGhKeyedRead
	}
	for _, name := range []string{"Authorization", "User-Agent", "X-Github-Api-Version", "Accept"} {
		if value := upstream.Header.Get(name); value != "" {
			request.Header.Set(name, value)
		}
	}
	if request.Header.Get("Accept") == "" {
		request.Header.Set("Accept", "application/vnd.github+json")
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := r.transport.RoundTrip(request)
	r.owner.call.observe(r.kind, request, response, err)
	if err != nil {
		return nil, errGhKeyedRead
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, ghRelayReplayBound+1))
	if err != nil || len(read) > ghRelayReplayBound {
		return nil, errGhKeyedRead
	}
	if response.StatusCode != http.StatusOK {
		return nil, ghKeyedStatus(response.StatusCode)
	}
	return read, nil
}
