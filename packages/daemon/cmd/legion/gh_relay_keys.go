package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/xdgstate"
)

// ghKeyedWindow is how far back a run of a keyed write looks for what an earlier attempt of it
// made, and how long an attempt with no answer stays one to look for.
const ghKeyedWindow = 15 * time.Minute

// ghKeyedKeep is how long a session's journal keeps an attempt, and a journal no session wrote.
const ghKeyedKeep = 24 * time.Hour

// ghKeyedPages bounds the pages of an issue's comments a run reads for an earlier attempt's.
const ghKeyedPages = 10

// ghIssueComments is the REST path of an issue's or a pull request's comments.
var ghIssueComments = regexp.MustCompile(`^/repos/[^/]+/[^/]+/issues/[0-9]+/comments$`)

// ghCommentEdgeNode is the one shape of an addComment answer a run rebuilds from the comment an
// earlier attempt made: commentEdge's node and some of its fields, which ghCommentNodeFields
// names. gh's own CommentCreate (`gh pr comment`, `gh issue comment`) selects its url alone.
var ghCommentEdgeNode = regexp.MustCompile(`addComment\s*\(\s*input\s*:\s*\$input\s*\)\s*\{\s*commentEdge\s*\{\s*node\s*\{([^{}]*)\}\s*\}\s*\}`)

// ghCommentNodeFields are the fields of a comment ghCommentEdgeNode's node may select.
var ghCommentNodeFields = map[string]bool{"id": true, "url": true, "body": true, "createdAt": true, "databaseId": true}

// ghKeyedComments is the query that reads a subject's newest comments for an earlier attempt's.
const ghKeyedComments = `query LegionKeyedComments($id: ID!) { node(id: $id) { ` +
	`... on Issue { comments(last: 100) { nodes { id url body createdAt databaseId } } } ` +
	`... on PullRequest { comments(last: 100) { nodes { id url body createdAt databaseId } } } } }`

// errGhKeyedRead is a read of a keyed write's earlier attempt that did not reach GitHub, or whose
// answer was lost or could not be read.
var errGhKeyedRead = errors.New("the read did not reach GitHub, or its answer could not be read")

// ghKeyedWrites is one agent session's journal of the comments `legion gh` relays, which GitHub
// takes no idempotency key for (REST `POST /repos/{owner}/{repo}/issues/{n}/comments`, GraphQL
// addComment): a write whose answer never reached gh cannot be told from one GitHub never took.
// Each write gets a key, the SHA-256 of the session, its issue (the REST path, or GraphQL's
// subject) and its body, and each attempt of it an id of 16 random hex digits. The body ends with
// the hidden marker `<!-- legion-key: <id> -->`, which shows in the comment's raw markdown and
// carries nothing of the session, the issue or the text. The journal holds each key's latest
// attempt, written before the write is sent, and marks it answered once gh has GitHub's whole
// answer. A write whose earlier attempt has no answer keeps that attempt's id and first reads the
// comments of the last ghKeyedWindow for one carrying its marker, and answers gh with that one
// instead of writing again. A write after an answered one is a deliberate second post: it gets an
// id of its own, so a run of it again never takes the first one's comment for its own.
//
// The journal is `<state home>/legion-gh/writes/<session>.json`, kept by the rules every store of
// `legion gh` holds (gh_state.go). A session with no id, or a state home that is not absolute, has
// none, and its writes are relayed as they are.
type ghKeyedWrites struct {
	dir, session string
	uid          int
	now          func() time.Time
}

func newGhKeyedWrites(env map[string]string) *ghKeyedWrites {
	session := agentSession(env)
	base := xdgstate.StateHome(func(name string) string { return env[name] })
	if session == "" || !filepath.IsAbs(base) {
		return nil
	}
	return &ghKeyedWrites{dir: filepath.Join(base, "legion-gh", "writes"), session: session, uid: os.Getuid(), now: time.Now}
}

// ghKeyedWrite is one keyed comment the relay is about to send.
type ghKeyedWrite struct {
	writes *ghKeyedWrites
	// key names the write in the journal, and attempt is its attempt: its id and when it was
	// first sent.
	key     string
	attempt ghKeyedAttempt
	// path is a REST post's comments path; subject and fields are a GraphQL addComment's subject
	// and the fields its answer's node selects.
	path, subject string
	fields        []string
	// earlier says the attempt was sent before, within ghKeyedWindow, and has no answer.
	earlier bool
}

// ghKeyedJournal is a session's journal file: each key's latest attempt.
type ghKeyedJournal struct {
	Writes map[string]ghKeyedAttempt `json:"writes"`
}

type ghKeyedAttempt struct {
	ID       string    `json:"id"`
	Sent     time.Time `json:"sent"`
	Answered bool      `json:"answered"`
}

// prepare keys request, a POST gh sent for GitHub's API whose body ghRelayReplayable kept, where it
// is a comment: it journals the attempt and ends the comment's body with the attempt's marker. It
// answers nil, and leaves request as it was, for any other request, a body it cannot read as a
// comment, a GraphQL addComment whose input is no `$input` variable, and a session with no journal.
// A journal it cannot write is reported on stderr, and the write goes on unkeyed.
func (w *ghKeyedWrites) prepare(request *http.Request, stderr io.Writer) *ghKeyedWrite {
	if w == nil || request.Method != http.MethodPost || !strings.EqualFold(request.URL.Hostname(), "api.github.com") || request.GetBody == nil {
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
	case ghIssueComments.MatchString(request.URL.Path):
		write.path = request.URL.Path
		mark = write.readREST(body)
	case request.URL.Path == "/graphql":
		mark = write.readAddComment(body)
	}
	if mark == nil {
		return nil
	}
	if write.attempt, write.earlier, err = w.begin(request.Context(), write.key); err != nil {
		fmt.Fprintf(stderr, "legion gh: the comment could not be journaled, so a run of it again after a lost answer may post it twice: %v\n", err)
		return nil
	}
	marked := mark()
	if marked == nil {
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
	if json.Unmarshal(body, &fields) != nil || !k.keyBy(fields, strings.ToLower(k.path)) {
		return nil
	}
	return func() []byte {
		if !k.end(fields) {
			return nil
		}
		marked, err := json.Marshal(fields)
		if err != nil {
			return nil
		}
		return marked
	}
}

// readAddComment is readREST for a GraphQL request whose query is an addComment of the variable
// `$input`, which names the comment's subject and its text: the write is keyed by its subject.
func (k *ghKeyedWrite) readAddComment(body []byte) func() []byte {
	var document map[string]json.RawMessage
	var query string
	if json.Unmarshal(body, &document) != nil || json.Unmarshal(document["query"], &query) != nil || !strings.Contains(query, "addComment") {
		return nil
	}
	var variables, input map[string]json.RawMessage
	if json.Unmarshal(document["variables"], &variables) != nil || json.Unmarshal(variables["input"], &input) != nil ||
		json.Unmarshal(input["subjectId"], &k.subject) != nil || k.subject == "" || !k.keyBy(input, k.subject) {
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
	return func() []byte {
		if !k.end(input) {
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

// keyBy keys the write by the session, scope and the comment's text, fields' "body". It answers
// false where fields hold no text.
func (k *ghKeyedWrite) keyBy(fields map[string]json.RawMessage, scope string) bool {
	var text string
	if json.Unmarshal(fields["body"], &text) != nil || text == "" {
		return false
	}
	sum := sha256.Sum256([]byte(k.writes.session + "\x00" + scope + "\x00" + text))
	k.key = hex.EncodeToString(sum[:])
	return true
}

// end ends the comment's text, fields' "body", with the attempt's marker.
func (k *ghKeyedWrite) end(fields map[string]json.RawMessage) bool {
	var text string
	if json.Unmarshal(fields["body"], &text) != nil {
		return false
	}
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

// begin answers the attempt of the write key to send, and whether it was sent before: the key's
// latest attempt, where it was sent within ghKeyedWindow and has no answer, else a new attempt
// with an id of its own, journaled in its place.
func (w *ghKeyedWrites) begin(ctx context.Context, key string) (ghKeyedAttempt, bool, error) {
	var attempt ghKeyedAttempt
	earlier := false
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return attempt, false, err
	}
	err := w.update(ctx, func(journal *ghKeyedJournal, now time.Time) {
		latest, found := journal.Writes[key]
		if earlier = found && latest.ID != "" && !latest.Answered && now.Sub(latest.Sent) < ghKeyedWindow; earlier {
			attempt = latest
			return
		}
		attempt = ghKeyedAttempt{ID: hex.EncodeToString(id), Sent: now}
		journal.Writes[key] = attempt
	})
	return attempt, earlier, err
}

// answered marks the write's attempt answered: gh has GitHub's whole answer, of a status below
// 500, which says whether GitHub made the comment. A 5xx says nothing of that, so the attempt
// stays one with no answer. A journal it cannot write is reported on stderr.
func (k *ghKeyedWrite) answered(ctx context.Context, status int, stderr io.Writer) {
	if k == nil || status >= http.StatusInternalServerError {
		return
	}
	if err := k.writes.update(ctx, func(journal *ghKeyedJournal, _ time.Time) {
		if latest := journal.Writes[k.key]; latest.ID == k.attempt.ID {
			latest.Answered = true
			journal.Writes[k.key] = latest
		}
	}); err != nil {
		fmt.Fprintf(stderr, "legion gh: the comment's answer could not be journaled, so a deliberate second post of it may be answered with this one: %v\n", err)
	}
}

// update changes the session's journal under the journal directory's lock: it reads the journal,
// drops the attempts older than ghKeyedKeep, applies change and writes it whole. It also removes
// the journal of any other session no attempt has changed for ghKeyedKeep.
func (w *ghKeyedWrites) update(ctx context.Context, change func(*ghKeyedJournal, time.Time)) error {
	return ghWithDirLock(ctx, w.dir, w.uid, func() error {
		name := w.session + ".json"
		journal := ghKeyedJournal{Writes: map[string]ghKeyedAttempt{}}
		file, _, err := ghOpenPrivate(w.dir, name, w.uid)
		switch {
		case err == nil:
			data, readErr := io.ReadAll(io.LimitReader(file, 1<<20))
			file.Close()
			if readErr != nil || json.Unmarshal(data, &journal) != nil || journal.Writes == nil {
				journal = ghKeyedJournal{Writes: map[string]ghKeyedAttempt{}}
			}
		case !os.IsNotExist(err):
			return err
		}
		now := w.now()
		for key, attempt := range journal.Writes {
			if now.Sub(attempt.Sent) > ghKeyedKeep {
				delete(journal.Writes, key)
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
		entries, err := os.ReadDir(w.dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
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
					return err
				}
			}
		}
		return nil
	})
}

// recover answers gh, through w, with the comment an earlier attempt of the write made, where the
// attempt was sent before with no answer and GitHub holds a comment of the last ghKeyedWindow that
// carries its marker, and marks the write answered: nothing is sent again. It reads those comments
// with upstream's credential, each read counted as the call's (observe). It answers false where it
// answered nothing: the attempt was not sent before, GitHub holds no such comment, or the read
// failed, which it reports on stderr, and the write is then sent.
func (k *ghKeyedWrite) recover(r *ghRelay, w http.ResponseWriter, upstream *http.Request) bool {
	if k == nil || !k.earlier {
		return false
	}
	var answer []byte
	var err error
	if k.path != "" {
		answer, err = k.recoverREST(r, upstream)
	} else {
		answer, err = k.recoverGraphQL(r, upstream)
	}
	if err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: could not read whether an earlier post of this comment reached GitHub, so it is posted: %v\n", err)
		return false
	}
	if answer == nil {
		return false
	}
	status := http.StatusOK
	if k.path != "" {
		status = http.StatusCreated
	}
	ghKeyedAnswer(w, status, answer)
	k.answered(upstream.Context(), status, r.owner.stderr)
	return true
}

// ghKeyedAnswer writes status and body, JSON, as the answer gh reads in place of GitHub's.
func ghKeyedAnswer(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// recoverREST reads the issue's comments updated within ghKeyedWindow, a page of 100 at a time,
// and answers the one whose body ends with the attempt's marker, as GitHub wrote it, or nil.
func (k *ghKeyedWrite) recoverREST(r *ghRelay, upstream *http.Request) ([]byte, error) {
	since := k.writes.now().Add(-ghKeyedWindow).UTC().Format(time.RFC3339)
	for page := 1; page <= ghKeyedPages; page++ {
		query := url.Values{"since": {since}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		body, err := ghKeyedRead(r, upstream, http.MethodGet, k.path+"?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var comments []json.RawMessage
		if json.Unmarshal(body, &comments) != nil {
			return nil, errGhKeyedRead
		}
		for _, comment := range comments {
			var fields struct {
				Body string `json:"body"`
			}
			if json.Unmarshal(comment, &fields) == nil && strings.HasSuffix(fields.Body, k.marker()) {
				return comment, nil
			}
		}
		if len(comments) < 100 {
			return nil, nil
		}
	}
	return nil, nil
}

// recoverGraphQL reads the subject's newest 100 comments (ghKeyedComments) and answers the
// addComment answer of the one created within ghKeyedWindow whose body ends with the attempt's
// marker, its node holding the fields the mutation selected; or nil, where there is none, or
// where the mutation selects what ghCommentEdgeNode does not read and no answer can be rebuilt.
func (k *ghKeyedWrite) recoverGraphQL(r *ghRelay, upstream *http.Request) ([]byte, error) {
	if k.fields == nil {
		return nil, nil
	}
	request, err := json.Marshal(map[string]any{"query": ghKeyedComments, "variables": map[string]string{"id": k.subject}})
	if err != nil {
		return nil, err
	}
	body, err := ghKeyedRead(r, upstream, http.MethodPost, "/graphql", request)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Data struct {
			Node struct {
				Comments struct {
					Nodes []map[string]json.RawMessage `json:"nodes"`
				} `json:"comments"`
			} `json:"node"`
		} `json:"data"`
		Errors json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(body, &answer) != nil || len(answer.Errors) > 0 {
		return nil, errGhKeyedRead
	}
	oldest := k.writes.now().Add(-ghKeyedWindow)
	for _, node := range answer.Data.Node.Comments.Nodes {
		var text string
		var created time.Time
		if json.Unmarshal(node["body"], &text) != nil || json.Unmarshal(node["createdAt"], &created) != nil ||
			!strings.HasSuffix(text, k.marker()) || created.Before(oldest) {
			continue
		}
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
		return built.Bytes(), nil
	}
	return nil, nil
}

// ghKeyedRead sends one of a keyed write's own reads to GitHub's API through r's transport, with
// upstream's credential and headers, counts it as the call's, and answers its body where GitHub
// answered 200. It answers errGhKeyedRead where the read did not reach GitHub or its answer could
// not be read, and an error naming the status GitHub answered otherwise.
func ghKeyedRead(r *ghRelay, upstream *http.Request, method, target string, body []byte) ([]byte, error) {
	request, err := http.NewRequestWithContext(upstream.Context(), method, "https://"+upstream.URL.Host+target, bytes.NewReader(body))
	if err != nil {
		return nil, errGhKeyedRead
	}
	for _, name := range []string{"Authorization", "User-Agent", "X-Github-Api-Version"} {
		if value := upstream.Header.Get(name); value != "" {
			request.Header.Set(name, value)
		}
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := r.transport.RoundTrip(request)
	r.owner.call.observe(r.kind, request, response, err)
	if err != nil {
		return nil, errGhKeyedRead
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, ghRelayReplayBound))
	if err != nil {
		return nil, errGhKeyedRead
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub answered %d", response.StatusCode)
	}
	return read, nil
}
