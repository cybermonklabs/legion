package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	answersWindow    = 72 * time.Hour
	answersMax       = 8000
	answersMarker    = "[Dispatch: what people wrote to this session in the last 72 hours, newest first, word for word. Reference, not a new request.]"
	refreshTimeout   = 12 * time.Second
	refreshStale     = 30 * time.Second
	refreshLock      = "answers-refresh.lock"
	refreshOutcome   = "answers-refresh.json"
	answersCacheFile = "answers.json"
)

type answerItem struct {
	Kind          string       `json:"kind"`
	Relation      string       `json:"relation"`
	ID            string       `json:"id"`
	At            string       `json:"at"`
	EditedAt      string       `json:"edited_at"`
	DeletedAt     string       `json:"deleted_at"`
	DeletedBy     *model.Actor `json:"deleted_by"`
	Author        model.Actor  `json:"author"`
	Text          string       `json:"text"`
	DispatchWords string       `json:"dispatch_words"`
	Selected      []string     `json:"selected"`
	Replaced      bool         `json:"replaced"`
	Ask           *struct {
		Question *string `json:"question"`
	} `json:"ask"`
	Owner          *owner  `json:"owner"`
	Ref            *string `json:"ref"`
	CommandOutcome string  `json:"command_outcome"`
	Targeted       bool    `json:"targeted"`
}

type answerList struct {
	Total *int              `json:"total"`
	Items []json.RawMessage `json:"items"`
}

type answersCache struct {
	URL    string `json:"dispatch_url"`
	ReadAt string `json:"read_at"`
	AsOf   string `json:"as_of,omitempty"`
	answerList
}

func (h hook) answers(ctx context.Context) error {
	input, err := decodeInput[event](h.in)
	if err != nil {
		return err
	}
	if err := requireSession(input.Session); err != nil {
		return err
	}
	if input.Name != "SessionStart" && input.Name != "SubagentStart" {
		return errors.New("invalid hook input: hook_event_name must be SessionStart or SubagentStart")
	}
	session := h.resolvedSession(input.Session)
	dir, err := h.stateDirectory(session)
	if err != nil {
		return err
	}
	cwd := h.directory(input.Cwd)
	d, settingsErr := h.dispatchSettings(cwd, session)
	if settingsErr == nil && !d.enabled() {
		return nil
	}
	cache, reason, missing := h.readAnswersWithFallback(ctx, d, settingsErr, session, dir)
	if reason != "" && !missing && d.base != "" {
		if err := h.startRefresh(dir, session, cwd); err != nil {
			h.warn("could not start answers-refresh — %v", err)
		}
	}
	if missing {
		h.warn("Dispatch at %s has no answers route (its build is older than the route), so people's answers cannot be read from it", d.public)
	}
	text := h.renderAnswers(cache, session, reason, missing)
	if text == "" {
		return nil
	}
	return h.context(input.Name, text)
}

func readAnswers(ctx context.Context, d dispatchTarget, session string) (answersCache, error) {
	const asOfHeader = "Dispatch-As-Of"
	var list answerList
	query := url.Values{"max_chars": {"8000"}, "command_outcomes": {"true"}, "targeted_comments": {"true"}}
	if d.asOf == "" {
		query.Set("since", jsTime(time.Now().Add(-answersWindow)))
	}
	path := "/api/v1/agents/" + url.PathEscape(session) + "/answers"
	result, err := d.read(ctx, path, query, &list)
	if err != nil {
		return answersCache{}, err
	}
	cut := result.Get(asOfHeader)
	if list.Items == nil || list.Total == nil || *list.Total < 0 {
		absent := strings.Split(result.Get("Dispatch-As-Of-Absent"), ",")
		omitted := map[string]bool{}
		for _, key := range absent {
			omitted[strings.TrimSpace(key)] = true
		}
		if cut != "" && omitted["/items"] && omitted["/total"] {
			return answersCache{URL: d.base, ReadAt: jsTime(time.Now()), AsOf: cut}, nil
		}
		return answersCache{}, errors.New("Dispatch answered with something that is not an answers list")
	}
	return answersCache{URL: d.base, ReadAt: jsTime(time.Now()), AsOf: cut, answerList: list}, nil
}

func (h hook) readAnswersWithFallback(ctx context.Context, d dispatchTarget, settingsErr error, session, dir string) (answersCache, string, bool) {
	cache := answersCache{}
	err := settingsErr
	if err == nil && d.enabled() {
		cache, err = readAnswers(ctx, d, session)
		if err == nil {
			if cache.Total != nil {
				if err := saveAnswersCache(ctx, dir, cache); err != nil && ctx.Err() == nil {
					h.warn("could not save answers.json — %v", err)
				}
			} else if kept := loadAnswersCache(dir, d.base); kept.ReadAt != "" {
				_ = removeFile(filepath.Join(dir, answersCacheFile))
			}
			return cache, "", false
		}
	}
	if d.base != "" {
		cache = loadAnswersCache(dir, d.base)
	}
	if err == nil {
		return cache, "", false
	}
	var refusal *dispatchRefusal
	switch {
	case errors.As(err, &refusal) && refusal.missing:
		return cache, "this Dispatch build has no answers route", true
	case errors.Is(err, context.DeadlineExceeded):
		return cache, fmt.Sprintf("Dispatch did not answer within %d ms", hookBudget.Milliseconds()), false
	case errors.Is(err, context.Canceled):
		return cache, "the request was cancelled before Dispatch answered", false
	default:
		return cache, err.Error(), false
	}
}

func loadAnswersCache(dir, base string) answersCache {
	var cache answersCache
	if readJSON(filepath.Join(dir, answersCacheFile), &cache) != nil || cache.URL != base || cache.ReadAt == "" || cache.Total == nil || cache.Items == nil {
		return answersCache{}
	}
	return cache
}

func saveAnswersCache(ctx context.Context, dir string, cache answersCache) error {
	file := filepath.Join(dir, answersCacheFile)
	unlock, err := lockFile(ctx, file+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	kept := loadAnswersCache(dir, cache.URL)
	if kept.ReadAt > cache.ReadAt {
		return nil
	}
	return writeState(file, cache)
}

func refreshHeld(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	if time.Since(info.ModTime()) > refreshStale {
		return false
	}
	data, err := readLimited(path)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return err != nil || pid <= 0 || processExists(pid)
}

func (h hook) startRefresh(directory, session, cwd string) error {
	if refreshHeld(filepath.Join(directory, refreshLock)) {
		return nil
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	child := exec.Command(bin, "hook", "session-hook", "answers-refresh", session, cwd, "--host", string(h.host))
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return err
	}
	return child.Process.Release()
}

func (h hook) refreshAnswers(ctx context.Context, session, cwd string) error {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	dir, err := h.stateDirectory(session)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, refreshLock)
	gate, err := lockFile(ctx, path+".guard")
	if err != nil {
		return err
	}
	ours, err := claimRefresh(path)
	gate()
	if err != nil || ours == nil {
		return err
	}
	defer func() {
		if info, err := os.Stat(path); err == nil && os.SameFile(ours, info) {
			_ = removeFile(path)
		}
	}()
	d, err := h.dispatchSettings(cwd, session)
	cache, reason, missing := h.readAnswersWithFallback(ctx, d, err, session, dir)
	text := h.renderAnswers(cache, session, reason, missing)
	return writeState(filepath.Join(dir, refreshOutcome), struct {
		Finished int64   `json:"finished_at"`
		URL      *string `json:"dispatch_url"`
		Text     *string `json:"text"`
		Notice   *string `json:"notice"`
		Reason   *string `json:"reason"`
	}{time.Now().UnixMilli(), nullable(d.base), nullable(text), nil, nullable(reason)})
}

func claimRefresh(path string) (os.FileInfo, error) {
	if refreshHeld(path) {
		return nil, nil
	}
	if err := removeFile(path); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_, writeErr := fmt.Fprint(file, os.Getpid())
	info, statErr := file.Stat()
	if err := errors.Join(writeErr, statErr, file.Close()); err != nil {
		_ = removeFile(path)
		return nil, err
	}
	return info, nil
}

func nullable(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func (h hook) renderAnswers(cache answersCache, session, reason string, noRoute bool) string {
	var rows []answerItem
	asOf, err := time.Parse(time.RFC3339Nano, cache.AsOf)
	if err != nil {
		asOf = time.Now()
	}
	for _, raw := range cache.Items {
		var item answerItem
		if json.Unmarshal(raw, &item) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, item.At)
		if err == nil && !at.Before(asOf.Add(-answersWindow)) {
			rows = append(rows, item)
		}
	}
	originalCount := len(rows)
	if originalCount == len(cache.Items) && cache.Total != nil {
		originalCount = max(originalCount, *cache.Total)
	}
	if originalCount == 0 {
		if cache.AsOf != "" && cache.Total == nil && reason == "" {
			return answersMarker + "\n\nThe list was left out at " + cache.AsOf + ". Do not use an earlier list as the answer at this cut."
		}
		if reason != "" && !noRoute {
			return "[Dispatch: people's answers from the last 72 hours could not be read (" + reason + "); run `dispatch answers`.]"
		}
		return ""
	}
	header := answersMarker
	if reason != "" && cache.ReadAt != "" {
		reason = strings.Join(strings.Fields(reason), " ")
		end := "."
		if strings.HasSuffix(reason, ".") || strings.HasSuffix(reason, "?") || strings.HasSuffix(reason, "!") {
			end = ""
		}
		header += "\nAs read at " + cache.ReadAt + "; this read failed: " + reason + end
	}
	shown := []string{header}
	length, n := utf16len(header), 0
	takes := h.answerTakes(session)
	for _, item := range rows {
		block := item.render(cache.AsOf)
		left := originalCount - n - 1
		needed := length + 2 + utf16len(block)
		if left > 0 {
			needed += 2 + utf16len(olderAnswers(left, noRoute))
		}
		if needed >= answersMax {
			break
		}
		n++
		length += 2 + utf16len(block)
		if !item.Targeted || item.CommandOutcome == "ran" || item.CommandOutcome == "refused" || item.CommandOutcome == "not_sent" || takes[item.ID] {
			shown = append(shown, block)
		}
	}
	if n < originalCount {
		shown = append(shown, olderAnswers(originalCount-n, noRoute))
	}
	if len(shown) == 1 && n == originalCount {
		if reason != "" && !noRoute {
			return "[Dispatch: people's answers from the last 72 hours could not be read (" + reason + "); run `dispatch answers`.]"
		}
		return ""
	}
	return strings.Join(shown, "\n\n")
}

func olderAnswers(n int, noRoute bool) string {
	note := fmt.Sprintf("%d older %s left out to stay under 8,000 characters", n, plural(n, "item"))
	if noRoute {
		return note + "."
	}
	return note + ": run `dispatch answers` to read every one in full."
}

var answerRelations = map[string]string{
	"answered_your_ask": "answered your ask", "answered_an_ask": "answered an ask",
	"declined_your_ask": "declined to answer your ask", "declined_an_ask": "declined to answer an ask",
	"replied_on_your_ask": "replied on your ask", "replied_in_a_comment_thread": "replied in a comment thread",
	"commented_on_a_document": "commented on a document", "commented_on_an_issue": "commented on an issue",
	"mentioned_you": "mentioned you", "sent_you_a_message": "sent you a message", "replied_to_your_message": "replied to your message",
}

func formatActor(a model.Actor) string {
	text := a.Kind + " " + a.ID
	if a.Kind == "user" && a.Act != nil {
		switch {
		case a.Act.Agent == "command-bar":
			text += " (via the command bar)"
		case a.Act.TokenName != "":
			text += " (via token " + a.Act.TokenName + ")"
		case a.Act.Session != "":
			text += " (via session " + a.Act.Session + ")"
		}
	} else if a.Kind == "session" && a.Service != nil {
		text += " (as " + *a.Service + ")"
	}
	return text
}

func (a answerItem) render(asOf string) string {
	user := a.Author
	user.Kind = "user"
	if a.CommandOutcome != "" {
		outcome := strings.ReplaceAll(a.CommandOutcome, "_", " ")
		if a.CommandOutcome == "not_known" {
			outcome = "not known (the session recorded no outcome)"
		}
		return strings.Join([]string{a.At + " · " + formatActor(user) + " · sent a command", "Command history " + a.ID + ", on no issue · outcome: " + outcome, "Command line:", "    " + strings.ReplaceAll(a.Text, "\n", "\n    ")}, "\n")
	}
	relation := first(answerRelations[a.Relation], a.Relation)
	if a.Replaced {
		relation += " (replaces an earlier answer)"
	}
	head := []string{a.At, formatActor(user), relation}
	if a.EditedAt != "" {
		head = append(head, "edited "+a.EditedAt)
	}
	if a.DeletedAt != "" {
		who := "its author"
		if a.DeletedBy != nil {
			who = formatActor(*a.DeletedBy)
		}
		head = append(head, "Deleted by "+who+" at "+a.DeletedAt)
	}
	where := "Direct message " + a.ID + ", on no issue"
	if a.Ref != nil {
		where = *a.Ref
		if a.Owner != nil {
			where += " · " + a.Owner.title()
		}
	}
	lines := []string{strings.Join(head, " · "), where}
	if a.Ask != nil {
		question := "left out"
		if asOf != "" {
			question += " at " + asOf
		}
		if a.Ask.Question != nil {
			question = cutUTF16(strings.Join(strings.Fields(*a.Ask.Question), " "), 200)
		}
		lines = append(lines, "Question: "+question)
	}
	if a.Kind == "answer" {
		lines = append(lines, "Selected: "+first(strings.Join(a.Selected, ", "), "none"))
	}
	if a.DispatchWords != "" {
		lines = append(lines, "Dispatch's words: "+a.DispatchWords)
	}
	if a.Text != "" {
		lines = append(lines, a.Text)
	}
	return strings.Join(lines, "\n")
}

func (h hook) answerTakes(session string) map[string]bool {
	seen := map[string]bool{}
	base := h.pluginData()
	if base == "" || !validSession(session) {
		return seen
	}
	turns := filepath.Join(base, "turns")
	name := encodedSegment(session)
	entries, _ := os.ReadDir(filepath.Join(turns, name+".taken"))
	for _, entry := range entries {
		if raw, ok := strings.CutSuffix(entry.Name(), ".taken"); ok && entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil && info.Size() == 0 && info.Mode().Perm()&0400 != 0 {
				if id, err := url.PathUnescape(raw); err == nil {
					seen[id] = true
				}
			}
		}
	}
	var legacy struct {
		Rows []struct {
			Message string `json:"message_id"`
		} `json:"rows"`
	}
	if readJSON(filepath.Join(turns, name+".json"), &legacy) == nil {
		for _, row := range legacy.Rows {
			seen[row.Message] = true
		}
	}
	file := filepath.Join(first(h.env("CLAUDE_CONFIG_DIR"), filepath.Join(h.home(), ".claude")), "envoy-host-records-"+session+".ndjson")
	if h.host == agentsession.Codex {
		file = codexHostRecords(base, session)
	}
	readRecordTakes(file, session, seen)
	return seen
}
