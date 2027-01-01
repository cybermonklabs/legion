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
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/daemon/internal/backoff"
	legionclaim "github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute"
	"github.com/cybermonklabs/legion/packages/daemon/internal/xdgstate"
)

const ghKeyedWindow = 15 * time.Minute

const ghKeyedKeep = 24 * time.Hour

const ghKeyedSettle = 15 * time.Second

const ghKeyedLook = 5 * time.Second

const ghKeyedLag = 180 * time.Second

const ghKeyedSkew = time.Minute

var (
	ghKeyedNow   = time.Now
	ghKeyedSleep = backoff.Sleep
)

const ghKeyedJournalBound = 10 * time.Second

const ghKeyedPages = 10

const ghKeyedCommentsPage = 20

const ghCommentRuneBound = 65536

var ghKeyedMarkerRunes = utf8.RuneCountInString(ghbranch.CommentMarker(strings.Repeat("0", 16)))

var ghIssueComments = regexp.MustCompile(`^/repos/([^/]+)/([^/]+)/issues/([0-9]+)/comments$`)

var ghAddCommentCall = regexp.MustCompile(`addComment\s*\(\s*input\s*:\s*\$input\s*\)`)

var ghCommentEdgeNode = regexp.MustCompile(`addComment\s*\(\s*input\s*:\s*\$input\s*\)\s*\{\s*commentEdge\s*\{\s*node\s*\{([^{}]*)\}\s*\}\s*\}`)

var ghCommentNodeFields = map[string]bool{"id": true, "url": true, "body": true, "createdAt": true, "databaseId": true}

const ghKeyedComments = `query LegionKeyedComments($id: ID!, $page: Int!, $before: String) { node(id: $id) { ` +
	`... on Issue { comments(last: $page, before: $before) { pageInfo { hasPreviousPage startCursor } nodes { id url body createdAt databaseId } } } ` +
	`... on PullRequest { comments(last: $page, before: $before) { pageInfo { hasPreviousPage startCursor } nodes { id url body createdAt databaseId } } } } }`

var errGhKeyedRead = errors.New("the read did not reach GitHub, or its answer could not be read")

var errGhKeyedRefused = errors.New("GitHub refused the read")

type ghGraphQLError struct {
	Type string `json:"type"`
}

func ghGraphQLRefused(errors []ghGraphQLError) bool {
	for _, failure := range errors {
		if failure.Type == "" {
			return false
		}
	}
	return len(errors) > 0
}

type ghKeyedWrites struct {
	dir, session string
	uid          int
	now          func() time.Time
	stderr       io.Writer
	ownersDir    string
	opened       func()
	events       bool
}

func newGhKeyedWrites(env map[string]string, stderr io.Writer) *ghKeyedWrites {
	session := agentSession(env)
	base := xdgstate.StateHome(func(name string) string { return env[name] })
	if session == "" || !filepath.IsAbs(base) {
		return nil
	}
	return &ghKeyedWrites{dir: filepath.Join(base, "legion-gh", "writes"), session: session, uid: os.Getuid(), now: ghKeyedNow,
		stderr: stderr, ownersDir: env["LEGION_GH_OWNERS_DIR"], opened: func() {}, events: env[ghKeyedEventsVar] == "1"}
}

func (w *ghKeyedWrites) ours(owner string) bool {
	if owner == "" || w.ownersDir == "" || strings.HasPrefix(owner, ".") || strings.ContainsAny(owner, `/\`) {
		return false
	}
	_, err := ghroute.DirFor(w.ownersDir, strings.ToLower(owner), "")
	return err == nil
}

type ghKeyedWrite struct {
	writes        *ghKeyedWrites
	key           string
	attempt       ghKeyedAttempt
	path, subject string
	fields        []string
	earlier       bool
	seen          bytes.Buffer
	sending       *os.File
	dispatch      *ghDispatch
	original      []byte
}

type ghKeyedJournal struct {
	Writes    map[string][]ghKeyedAttempt `json:"writes"`
	Workflows map[string]ghWorkflowRead   `json:"workflows,omitempty"`
	Paths     map[string]string           `json:"paths,omitempty"`
}

type ghKeyedAttempt struct {
	ID       string    `json:"id"`
	First    time.Time `json:"first,omitempty"`
	Sent     time.Time `json:"sent"`
	Answered bool      `json:"answered"`
}

func (k *ghKeyedWrite) floor() time.Time {
	first := k.attempt.First
	if first.IsZero() {
		first = k.attempt.Sent
	}
	return first.Add(-ghKeyedSkew)
}

func (w *ghKeyedWrites) prepare(r *ghRelay, request *http.Request) *ghKeyedWrite {
	if w == nil || request.Method != http.MethodPost || !strings.EqualFold(request.URL.Hostname(), "api.github.com") || request.GetBody == nil {
		return nil
	}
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

func ghAddsOneComment(query string) bool {
	calls := ghAddCommentCall.FindAllStringIndex(query, 2)
	if strings.Count(query, "addComment") != 1 || len(calls) != 1 {
		return false
	}
	before := strings.TrimRight(query[:calls[0][0]], " \t\n\r")
	return before == "" || !strings.ContainsAny(before[len(before)-1:], ":_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
}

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

func (k *ghKeyedWrite) end(fields map[string]json.RawMessage, text string) bool {
	ended, err := json.Marshal(text + k.marker())
	if err != nil {
		return false
	}
	fields["body"] = ended
	return true
}

func (k *ghKeyedWrite) marker() string {
	return ghbranch.CommentMarker(k.attempt.ID)
}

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
			ghGiveBackAttempt(sending)
		}
		return ghKeyedAttempt{}, false, nil, err
	}
	return attempt, earlier, sending, nil
}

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

func (k *ghKeyedWrite) done() {
	if k == nil || k.sending == nil {
		return
	}
	ghGiveBackAttempt(k.sending)
	k.sending = nil
}

func ghGiveBackAttempt(file *os.File) {
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	_ = file.Close()
}

func (k *ghKeyedWrite) resending(ctx context.Context) {
	if err := k.writes.update(ctx, false, func(journal *ghKeyedJournal, now time.Time) {
		if ctx.Err() != nil {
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

func (k *ghKeyedWrite) observe(answer []byte) {
	if k == nil || k.subject == "" || k.seen.Len() >= ghRelayReplayBound {
		return
	}
	k.seen.Write(answer[:min(len(answer), ghRelayReplayBound-k.seen.Len())])
}

func (k *ghKeyedWrite) settled(status int) bool {
	switch {
	case k.dispatch != nil:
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

func (k *ghKeyedWrite) answered(ctx context.Context, status int) {
	if k == nil || !k.settled(status) {
		return
	}
	k.settle(ctx)
}

func (k *ghKeyedWrite) settle(ctx context.Context) {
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
				fmt.Fprintf(w.stderr, "legion gh: the write journal %s could not be read, so it starts empty, and a run again of a write whose answer was lost may make it twice\n", filepath.Join(w.dir, name))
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
					ghGiveBackAttempt(held)
				}
				continue
			}
			session, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || session == w.session || !legionclaim.SessionIDRule.MatchString(session) {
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

func (k *ghKeyedWrite) recover(r *ghRelay, w http.ResponseWriter, upstream *http.Request) bool {
	if k == nil || !k.earlier {
		return false
	}
	status, answer, err := k.look(r, upstream)
	if upstream.Context().Err() != nil {
		return false
	}
	if err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: could not read whether an earlier attempt of this write reached GitHub: %v\n", err)
	}
	switch {
	case status == 0 && k.dispatch != nil:
		ghKeyedAnswer(w, http.StatusBadGateway, ghUnfoundDispatch(k.attempt.ID))
		k.settle(upstream.Context())
		return true
	case status == 0:
		k.resending(upstream.Context())
		return false
	}
	k.seen.Reset()
	k.observe(answer)
	ghKeyedAnswer(w, status, answer)
	k.answered(upstream.Context(), status)
	return true
}

func (k *ghKeyedWrite) look(r *ghRelay, upstream *http.Request) (int, []byte, error) {
	read := k.recoverREST
	switch {
	case k.dispatch != nil:
		read = k.recoverDispatch
	case k.path == "":
		read = k.recoverGraphQL
	}
	deadline, next := k.attempt.Sent.Add(ghKeyedLag), k.attempt.Sent.Add(ghKeyedSettle)
	events := k.writes.events
	var window, spent time.Duration
	if events {
		window = deadline.Sub(k.early())
		next, events = k.awaited(r, upstream)
	}
	for {
		if err := k.wait(upstream.Context(), next); err != nil {
			return 0, nil, err
		}
		began := k.writes.now()
		status, answer, err := read(r, upstream)
		if status != 0 || err != nil && !ghKeyedReadAgain(err) {
			return status, answer, err
		}
		now := k.writes.now()
		spent += now.Sub(began)
		switch {
		case !events:
			if !now.Before(deadline) {
				return 0, nil, err
			}
			next = now.Add(ghKeyedLook)
		case err != nil && spent < window:
			next, spent = now.Add(ghKeyedLook), spent+ghKeyedLook
		case err == nil && now.Before(deadline):
			next, spent = deadline, spent+ghKeyedLook
		default:
			return 0, nil, err
		}
	}
}

func ghKeyedReadAgain(err error) bool {
	var status ghKeyedStatus
	return errors.Is(err, errGhKeyedRead) || errors.As(err, &status) && status >= http.StatusInternalServerError
}

type ghKeyedStatus int

func (s ghKeyedStatus) Error() string {
	return "GitHub answered " + strconv.Itoa(int(s))
}

func (k *ghKeyedWrite) wait(ctx context.Context, until time.Time) error {
	rest := until.Sub(k.writes.now())
	if rest <= 0 {
		return nil
	}
	return ghKeyedSleep(ctx, rest)
}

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
	response, err := r.roundTrip(request)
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
