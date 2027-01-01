// Package judge says whether a worker, its launcher and its daemon kept their promises after one of
// them failed. It reads records alone, and never asks the product what it believes. So a test in this
// repository and a script against a staging cluster can use the same judge.
//
// The records are files in one directory. A name with "optional" can be absent.
//
//	attempts.json      the attempts that Dispatch has started, also one without a launch: attempt
//	launches.json      the launches of Dispatch: issue, attempt, launch, session, retired
//	reports.json       the reports that Dispatch counts, so none that it keeps as history alone:
//	                   attempt, launch, receipt
//	journal.json       the launcher's journal, its state.json, after the world has settled
//	journals/*.json    copies of the journal from before, at least the one at the failure (optional)
//	saved/             the directory of the saved requests, as it is (optional)
//	conversations/     each conversation of the agent, <session>.jsonl
//	work.jsonl         one line for each piece of work that the agent did: attempt, launch
//	ends.json          the ends of turns that the daemon saved, in the order in which they came:
//	                   session, generation, turn, number, reason
//	refused-ends.json  the ends that the daemon refused for good: the same, and why (optional)
//	messages.json      the messages to the agent: session, id, text, and turn and proof or refused
//	notices.json       the notices that the daemon will still send: session, attempt, launch
//	starts.json        the starts that the daemon has ordered or will order: attempt (optional)
//	told.json          the attempts of which the architect was told: attempt (optional)
//	processes.json     before and after, each with pid and started, the start time of the kernel, of
//	                   a process that had to live on (optional)
//
// The text of a message must be in no other message. The agent's conversation file is the one of
// Claude Code. The key of the journal's run is a "g" and the generation in decimal.
package judge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Rule is what a finding breaks.
type Rule string

const (
	// TaskOnce is rule 1: each attempt has one report in Dispatch, and its work was done once.
	TaskOnce Rule = "1, each task once"
	// NoneIdle is rule 2: a worker with a current task is in a turn, or something stored will start
	// it, or its architect was told.
	NoneIdle Rule = "2, no worker idle with nothing stored"
	// MessageOnce is rule 3: each message has one turn or one lasting reason why not.
	MessageOnce Rule = "3, each message once"
	// SameProcess is rule 4: the agent process that had to live on is the same one.
	SameProcess Rule = "4, the same process"
	// EndsInOrder is rule 5: the daemon has each end once, in order, with the session and the
	// generation in which its turn ran.
	EndsInOrder Rule = "5, each end once and in order"
	// Unknown is no rule: a record is empty or cannot be read, so its rules say nothing.
	Unknown Rule = "UNKNOWN"
)

// Finding is one breach of a rule.
type Finding struct {
	Rule Rule
	Text string
}

// Verdict is what the records say. Held names, for each current task without a report, what is
// stored that will start its worker. NotJudged has the rules for which the optional record is absent.
type Verdict struct {
	Findings  []Finding
	Held      []string
	NotJudged []Rule
}

func (v *Verdict) find(rule Rule, format string, args ...any) {
	v.Findings = append(v.Findings, Finding{rule, fmt.Sprintf(format, args...)})
}

type launch struct {
	Issue   string `json:"issue"`
	Attempt string `json:"attempt"`
	Number  int    `json:"launch"`
	Session string `json:"session"`
	Retired bool   `json:"retired"`
}

type ran struct {
	ID           string   `json:"id"`
	Turn         string   `json:"turn"`
	Number       int      `json:"number"`
	Conversation string   `json:"conversation"`
	Run          string   `json:"run"`
	Reason       string   `json:"reason"`
	Saved        []string `json:"saved"`
	NextTry      string   `json:"next_try"`
}

type journal struct {
	Conversation struct {
		ID string `json:"id"`
	} `json:"conversation"`
	Open  *ran           `json:"open"`
	Ended map[string]int `json:"ended"`
	Ends  []ran          `json:"ends"`
}

type end struct {
	Session    string `json:"session"`
	Generation int    `json:"generation"`
	Turn       string `json:"turn"`
	Number     int    `json:"number"`
	Reason     string `json:"reason"`
	Why        string `json:"why"`
}

type message struct {
	Session string `json:"session"`
	ID      string `json:"id"`
	Text    string `json:"text"`
	Turn    string `json:"turn"`
	Proof   string `json:"proof"`
	Refused string `json:"refused"`
}

type process struct {
	PID     int    `json:"pid"`
	Started string `json:"started"`
}

type request struct {
	Key     string `json:"key"`
	Kind    string `json:"kind"`
	Attempt string `json:"attempt"`
	Launch  int    `json:"launch"`
	answer  *answer
}

type answer struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

func (a answer) says() string {
	var body struct {
		Status string `json:"status"`
		Code   string `json:"code"`
	}
	_ = json.Unmarshal([]byte(a.Body), &body)
	return cmp.Or(body.Status, body.Code, "no word")
}

type records struct {
	started   []launch
	launches  []launch
	reports   []launch
	work      []launch
	notices   []launch
	starts    []launch
	told      []launch
	journal   journal
	earlier   []journal
	saved     []request
	prompts   []string
	unread    []string
	ends      []end
	refused   []end
	messages  []message
	processes *struct {
		Before *process `json:"before"`
		After  *process `json:"after"`
	}
}

// Judge reads the records in dir. Its error says that a record is absent or is no record. An empty one
// gives a finding of Unknown.
func Judge(dir string) (Verdict, error) {
	r, err := read(dir)
	if err != nil {
		return Verdict{}, fmt.Errorf("read the records: %w", err)
	}
	var v Verdict
	r.seen(&v)
	r.tasks(&v)
	r.idle(&v)
	r.heard(&v)
	r.process(&v)
	r.order(&v)
	return v, nil
}

func read(dir string) (records, error) {
	var r records
	err := errors.Join(
		load(dir, "attempts.json", &r.started, true),
		load(dir, "launches.json", &r.launches, true),
		load(dir, "reports.json", &r.reports, true),
		load(dir, "journal.json", &r.journal, true),
		load(dir, "ends.json", &r.ends, true),
		load(dir, "refused-ends.json", &r.refused, false),
		load(dir, "messages.json", &r.messages, true),
		load(dir, "notices.json", &r.notices, true),
		load(dir, "starts.json", &r.starts, false),
		load(dir, "told.json", &r.told, false),
		load(dir, "processes.json", &r.processes, false),
		r.readWork(dir),
		r.readEarlier(dir),
		r.readSaved(dir),
		r.readConversations(dir),
	)
	return r, err
}

func load(dir, name string, into any, required bool) error {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) && !required {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (r *records) readWork(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, "work.jsonl"))
	if err != nil {
		return err
	}
	for line := range bytes.Lines(data) {
		var done launch
		if err := json.Unmarshal(line, &done); err != nil {
			return fmt.Errorf("work.jsonl: %w", err)
		}
		r.work = append(r.work, done)
	}
	return nil
}

func (r *records) readEarlier(dir string) error {
	paths, err := filepath.Glob(filepath.Join(dir, "journals", "*.json"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		var copied journal
		if err := load(filepath.Dir(path), filepath.Base(path), &copied, true); err != nil {
			return err
		}
		r.earlier = append(r.earlier, copied)
	}
	return nil
}

func (r *records) readSaved(dir string) error {
	const suffix = ".answer.json"
	paths, err := filepath.Glob(filepath.Join(dir, "saved", "*.json"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		if strings.HasSuffix(path, suffix) {
			continue
		}
		var saved request
		if err := load(filepath.Dir(path), filepath.Base(path), &saved, true); err != nil {
			return err
		}
		if answered := strings.TrimSuffix(path, ".json") + suffix; slices.Contains(paths, answered) {
			saved.answer = new(answer)
			if err := load(filepath.Dir(answered), filepath.Base(answered), saved.answer, true); err != nil {
				return err
			}
		}
		r.saved = append(r.saved, saved)
	}
	return nil
}

func (r *records) readConversations(dir string) error {
	paths, err := filepath.Glob(filepath.Join(dir, "conversations", "*.jsonl"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		number := 0
		for line := range bytes.Lines(data) {
			number++
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var row struct {
				Type   string `json:"type"`
				Origin struct {
					Kind string `json:"kind"`
				} `json:"origin"`
				Message struct {
					Content content `json:"content"`
				} `json:"message"`
			}
			if err := json.Unmarshal(line, &row); err != nil {
				r.unread = append(r.unread, fmt.Sprintf("row %d of the conversation %s: %v", number, filepath.Base(path), err))
				continue
			}
			if row.Type == "user" && (row.Origin.Kind == "human" || row.Origin.Kind == "plugin") {
				r.prompts = append(r.prompts, string(row.Message.Content))
			}
		}
	}
	return nil
}

type content string

func (c *content) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		*c = content(text)
		return nil
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &blocks); err != nil {
		return err
	}
	for _, block := range blocks {
		text += block.Text + "\n"
	}
	*c = content(text)
	return nil
}

func (r *records) seen(v *Verdict) {
	for _, record := range []struct {
		empty bool
		says  string
	}{
		{len(r.started) == 0, "no attempt is in Dispatch's record"},
		{len(r.launches) == 0, "no launch is in Dispatch's record"},
		{len(r.ends) == 0, "no end is in the daemon's record"},
		{len(r.messages) == 0, "no message is in the record"},
		{len(r.prompts) == 0, "no prompt is in a conversation"},
	} {
		if record.empty {
			v.find(Unknown, "%s", record.says)
		}
	}
	for _, row := range r.unread {
		v.find(Unknown, "%s", row)
	}
	if r.processes == nil {
		v.NotJudged = append(v.NotJudged, SameProcess)
	}
}

func count(records []launch, attempt string) (n int) {
	for _, record := range records {
		if record.Attempt == attempt {
			n++
		}
	}
	return n
}

func (r *records) attempts() (attempts []string) {
	for _, known := range slices.Concat(r.launches, r.started) {
		if !slices.Contains(attempts, known.Attempt) {
			attempts = append(attempts, known.Attempt)
		}
	}
	return attempts
}

func (r *records) tasks(v *Verdict) {
	attempts := r.attempts()
	for _, attempt := range attempts {
		if n := count(r.reports, attempt); n != 1 {
			v.find(TaskOnce, "the attempt %s has %d reports in Dispatch", attempt, n)
		}
		if n := count(r.work, attempt); n != 1 {
			v.find(TaskOnce, "the agent did the work %d times for the attempt %s", n, attempt)
		}
	}
	for _, record := range slices.Concat(r.reports, r.work) {
		if !slices.Contains(attempts, record.Attempt) {
			v.find(TaskOnce, "a report or a piece of work is for the attempt %s, which Dispatch has not started", record.Attempt)
		}
	}
	for _, saved := range r.saved {
		if saved.Kind != "report" {
			continue
		}
		if saved.answer == nil {
			v.find(TaskOnce, "the saved report %s has no final answer, so it never reached Dispatch or its answer was lost", saved.Key)
			continue
		}
		has := slices.ContainsFunc(r.reports, func(report launch) bool {
			return report.Attempt == saved.Attempt && report.Number == saved.Launch
		})
		late := slices.ContainsFunc(r.reports, func(report launch) bool {
			return report.Attempt == saved.Attempt && report.Number > saved.Launch
		})
		if says := saved.answer.says(); says == "historical" && !late || says != "historical" && !has {
			v.find(TaskOnce, "the saved report %s of the launch %d of the attempt %s was answered with the status %d (%s), so it does not count",
				saved.Key, saved.Launch, saved.Attempt, saved.answer.Status, says)
		}
	}
}

func (r *records) idle(v *Verdict) {
	for _, attempt := range r.attempts() {
		if count(r.reports, attempt) > 0 {
			continue
		}
		var current *launch
		launched := false
		for _, launch := range r.launches {
			launched = launched || launch.Attempt == attempt
			if launch.Attempt == attempt && !launch.Retired && (current == nil || launch.Number > current.Number) {
				current = &launch
			}
		}
		holds := r.holds(attempt, current)
		switch {
		case holds != "":
			v.Held = append(v.Held, fmt.Sprintf("the attempt %s: %s", attempt, holds))
		case !launched:
			v.find(NoneIdle, "the attempt %s is current and has no launch with a session, so no agent was given it, and nothing stored will give it", attempt)
		case current == nil:
			v.find(NoneIdle, "the attempt %s has no report, no current launch, and nothing that will start it", attempt)
		default:
			v.find(NoneIdle, "the session %s has the launch %d of the attempt %s without a report, and nothing stored will start it", current.Session, current.Number, attempt)
		}
	}
}

func (r *records) holds(attempt string, current *launch) string {
	switch {
	case count(r.told, attempt) > 0:
		return "the architect was told"
	case count(r.starts, attempt) > 0:
		return "the daemon's order to start"
	case current == nil:
		return ""
	}
	for _, saved := range r.saved {
		if saved.answer == nil && saved.Attempt == attempt && saved.Launch == current.Number {
			return fmt.Sprintf("the saved %s %s", saved.Kind, saved.Key)
		}
	}
	if r.journal.Conversation.ID != current.Session {
		return ""
	}
	if open := r.journal.Open; open != nil && open.Conversation == current.Session {
		return "in the turn " + open.ID
	}
	if last := r.last(current.Session); last != nil {
		switch {
		case last.Reason == "interrupted" && len(last.Saved) == 0:
			return "the journal owes a turn after " + last.Turn
		case last.Reason == "failed" && last.NextTry != "":
			return "the launcher tries again at " + last.NextTry
		}
	}
	for _, notice := range r.notices {
		if notice.Session == current.Session && notice.Attempt == attempt && notice.Number == current.Number {
			return "the daemon's notice"
		}
	}
	for _, message := range r.messages {
		if message.Session == current.Session && message.Turn == "" && message.Refused == "" {
			return fmt.Sprintf("the message %s, which waits for its turn", message.ID)
		}
	}
	return ""
}

func (r *records) last(session string) *ran {
	for _, end := range slices.Backward(r.journal.Ends) {
		if end.Conversation == session {
			if end.Number == r.journal.Ended[session] {
				return &end
			}
			return nil
		}
	}
	return nil
}

func (r *records) heard(v *Verdict) {
	turns := r.turns()
	for _, message := range r.messages {
		switch {
		case message.Turn == "" && message.Refused == "":
			v.find(MessageOnce, "the message %s has neither a turn nor a reason", message.ID)
			continue
		case message.Turn != "" && message.Refused != "":
			v.find(MessageOnce, "the message %s has both the turn %s and the reason %s", message.ID, message.Turn, message.Refused)
			continue
		}
		if _, known := turns[message.Turn]; message.Turn != "" && !known {
			v.find(MessageOnce, "the message %s has the turn %s, which no journal and no daemon knows", message.ID, message.Turn)
		}
		shown, want := 0, 1
		for _, prompt := range r.prompts {
			if strings.Contains(prompt, message.Text) || strings.Contains(prompt, "`"+message.ID+"`") {
				shown++
			}
		}
		if message.Refused != "" || message.Proof == "read" {
			want = 0
		}
		if shown != want {
			v.find(MessageOnce, "the conversations show %d turns for the message %s, want %d", shown, message.ID, want)
		}
	}
}

func (r *records) turns() map[string]ran {
	turns := map[string]ran{}
	for _, end := range r.ends {
		turns[end.Turn] = ran{}
	}
	for _, copied := range slices.Concat(r.earlier, []journal{r.journal}) {
		if copied.Open != nil {
			turns[copied.Open.ID] = *copied.Open
		}
		for _, end := range copied.Ends {
			turns[end.Turn] = end
		}
	}
	return turns
}

func (r *records) process(v *Verdict) {
	if r.processes == nil {
		return
	}
	before, after := r.processes.Before, r.processes.After
	switch {
	case before == nil:
		v.find(Unknown, "nobody recorded the process that had to live on")
	case after == nil:
		v.find(SameProcess, "no process runs where the one with the pid %d had to live on", before.PID)
	case *before != *after:
		v.find(SameProcess, "the process was pid %d, started %s, and is pid %d, started %s", before.PID, before.Started, after.PID, after.Started)
	}
}

func (r *records) order(v *Verdict) {
	turns, next, got := r.turns(), map[string]int{}, map[[2]string]bool{}
	for _, end := range r.ends {
		key := [2]string{end.Session, end.Turn}
		if got[key] {
			v.find(EndsInOrder, "the daemon has the end of the turn %s twice", end.Turn)
			continue
		}
		got[key] = true
		if want := next[end.Session] + 1; end.Number != want {
			v.find(EndsInOrder, "the end of the turn %s of the session %s came with the number %d where %d is next", end.Turn, end.Session, end.Number, want)
		}
		next[end.Session]++
		own := turns[end.Turn]
		if own.Conversation == "" {
			v.find(Unknown, "no copy of the journal has the turn %s, so its session and generation are not judged", end.Turn)
			continue
		}
		if end.Session != own.Conversation {
			v.find(EndsInOrder, "the end of the turn %s came under the session %s, and it ran in %s", end.Turn, end.Session, own.Conversation)
		}
		if generation := "g" + strconv.Itoa(end.Generation); generation != own.Run {
			v.find(EndsInOrder, "the end of the turn %s came under the generation %s, and it ran in %s", end.Turn, generation, cmp.Or(own.Run, "none"))
		}
		if own.Reason != "" && end.Reason != own.Reason {
			v.find(EndsInOrder, "the end of the turn %s came as %s, and it ended as %s", end.Turn, end.Reason, own.Reason)
		}
	}
	for session, ended := range r.journal.Ended {
		if next[session] != ended {
			v.find(EndsInOrder, "the daemon has %d of %d ends of the session %s", next[session], ended, session)
		}
	}
	for session, has := range next {
		if _, known := r.journal.Ended[session]; known {
			continue
		}
		var ended int
		for _, copied := range r.earlier {
			ended = max(ended, copied.Ended[session])
		}
		if has > ended {
			v.find(EndsInOrder, "the daemon has %d ends of the session %q, of which the journals have %d", has, session, ended)
		}
	}
	for _, end := range r.refused {
		v.find(EndsInOrder, "the daemon refused the end of the turn %s: %s", end.Turn, end.Why)
	}
}
