package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentsession"
)

type owner struct {
	Issue *struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	} `json:"issue"`
	Document *struct {
		Project string `json:"project"`
		Name    string `json:"name"`
	} `json:"document"`
}

func (o owner) title() string {
	if o.Issue != nil {
		return o.Issue.Key + ": " + o.Issue.Title
	}
	if o.Document != nil {
		return o.Document.Project + " / " + o.Document.Name
	}
	return ""
}

type actor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Act  *struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"act"`
}

type ask struct {
	ID               string          `json:"id"`
	Ref              string          `json:"ref"`
	Question         string          `json:"question"`
	Kind             string          `json:"kind"`
	Age              int64           `json:"age_seconds"`
	Priority         json.RawMessage `json:"priority"`
	ResolvedPriority json.RawMessage `json:"resolved_priority"`
	PriorityFrom     string          `json:"priority_from"`
	Owner            owner           `json:"owner"`
	Waiting          string          `json:"waiting_on"`
	Person           string          `json:"waiting_on_person"`
	HumanReplied     bool            `json:"human_replied"`
	LastReply        *struct {
		Author actor `json:"author"`
	} `json:"last_reply"`
}

type askList struct {
	AsOf  string `json:"as_of"`
	Count int    `json:"count"`
	Asks  []ask  `json:"asks"`
}

func getOpenAsks(ctx context.Context, d dispatchTarget, session string) (askList, string, error) {
	var list askList
	query := url.Values{"author_session": {session}}
	header, err := d.read(ctx, "/api/v1/asks/open", query, &list)
	return list, header.Get("Dispatch-As-Of"), err
}

func (h hook) printOpenAsks(ctx context.Context, session, cwd string, codex bool) error {
	d, err := h.dispatchSettings(cwd, session)
	if err != nil {
		_, writeErr := fmt.Fprintf(h.out, "Dispatch authored-ask summary unavailable: %s\n", err)
		return writeErr
	}
	if !d.enabled() {
		return nil
	}
	if codex {
		if _, err := io.WriteString(h.out, codexDispatchNote+"\n\n"); err != nil {
			return err
		}
	}
	bound := smallerTimeout(h.env("CLAUDE_ENVOY_OPEN_ASKS_TIMEOUT_MS"), hookBudget)
	read, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	list, cut, err := getOpenAsks(read, d, session)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("Dispatch did not answer within %d ms", bound.Milliseconds())
		}
		_, writeErr := fmt.Fprintf(h.out, "Dispatch authored-ask summary unavailable: %s\n", err)
		return writeErr
	}
	_, err = fmt.Fprintf(h.out, "Dispatch authored-ask summary:\n%s\n", list.summary(d.public, cut))
	return err
}

func smallerTimeout(value string, fallback time.Duration) time.Duration {
	n, err := strconv.ParseUint(value, 10, 32)
	if err == nil && n > 0 {
		return min(time.Duration(n)*time.Millisecond, fallback)
	}
	return fallback
}

func link(ref, base string) string {
	if !validHTTPURL(base) || strings.ContainsAny(base, "%\\") {
		return ref
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	site, _ := url.Parse(base)
	return site.ResolveReference(u).String()
}

func (l askList) summary(base, cut string) string {
	if l.Count == 0 {
		return "There are no unanswered asks for this session.\nScope: active open asks you authored on open issues and project documents."
	}
	lines := [][]string{nil, nil}
	for _, a := range l.Asks {
		var bucket int
		switch a.Waiting {
		case "human":
			bucket = 0
		case "agent":
			bucket = 1
		default:
			continue
		}
		priority := ""
		if a.ResolvedPriority == nil {
			if a.Priority == nil {
				priority = "Pundefined · "
			} else if string(a.Priority) != "null" {
				priority = "P" + string(a.Priority) + " · "
			}
		} else if string(a.ResolvedPriority) != "null" {
			priority = "P" + string(a.ResolvedPriority)
			if a.PriorityFrom != "" {
				priority += " (from " + a.PriorityFrom + ")"
			}
			priority += " · "
		}
		person := a.Person
		if person == "" {
			person = "nobody"
			if cut != "" {
				person = "(left out at " + cut + ")"
			}
		}
		lines[bucket] = append(lines[bucket], fmt.Sprintf("- %s · %s%s · asked of %s · %s · %s", ageText(a.Age), priority, a.Owner.title(), person, a.Question, link(a.Ref, base)))
	}
	result := []string{fmt.Sprintf("%d unanswered %s you authored on active issues and project documents.", l.Count, plural(l.Count, "ask")), ""}
	result = append(result, fmt.Sprintf("Waiting on human (%d):", len(lines[0])))
	result = append(result, lines[0]...)
	result = append(result, "", fmt.Sprintf("Waiting on agent (%d):", len(lines[1])))
	return strings.Join(append(result, lines[1]...), "\n")
}

func ageText(age int64) string {
	age = max(age, 0)
	var top, tail int64
	var unit, smaller string
	switch {
	case age < 60:
		return fmt.Sprintf("%ds", age)
	case age < 3600:
		top, tail, unit, smaller = age/60, age%60, "m", "s"
	case age < 86400:
		top, tail, unit, smaller = age/3600, (age/60)%60, "h", "m"
	default:
		top, tail, unit, smaller = age/86400, (age/3600)%24, "d", "h"
	}
	head := fmt.Sprintf("%d%s", top, unit)
	if tail != 0 {
		head += fmt.Sprintf(" %d%s", tail, smaller)
	}
	return head
}

func plural(n int, one string) string {
	if n == 1 {
		return one
	}
	return one + "s"
}

func (h hook) stopOpenAsks(ctx context.Context) error {
	input, err := decodeInput[struct {
		Session string          `json:"session_id"`
		Cwd     json.RawMessage `json:"cwd"`
		Active  json.RawMessage `json:"stop_hook_active"`
	}](h.in)
	if err != nil {
		return err
	}
	if err := requireSession(input.Session); err != nil {
		return err
	}
	threshold := int64(86_400)
	if hours, err := strconv.ParseFloat(strings.TrimSpace(h.env("ENVOY_STALE_ASK_HOURS")), 64); err == nil && hours >= 0 && hours < math.MaxInt64/3600 {
		if hours == 0 {
			return nil
		}
		threshold = max(1, int64(hours*3600))
	}
	if string(input.Active) == "true" {
		return nil
	}
	session := h.resolvedSession(input.Session)
	directory, err := h.stateDirectory(session)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(directory, "update-answered")); err == nil {
		return nil
	}
	var cwd string
	_ = json.Unmarshal(input.Cwd, &cwd)
	d, err := h.dispatchSettings(h.directory(cwd), session)
	if err != nil {
		return fmt.Errorf("the turn-end stale-ask check has no Dispatch — %w", err)
	}
	if !d.enabled() {
		return nil
	}
	read, cancel := context.WithTimeout(ctx, smallerTimeout(h.env("CLAUDE_ENVOY_OPEN_ASKS_TIMEOUT_MS"), hookBudget))
	defer cancel()
	list, _, err := getOpenAsks(read, d, session)
	if err != nil {
		return fmt.Errorf("the turn-end stale-ask check sent no reminder — %w", err)
	}
	ledger := filepath.Join(directory, "stale-asks.json")
	unlock, err := lockFile(ctx, ledger+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	var saved struct {
		Prompted map[string]string `json:"prompted"`
	}
	_ = readJSON(ledger, &saved)
	prompt, next, changed := stalePrompt(list, saved.Prompted, threshold, h.host, d.public)
	if changed {
		saved.Prompted = next
		if err := writeState(ledger, saved); err != nil {
			return err
		}
	}
	if prompt == "" {
		return nil
	}
	return writeJSON(h.out, struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}{"block", prompt})
}

func stalePrompt(list askList, prompted map[string]string, threshold int64, host agentsession.Harness, base string) (string, map[string]string, bool) {
	asOf, err := time.Parse(time.RFC3339Nano, list.AsOf)
	if err != nil {
		asOf = time.Now()
	}
	asks := slices.Clone(list.Asks)
	slices.SortFunc(asks, func(left, right ask) int {
		if left.Age > right.Age {
			return -1
		}
		if left.Age < right.Age {
			return 1
		}
		return strings.Compare(left.ID, right.ID)
	})
	next := make(map[string]string)
	var due, other []ask
	for _, a := range asks {
		before, ok := prompted[a.ID]
		if ok {
			next[a.ID] = before
		}
		stamp, err := time.Parse(time.RFC3339Nano, before)
		if a.Age >= threshold && (err != nil || asOf.Unix()-stamp.Unix() >= threshold) {
			due = append(due, a)
		} else {
			other = append(other, a)
		}
	}
	if len(due) == 0 {
		return "", next, len(next) != len(prompted)
	}
	verb := "are"
	if len(due) == 1 {
		verb = "is"
	}
	header := fmt.Sprintf("Before you end this turn, check the old asks you have open in Dispatch. Of the %d open %s this session authored, %d %s at least %s old and due for a check: for each, decide whether to rewrite it, hand it back, close it or leave it open, following the cases its tag names below.", len(asks), plural(len(asks), "ask"), len(due), verb, ageText(threshold))
	closing := "An ask you leave open because its facts still hold is named here again only after another " + ageText(threshold) + ". This list holds only the asks this session authored."
	var dueLines, otherLines, displayed []string
	allTags, listedTags := map[string]bool{}, map[string]bool{}
	for _, a := range due {
		for _, tag := range a.tags() {
			allTags[tag] = true
		}
	}
	compose := func(dueLines, otherLines []string, overflow string, tags map[string]bool) string {
		parts := []string{header}
		if host == agentsession.Codex {
			parts = append(parts, codexStaleDispatchNote)
		}
		var lines []string
		if len(dueLines) > 0 {
			lines = append(lines, "Due for a check, each tagged with the cases below that apply to it:")
			lines = append(lines, dueLines...)
		}
		if len(otherLines) > 0 {
			lines = append(lines, "Your other open asks, not due now:")
			lines = append(lines, otherLines...)
		}
		if overflow != "" {
			lines = append(lines, overflow)
		}
		if len(lines) > 0 {
			parts = append(parts, strings.Join(lines, "\n"))
		}
		for _, tag := range []string{"REPLY", "MOVED", "QUESTION", "APPROVAL"} {
			if tags[tag] {
				parts = append(parts, staleInstructions[tag])
			}
		}
		return strings.Join(append(parts, closing), "\n\n")
	}
	for i, a := range append(due, other...) {
		if i == 20 {
			break
		}
		if i < len(due) {
			tags := a.tags()
			candidate := append(dueLines, a.staleLine(base, tags))
			if utf16len(compose(candidate, otherLines, staleOverflow(len(asks), len(due)), allTags)) > 8000 {
				break
			}
			dueLines = candidate
			displayed = append(displayed, a.ID)
			for _, tag := range tags {
				listedTags[tag] = true
			}
		} else {
			candidate := append(otherLines, a.staleLine(base, nil))
			if utf16len(compose(dueLines, candidate, staleOverflow(len(asks), len(due)), allTags)) > 8000 {
				break
			}
			otherLines = candidate
		}
	}
	if len(displayed) == 0 {
		return "", next, len(next) != len(prompted)
	}
	for _, id := range displayed {
		next[id] = jsTime(asOf)
	}
	return compose(dueLines, otherLines, staleOverflow(len(asks)-len(dueLines)-len(otherLines), len(due)-len(displayed)), listedTags), next, true
}

func staleOverflow(n, due int) string {
	if n == 0 {
		return ""
	}
	tail := ""
	if due > 0 {
		tail = fmt.Sprintf(" (%d of them due for a check)", due)
	}
	return fmt.Sprintf("+%d more open %s not listed here%s: run `dispatch open-asks` to list every one.", n, plural(n, "ask"), tail)
}

func (a ask) tags() []string {
	var tags []string
	if a.Waiting == "agent" && a.HumanReplied && a.LastReply != nil && a.LastReply.Author.Kind == "user" {
		tags = append(tags, "REPLY")
	} else if a.Kind == "approval" && a.Waiting == "agent" {
		tags = append(tags, "MOVED")
	}
	if a.Kind == "approval" {
		return append(tags, "APPROVAL")
	}
	return append(tags, "QUESTION")
}

func (a ask) staleLine(base string, tags []string) string {
	kind, waiting := "question", "human"
	if a.Kind == "approval" {
		kind = "approval"
	}
	if a.Waiting == "agent" {
		waiting = "agent"
	}
	fields := []string{ageText(a.Age), kind, "waiting on " + waiting}
	if title := askHead(a.Owner.title(), 80); title != "" {
		fields = append(fields, title)
	}
	fields = append(fields, `"`+askHead(a.Question, 120)+`"`, "ask "+a.ID, link(a.Ref, base))
	marks := ""
	if len(tags) > 0 {
		marks = "[" + strings.Join(tags, ", ") + "] "
	}
	return "- " + marks + strings.Join(fields, " · ")
}

func askHead(text string, maxChars int) string {
	if end := strings.IndexAny(text, "\r\n\u0085\u2028\u2029"); end >= 0 {
		text = text[:end]
	}
	text = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text))
	return cutUTF16(text, maxChars)
}

func utf16len(text string) int {
	n := 0
	for _, r := range text {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}

func cutUTF16(text string, limit int) string {
	if utf16len(text) <= limit {
		return text
	}
	left := limit - 1
	for i, r := range text {
		size := 1
		if r > 0xffff {
			size++
		}
		if left < size {
			return text[:i] + "…"
		}
		left -= size
	}
	return strings.ToValidUTF8(text, string(utf8.RuneError))
}

func jsTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
