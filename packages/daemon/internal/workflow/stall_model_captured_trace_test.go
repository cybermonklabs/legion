package workflow

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
)

// This converts observations, not daemon behaviour. Every action and assertion is
// the same as the former trace_check.py converter, including its historical header.
// Keep the committed run exact: a changed observation must change its generated run.
func TestStallNoticeCapturedTraceAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "tests/models/stall-notice/traces")
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("cannot enumerate captured stall-notice traces: %v (%d files)", err, len(files))
	}
	modelreplay.Quint(t) // Missing or unpinned tools must fail, not skip the replay.
	for _, trace := range files {
		t.Run(filepath.Base(trace), func(t *testing.T) {
			stem := strings.TrimSuffix(trace, filepath.Ext(trace))
			var controls []capturedTraceControl
			data, err := os.ReadFile(stem + ".controls.json")
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &controls); err != nil || len(controls) == 0 {
				t.Fatalf("cannot read captured-trace controls: %v (%d controls)", err, len(controls))
			}
			generated := filepath.Join(dir, capturedNonWord.ReplaceAllString(filepath.Base(stem), "_")+".qnt")
			// A drop control must fail first. A passing replay alone cannot establish
			// that the check sees a missing delivery.
			for _, control := range controls {
				t.Run("control/"+control.Name, func(t *testing.T) {
					if control.Name == "" || len(control.Drop) == 0 || control.RefusedAt < 1 {
						t.Fatalf("incomplete captured-trace control: %+v", control)
					}
					scratch := t.TempDir()
					text, err := convertCapturedTrace(trace, scratch, control.Drop, nil)
					if err != nil {
						t.Fatalf("converter refused the control, not the model: %v", err)
					}
					file := filepath.Join(scratch, capturedModuleName(trace)+".qnt")
					if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
					t.Logf("converted %s sha256=%x", file, sha256.Sum256([]byte(text)))
					refused := runCapturedTrace(t, file)
					if refused == nil {
						t.Fatalf("model accepted the trace without seq %v", control.Drop)
					}
					if refused.seq != control.RefusedAt {
						t.Fatalf("model refused at %s, want seq %d\n%s", refused.where, control.RefusedAt, refused.output)
					}
					state := capturedState(t, trace, scratch, control.Drop, refused)
					t.Logf("seq %v removed: model refused at %s\n%s\n%s", control.Drop, refused.where, refused.error, state)
				})
			}
			t.Run("freshness", func(t *testing.T) {
				text, err := convertCapturedTrace(trace, dir, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				committed, err := os.ReadFile(generated)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(committed, []byte(text)) {
					t.Fatalf("%s is not the conversion of %s", generated, trace)
				}
				t.Logf("%s matches the conversion (%d bytes)", generated, len(text))
			})
			t.Run("replay", func(t *testing.T) {
				if refused := runCapturedTrace(t, generated); refused != nil {
					state := capturedState(t, trace, t.TempDir(), nil, refused)
					t.Fatalf("model refused at %s\n%s\n%s", refused.where, refused.error, state)
				}
				t.Log("model accepts the captured run")
			})
		})
	}
}

type capturedTraceControl struct {
	Name      string `json:"name"`
	Drop      []int  `json:"drop"`
	RefusedAt int    `json:"refusedAt"`
}

type capturedSeedIssue struct {
	Key, Head, Base, Phase string
	PullRequest            int
	RoleTopics             map[string]string
	Strict, Conflicting    bool
	Required               []string
}

type capturedEvent struct {
	Seq                                                   int
	At, Source, Msg, Topic, Message, Payload, Event, Name string
	Base, Read, Path                                      string
	Status, PullRequest                                   int
	Conflicting                                           bool
	Issues                                                []capturedSeedIssue
	Answers                                               []struct {
		Number          int
		Head, Mergeable string
	}
	Attrs struct {
		Issue, Claim, From, To, Head, ReadAt, Role, Phase string
		PullRequest                                       int
		Unread                                            string
	}
}

type capturedRow struct {
	issue, kind, role string
	head              int
	phase             string
}

func (r capturedRow) quint() string {
	return fmt.Sprintf("{ issue: %s, kind: %s, role: %s, head: %d, phase: %s }", cq(r.issue), cq(r.kind), cq(r.role), r.head, cq(r.phase))
}

type capturedAnswer struct {
	head      int
	mergeable string
}

type capturedDecision struct {
	msg  string
	head int
}

type capturedStep struct {
	action, what, issue, kind, phase, stage string
	seq, number                             int // seq zero denotes a synthetic clock tick.
	answer                                  *capturedAnswer
	decisions                               []capturedDecision
	queues                                  []capturedRow
	delivers                                *capturedRow
}

type capturedConverter struct {
	events      []capturedEvent
	ids         []string
	issues      map[string]capturedSeedIssue
	byKey       map[string]string
	byNumber    map[int]string
	byTopic     map[string][2]string
	heads       map[string]map[string]int
	conflicting map[string]bool
	phase       map[string]string
	aging       map[string]int
	nextTick    int64
	stage       string
	steps       []*capturedStep
}

var capturedLine = []string{"implementing", "testing", "reviewing", "accepting", "retro", "merging"}

const (
	capturedFirstRead    = "workflow: a conflict read waits for a second read"
	capturedNotConfirmed = "workflow: a second read did not confirm the conflict"
	capturedConfirmed    = "workflow: a confirmed conflict needs no merge yet"
	capturedTick         = int64(30 * time.Second)
)

var capturedNotice = regexp.MustCompile(`^Pull request https://github\.com/[^/\s]+/[^/\s]+/pull/(\d+) at (\S+) conflicts with (\S+)\. No merge forward (?:was requested|request is open)\.$`)
var capturedTime = regexp.MustCompile(`^\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:\.\d{1,9})?(?:Z| \+0000 UTC)$`)
var capturedNonWord = regexp.MustCompile(`\W`)

func cq(value string) string { return strconv.Quote(value) }

func capturedModuleName(trace string) string {
	stem := strings.TrimSuffix(filepath.Base(trace), filepath.Ext(trace))
	return capturedNonWord.ReplaceAllString(stem, "_") + "_trace"
}

func capturedOwner(phase string) string {
	switch phase {
	case "planning":
		return "planner"
	case "implementing", "retro":
		return "implementer"
	case "testing":
		return "tester"
	case "reviewing":
		return "reviewer"
	case "merging":
		return "merger"
	default:
		return "architect"
	}
}

func capturedNanos(text string) (int64, error) {
	if !capturedTime.MatchString(text) {
		return 0, fmt.Errorf("not a UTC time: %q", text)
	}
	text = strings.Replace(strings.TrimSuffix(text, " +0000 UTC"), " ", "T", 1)
	if !strings.HasSuffix(text, "Z") {
		text += "Z"
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return 0, err
	}
	return at.UnixNano(), nil
}

func loadCapturedTrace(path string, drop []int) ([]capturedEvent, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var events []capturedEvent
	known := make(map[int]bool)
	scan := bufio.NewScanner(file)
	for line := 1; scan.Scan(); line++ {
		if len(bytes.TrimSpace(scan.Bytes())) == 0 {
			continue
		}
		var event capturedEvent
		if err := json.Unmarshal(scan.Bytes(), &event); err != nil {
			return nil, fmt.Errorf("%s:%d: not a trace event: %w", path, line, err)
		}
		known[event.Seq] = true
		if !slices.Contains(drop, event.Seq) {
			events = append(events, event)
		}
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	for _, seq := range drop {
		if !known[seq] {
			return nil, fmt.Errorf("%s: no event with seq %d", path, seq)
		}
	}
	return events, nil
}

func newCapturedConverter(events []capturedEvent) (*capturedConverter, error) {
	if len(events) == 0 || events[0].Source != "seed" || len(events[0].Issues) == 0 {
		return nil, fmt.Errorf("the trace does not start with its seed")
	}
	c := &capturedConverter{
		events: events, stage: "seed and boot", issues: map[string]capturedSeedIssue{},
		byKey: map[string]string{}, byNumber: map[int]string{}, byTopic: map[string][2]string{},
		heads: map[string]map[string]int{}, conflicting: map[string]bool{}, phase: map[string]string{}, aging: map[string]int{},
	}
	for index, issue := range events[0].Issues {
		id := string(rune('A' + index))
		c.ids = append(c.ids, id)
		c.issues[id], c.byKey[issue.Key], c.byNumber[issue.PullRequest] = issue, id, id
		c.heads[id] = map[string]int{issue.Head: 0}
		c.conflicting[id], c.phase[id] = issue.Conflicting, issue.Phase
		for role, topic := range issue.RoleTopics {
			c.byTopic[topic] = [2]string{id, role}
		}
	}
	return c, nil
}

func (c *capturedConverter) model(key string, number, seq int) (string, error) {
	id := c.byNumber[number]
	if key != "" {
		id = c.byKey[key]
	}
	if id == "" {
		return "", fmt.Errorf("seq %d: issue or pull request absent from seed (%s/%d)", seq, key, number)
	}
	return id, nil
}

func (c *capturedConverter) head(id, sha string, seq int) (int, error) {
	head, found := c.heads[id][sha]
	if !found {
		return 0, fmt.Errorf("seq %d: head %q of %s is none the trace pushed", seq, sha, id)
	}
	return head, nil
}

func (c *capturedConverter) add(action string, seq int, what, issue, kind string) *capturedStep {
	step := &capturedStep{action: action, seq: seq, what: what, issue: issue, kind: kind, stage: c.stage}
	c.steps = append(c.steps, step)
	return step
}

func (c *capturedConverter) rules() string {
	first := c.issues[c.ids[0]]
	return fmt.Sprintf("unread: false, strict: %t, required: %t", first.Strict, len(first.Required) != 0)
}

func (c *capturedConverter) phases() string {
	parts := make([]string, 0, len(c.ids))
	for _, id := range c.ids {
		parts = append(parts, cq(id)+" -> "+cq(c.phase[id]))
	}
	return strings.Join(parts, ", ")
}

func (c *capturedConverter) conflicts() string {
	parts := make([]string, 0, len(c.ids))
	for _, id := range c.ids {
		parts = append(parts, fmt.Sprintf("%s -> %t", cq(id), c.conflicting[id]))
	}
	return strings.Join(parts, ", ")
}

func (c *capturedConverter) convert() error {
	c.add(fmt.Sprintf("initWith(Map(%s), Map(%s), { %s })", c.phases(), c.conflicts(), c.rules()), 1,
		"seed: each issue in its phase, its pull request open at its head", "", "env")
	for _, id := range c.ids {
		c.add("applyHeadEvent("+cq(id)+")", 1, "seed: the record of "+id+"'s pull request at its head", id, "env")
	}
	for _, id := range c.ids {
		c.add("compute("+cq(id)+")", 1, "seed: GitHub has computed "+id+"'s head", id, "env")
	}
	for _, id := range c.ids {
		roles := []string{"architect"}
		if owner := capturedOwner(c.phase[id]); owner != "architect" {
			roles = append(roles, owner)
		}
		for _, role := range roles {
			c.add(fmt.Sprintf("crashWith(%s, %s)", cq(id), cq(role)), 1,
				fmt.Sprintf("seed: no session holds %s's %s until a launch of its claim registers", id, role), id, "env")
		}
	}
	for index := 1; index < len(c.events); index++ {
		event := c.events[index]
		at, err := capturedNanos(event.At)
		if err != nil {
			return err
		}
		for c.nextTick != 0 && c.nextTick <= at {
			c.add("tick", 0, "30 seconds of the daemon's clock with a first read waiting", "", "tick")
			for id, age := range c.aging {
				c.aging[id] = min(age+1, 2)
			}
			c.nextTick += capturedTick
			c.stopClockIfConfirmed()
		}
		switch event.Source {
		case "daemon":
			err = c.daemon(event)
		case "github":
			err = c.github(index, event)
		case "envoy":
			err = c.envoy(event)
		case "driver":
			err = c.driver(event)
		default:
			err = fmt.Errorf("seq %d: unknown event source %q", event.Seq, event.Source)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *capturedConverter) stopClockIfConfirmed() {
	for _, age := range c.aging {
		if age < 2 {
			return
		}
	}
	c.nextTick = 0
}

func (c *capturedConverter) daemon(e capturedEvent) error {
	a, seq := e.Attrs, e.Seq
	switch {
	case e.Msg == "legion daemon started":
		c.add("restart", seq, "the daemon starts: it reads every open pull request (readIssuesAtStart)", "", "env")
	case e.Msg == "api: claim registered":
		at, found := c.byTopic["notifications.role."+a.Claim]
		if !found {
			return fmt.Errorf("seq %d: claim absent from seed: %s", seq, a.Claim)
		}
		c.add(fmt.Sprintf("launchWith(%s, %s)", cq(at[0]), cq(at[1])), seq,
			fmt.Sprintf("%s's %s registers its session", at[0], at[1]), at[0], "launch")
	case e.Msg == "workflow: phase changed":
		id, err := c.model(a.Issue, 0, seq)
		if err != nil {
			return err
		}
		if c.phase[id] != a.From {
			return fmt.Errorf("seq %d: %s moves from %s, but the trace has %s", seq, id, a.From, c.phase[id])
		}
		src, dst := slices.Index(capturedLine, a.From), slices.Index(capturedLine, a.To)
		action := ""
		if src >= 0 && dst == src+1 {
			action = "advance"
		} else if a.To == "implementing" && src > 0 {
			action = "moveBack"
		} else {
			return fmt.Errorf("seq %d: %s moves from %s to %s outside the model's line", seq, id, a.From, a.To)
		}
		step := c.add(action+"("+cq(id)+")", seq, fmt.Sprintf("%s moves from %s to %s", id, a.From, a.To), id, "move")
		step.phase, c.phase[id] = a.To, a.To
	case e.Msg == capturedFirstRead || e.Msg == capturedNotConfirmed || e.Msg == capturedConfirmed:
		id, err := c.model(a.Issue, 0, seq)
		if err != nil {
			return err
		}
		var applied *capturedStep
		for _, step := range slices.Backward(c.steps) {
			if step.issue == id && step.kind == "apply" {
				applied = step
				break
			}
		}
		if applied == nil {
			return fmt.Errorf("seq %d: daemon logged %q for %s before any read", seq, e.Msg, id)
		}
		head, err := c.head(id, a.Head, seq)
		if err != nil {
			return err
		}
		applied.decisions = append(applied.decisions, capturedDecision{e.Msg, head})
		if e.Msg == capturedFirstRead {
			at, err := capturedNanos(a.ReadAt)
			if err != nil {
				return err
			}
			if c.nextTick == 0 {
				c.nextTick = at + capturedTick
			}
			c.aging[id] = 0
		} else {
			delete(c.aging, id)
			c.stopClockIfConfirmed()
		}
		if e.Msg == capturedConfirmed && a.Phase != c.phase[id] {
			return fmt.Errorf("seq %d: confirmed conflict names phase %s, trace has %s", seq, a.Phase, c.phase[id])
		}
	case e.Msg == "workflow: merge forward asked" || strings.HasPrefix(e.Msg, "outbox merge-forward message"):
		return fmt.Errorf("seq %d: merge forward outside the captured trace's scope: %s", seq, e.Msg)
	case e.Msg == "outbox conflict confirm finished without a read":
		id, err := c.model(a.Issue, 0, seq)
		if err != nil {
			return err
		}
		c.add("confirmRowWith("+cq(id)+", false, false)", seq,
			id+"'s second read finds its first read left behind and reads nothing", id, "confirm")
	case strings.HasPrefix(e.Msg, "outbox conflict notice finished undelivered"):
		id, err := c.model(a.Issue, 0, seq)
		if err != nil {
			return err
		}
		head, err := c.head(id, a.Head, seq)
		if err != nil {
			return err
		}
		return c.deliver(id, a.Role, head, seq, fmt.Sprintf("%s's conflict notice to its %s ends undelivered", id, a.Role))
	}
	return nil
}

func (c *capturedConverter) github(index int, e capturedEvent) error {
	for _, answer := range e.Answers {
		if e.Read == "pull" && c.reviewBaseRead(index, answer.Number) {
			continue
		}
		id, err := c.model("", answer.Number, e.Seq)
		if err != nil {
			return err
		}
		head, err := c.head(id, answer.Head, e.Seq)
		if err != nil {
			return err
		}
		var confirm, rules *capturedEvent
		for next := index + 1; next < len(c.events); next++ {
			later := &c.events[next]
			if later.Source == "github" && slices.ContainsFunc(later.Answers, func(a struct {
				Number          int
				Head, Mergeable string
			}) bool {
				return a.Number == answer.Number
			}) {
				break
			}
			if later.Source == "daemon" {
				if confirm == nil && strings.HasPrefix(later.Msg, "outbox conflict confirm:") && later.Attrs.Issue == c.issues[id].Key {
					confirm = later
				}
				if rules == nil && later.Msg == "github: read the base's rules for a conflicting head" && later.Attrs.PullRequest == answer.Number {
					rules = later
				}
			}
		}
		fail := rules != nil && rules.Attrs.Unread != ""
		var read *capturedStep
		if confirm != nil {
			read = c.add(fmt.Sprintf("confirmRowWith(%s, %t, %t)", cq(id), fail, strings.Contains(confirm.Msg, "at the last attempt")), e.Seq,
				fmt.Sprintf("%s's second read: GitHub answers %s for %s", id, answer.Mergeable, answer.Head), id, "confirm")
		} else {
			read = c.add(fmt.Sprintf("readWith(%s, %t)", cq(id), fail), e.Seq,
				fmt.Sprintf("a read of %s: GitHub answers %s for %s (%s %s)", id, answer.Mergeable, answer.Head, e.Read, e.Path), id, "read")
		}
		if answer.Mergeable == "UNKNOWN" && confirm != nil {
			continue
		}
		read.answer = &capturedAnswer{head, answer.Mergeable}
		applied := c.add("applyRead("+cq(id)+", 0)", e.Seq, "the daemon applies that answer of "+id, id, "apply")
		applied.answer = read.answer
	}
	return nil
}

// reviewBaseRead is whether the REST read of pull request number at index is a reviewer's launch
// reading the base its diff is taken from (the daemon's readReviewBase), which the daemon applies
// as no merge state: its log names that reviewer's launch before any merge state of the pull
// request. Such a read is no read of the model.
func (c *capturedConverter) reviewBaseRead(index, number int) bool {
	for next := index + 1; next < len(c.events); next++ {
		later := &c.events[next]
		switch {
		case later.Source != "daemon":
		case later.Msg == "workflow: GitHub's merge state of a pull request was read" && later.Attrs.PullRequest == number:
			return false
		case later.Msg == "supervise: launched" && strings.HasSuffix(later.Attrs.Claim, "-reviewer"):
			return true
		}
	}
	return false
}

func (c *capturedConverter) envoy(e capturedEvent) error {
	at, found := c.byTopic[e.Topic]
	if !found {
		return nil
	}
	id, role := at[0], at[1]
	if notice := capturedNotice.FindStringSubmatch(e.Message); notice != nil {
		if e.Status != 200 {
			return fmt.Errorf("seq %d: listener refused %s's notice to %s (%d)", e.Seq, id, role, e.Status)
		}
		number, err := strconv.Atoi(notice[1])
		if err != nil {
			return err
		}
		actual, err := c.model("", number, e.Seq)
		if err != nil {
			return err
		}
		if actual != id {
			return fmt.Errorf("seq %d: notice for pull request %d on %s's topic", e.Seq, number, id)
		}
		head, err := c.head(id, notice[2], e.Seq)
		if err != nil {
			return err
		}
		return c.deliver(id, role, head, e.Seq, fmt.Sprintf("%s's conflict notice reaches its %s's session", id, role))
	}
	var payload struct{ Kind string }
	if json.Unmarshal([]byte(e.Payload), &payload) == nil && payload.Kind != "" {
		if payload.Kind == "checks-red" {
			return fmt.Errorf("seq %d: checks-red notice outside the captured trace's scope", e.Seq)
		}
		return nil
	}
	return fmt.Errorf("seq %d: message on %s's %s topic outside the conversion: %q", e.Seq, id, role, e.Message)
}

func (c *capturedConverter) driver(e capturedEvent) error {
	switch e.Event {
	case "step":
		c.stage = e.Name
	case "github-conflicts":
		id, err := c.model("", e.PullRequest, e.Seq)
		if err != nil {
			return err
		}
		c.conflicting[id] = e.Conflicting
	case "base-push":
		var onto []string
		for _, id := range c.ids {
			if c.issues[id].Base == e.Base {
				onto = append(onto, id)
			}
		}
		if len(onto) == 0 {
			return fmt.Errorf("seq %d: no seeded pull request is on pushed base %s", e.Seq, e.Base)
		}
		c.add("pushBaseWith(Map("+c.conflicts()+"), false)", e.Seq,
			fmt.Sprintf("a push onto %s (the pull request of %s); the model has one base", e.Base, strings.Join(onto, ", ")), "", "env")
		for _, id := range c.ids {
			c.add("compute("+cq(id)+")", e.Seq, "GitHub computes "+id+"'s head on the pushed base", id, "env")
		}
		c.add("applyBaseEvent", e.Seq, "the daemon applies the push onto "+e.Base+" (basePush)", "", "env")
	default:
		return fmt.Errorf("seq %d: unknown driver event %q", e.Seq, e.Event)
	}
	return nil
}

func (c *capturedConverter) deliver(id, role string, head, seq int, what string) error {
	var queued *capturedStep
	for _, step := range slices.Backward(c.steps) {
		if step.issue != id {
			continue
		}
		confirmed := slices.ContainsFunc(step.decisions, func(d capturedDecision) bool { return d.msg == capturedConfirmed })
		if step.kind == "apply" && confirmed || step.kind == "move" || step.kind == "launch" && strings.HasSuffix(step.action, ", "+cq(role)+")") {
			queued = step
			break
		}
	}
	if queued == nil {
		return fmt.Errorf("seq %d: no earlier step queues %s's notice to %s", seq, id, role)
	}
	phase := c.issues[id].Phase
	for _, step := range c.steps {
		if step.issue == id && step.phase != "" {
			phase = step.phase
		}
		if step == queued {
			break
		}
	}
	row := capturedRow{id, "notice", role, head, phase}
	queued.queues = append(queued.queues, row)
	step := c.add("deliver("+row.quint()+")", seq, what, id, "deliver")
	step.delivers = &row
	return nil
}

type capturedDebug struct {
	step   int
	expect bool
}

func convertCapturedTrace(trace, outDir string, drop []int, debug *capturedDebug) (string, error) {
	events, err := loadCapturedTrace(trace, drop)
	if err != nil {
		return "", err
	}
	c, err := newCapturedConverter(events)
	if err != nil {
		return "", err
	}
	if err := c.convert(); err != nil {
		return "", err
	}
	modelDir := filepath.Dir(filepath.Dir(trace))
	modelImport, err := filepath.Rel(outDir, filepath.Join(modelDir, "stall_notice"))
	if err != nil {
		return "", err
	}
	return c.module(filepath.Base(trace), capturedModuleName(trace), filepath.ToSlash(modelImport), debug), nil
}

func (c *capturedConverter) module(source, name, modelImport string, debug *capturedDebug) string {
	if debug != nil {
		name += "_debug"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "// -*- mode: Bluespec; -*-\n// Generated by trace_check.py from %s. Do not edit: convert the trace again.\n", source)
	b.WriteString("/// One run of scripts/e2e/conflict-no-takeover.sh as a run of the stall-notice model. The issues:\n")
	var quotedIDs, quotedLine, quotedPhases []string
	heads := 3
	for _, id := range c.ids {
		issue := c.issues[id]
		required, _ := json.Marshal(issue.Required)
		// json.dumps separates array elements with a space.
		required = bytes.ReplaceAll(required, []byte(","), []byte(", "))
		fmt.Fprintf(&b, "///   %s: %s, pull request #%d at %s onto %s (rules: required %s, strict %t), %s at the seed\n",
			id, issue.Key, issue.PullRequest, issue.Head, issue.Base, required, issue.Strict, issue.Phase)
		quotedIDs = append(quotedIDs, cq(id))
		if phase := cq(issue.Phase); !slices.Contains(quotedPhases, phase) {
			quotedPhases = append(quotedPhases, phase)
		}
		for _, head := range c.heads[id] {
			heads = max(heads, head)
		}
	}
	if len(c.ids) > 1 {
		b.WriteString("/// The model has one base and one set of rules: the first issue's.\n")
	}
	for _, phase := range capturedLine {
		quotedLine = append(quotedLine, cq(phase))
	}
	issues, line := strings.Join(quotedIDs, ", "), strings.Join(quotedLine, ", ")
	fmt.Fprintf(&b, "module %s {\n  import stall_notice(\n    ISSUES = Set(%s),\n    LINE = List(%s),\n", name, issues, line)
	fmt.Fprintf(&b, "    SCENARIOS = Set({ issues: Set(%s), line: List(%s), phases: Set(%s), rules: Set({ %s }), conflicts: Set(true, false), held: Set(false), redeliver: false, maxInflight: 2, limits: { head: %d, base: 9, lost: 0, restarts: 9, ruleFails: 9, back: 9, close: 9, crash: 9, holds: 0, adv: 99 } }),\n", issues, line, strings.Join(quotedPhases, ", "), c.rules(), heads)
	fmt.Fprintf(&b, "    MAX_HEAD = %d,\n    MAX_INFLIGHT = 1,\n    MAIN_RULES = false,\n    ALL_ROWS = true,\n  ).* from %s\n", heads, cq(modelImport))
	observed := capturedObserved{phase: map[string]string{}, outbox: map[capturedRow]bool{}, first: map[string]int{}, conflicting: map[string]int{}}
	for _, id := range c.ids {
		observed.phase[id], observed.first[id], observed.conflicting[id] = c.issues[id].Phase, -1, -1
	}
	for index, step := range c.steps {
		step.number = index + 1
	}
	included := c.steps
	if debug != nil {
		end := debug.step
		if !debug.expect {
			end--
		}
		if end == 0 {
			return ""
		}
		included = included[:end]
	}
	previous, stage := "", ""
	for start := 0; start < len(included); start += 5 {
		chunk := included[start:min(start+5, len(included))]
		fmt.Fprintf(&b, "\n  run upToStep%d =\n", chunk[len(chunk)-1].number)
		for index, step := range chunk {
			if step.stage != stage {
				stage = step.stage
				indent := "      "
				if index == 0 {
					indent = "    "
				}
				fmt.Fprintf(&b, "%s// the e2e's %s\n", indent, stage)
			}
			where := fmt.Sprintf("step %d", step.number)
			if step.seq != 0 {
				where += fmt.Sprintf(", seq %d", step.seq)
			}
			switch {
			case index != 0:
				fmt.Fprintf(&b, "      .then(%s) // %s: %s\n", step.action, where, step.what)
			case previous == "":
				fmt.Fprintf(&b, "    %s // %s: %s\n", step.action, where, step.what)
			default:
				fmt.Fprintf(&b, "    %s.then(%s) // %s: %s\n", previous, step.action, where, step.what)
			}
			if debug == nil {
				for _, expectation := range observed.expectations(step, c.ids) {
					fmt.Fprintf(&b, "      .expect(%s) // %s: %s\n", expectation[1], where, expectation[0])
				}
			}
		}
		previous = fmt.Sprintf("upToStep%d", chunk[len(chunk)-1].number)
	}
	if debug == nil {
		fmt.Fprintf(&b, "\n  run replayTest =\n    %s\n      .expect(safety) // after step %d: the model's safety claims hold on the run\n", previous, len(c.steps))
	} else {
		var shown []string
		for _, value := range []string{"rec", "outbox", "live", "mem", "gh"} {
			shown = append(shown, fmt.Sprintf("q::debug(%s, %s) == %s", cq(value), value, value))
		}
		fmt.Fprintf(&b, "\n  run debugTest =\n    %s\n      .expect(%s)\n", previous, strings.Join(shown, " and "))
	}
	b.WriteString("}\n")
	return b.String()
}

type capturedObserved struct {
	phase              map[string]string
	outbox             map[capturedRow]bool
	first, conflicting map[string]int
}

func (o *capturedObserved) expectations(step *capturedStep, ids []string) [][2]string {
	if step.phase != "" {
		o.phase[step.issue] = step.phase
	}
	for _, row := range step.queues {
		o.outbox[row] = true
	}
	if step.delivers != nil {
		delete(o.outbox, *step.delivers)
	}
	var out [][2]string
	if (step.kind == "read" || step.kind == "confirm") && step.answer != nil {
		q := cq(step.issue)
		out = append(out, [2]string{"GitHub's answer", fmt.Sprintf("mem.get(%s).inflight.length() == 1 and mem.get(%s).inflight[0].head == %d and mem.get(%s).inflight[0].mergeable == %s", q, q, step.answer.head, q, cq(step.answer.mergeable))})
	}
	if step.kind == "apply" {
		id, head := step.issue, step.answer.head
		if step.answer.mergeable == "MERGEABLE" {
			o.first[id] = -1
			if o.conflicting[id] == head {
				o.conflicting[id] = -1
			}
		}
		for _, decision := range step.decisions {
			switch decision.msg {
			case capturedFirstRead:
				o.first[id] = decision.head
			case capturedNotConfirmed:
				o.first[id] = -1
			case capturedConfirmed:
				o.first[id], o.conflicting[id] = -1, decision.head
			}
		}
		q := cq(id)
		out = append(out, [2]string{"the first read and the confirmed conflict the daemon logged", fmt.Sprintf("rec.get(%s).first.head == %d and rec.get(%s).conflicting == %d", q, o.first[id], q, o.conflicting[id])})
	}
	phases := make([]string, 0, len(ids))
	for _, id := range ids {
		phases = append(phases, fmt.Sprintf("rec.get(%s).phase == %s", cq(id), cq(o.phase[id])))
	}
	out = append(out, [2]string{"each issue's phase", strings.Join(phases, " and ")})
	rows := make([]capturedRow, 0, len(o.outbox))
	for row := range o.outbox {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b capturedRow) int {
		for _, pair := range [][2]string{{a.issue, b.issue}, {a.kind, b.kind}, {a.role, b.role}} {
			if cmp := strings.Compare(pair[0], pair[1]); cmp != 0 {
				return cmp
			}
		}
		if a.head != b.head {
			return a.head - b.head
		}
		return strings.Compare(a.phase, b.phase)
	})
	quotedRows := make([]string, 0, len(rows))
	for _, row := range rows {
		quotedRows = append(quotedRows, row.quint())
	}
	out = append(out, [2]string{"the outbox: the notices queued and not yet run", "outbox == Set(" + strings.Join(quotedRows, ", ") + ")"})
	return out
}

type capturedRefusal struct {
	step, seq int
	where     string
	error     string
	expect    bool
	output    string
}

var capturedQuintError = regexp.MustCompile(`Error \[QNT\d+\]: [^\n]*`)
var capturedQuintLine = regexp.MustCompile(`(?m)^\s+(\d+): `)
var capturedStepComment = regexp.MustCompile(`// (step (\d+)(?:, seq (\d+))?: .*)$`)
var capturedPassed = regexp.MustCompile(`\bpassed\b`)
var capturedModule = regexp.MustCompile(`(?m)^module (\w+)`)
var capturedDebugValue = regexp.MustCompile(`\[DEBUG\] (\w+)[ \n]`)
var capturedDebugEnd = regexp.MustCompile(`\n\s*\n`)

func runCapturedTrace(t *testing.T, file string) *capturedRefusal {
	t.Helper()
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	module := capturedModule.FindSubmatch(text)
	if module == nil {
		t.Fatalf("no module in %s", file)
	}
	cmd := exec.CommandContext(t.Context(), "quint", "test", file, "--main", string(module[1]), "--match", "^(replay|debug)Test$", "--backend=rust", "--max-samples=1", "--verbosity=3")
	cmd.Dir = filepath.Dir(file)
	cmd.Env = append(cmd.Environ(), "NO_COLOR=1", "FORCE_COLOR=0")
	out, runErr := cmd.CombinedOutput()
	output := string(out)
	if strings.Contains(output, "Fetching Rust evaluator") || strings.Contains(output, "Downloading Apalache") || t.Context().Err() != nil {
		t.Fatalf("Quint gave no verdict on %s: %v\n%s", file, runErr, output)
	}
	if runErr == nil && capturedPassed.MatchString(output) && !strings.Contains(output, "failed") {
		return nil
	}
	message := capturedQuintError.FindString(output)
	shown := ""
	if start := strings.Index(output, file); start >= 0 {
		shown = output[start:]
	}
	lines := capturedQuintLine.FindAllStringSubmatch(shown, -1)
	if message == "" || len(lines) == 0 {
		t.Fatalf("Quint named no refused step of %s: %v\n%s", file, runErr, output)
	}
	line := 0
	for _, found := range lines {
		number, _ := strconv.Atoi(found[1])
		line = max(line, number)
	}
	source := strings.Split(string(text), "\n")
	if line < 1 || line > len(source) {
		t.Fatalf("Quint named invalid line %d of %s\n%s", line, file, output)
	}
	expect := strings.Contains(message, "Expect condition does not hold")
	for !expect && line > 1 && (strings.Contains(source[line-1], ".expect(") || !strings.Contains(source[line-1], "// step")) {
		line--
	}
	step := capturedStepComment.FindStringSubmatch(source[line-1])
	if step == nil {
		t.Fatalf("%s:%d names no step: %s\n%s", file, line, source[line-1], output)
	}
	number, _ := strconv.Atoi(step[2])
	seq, _ := strconv.Atoi(step[3])
	return &capturedRefusal{number, seq, step[1], message, expect, output}
}

func capturedState(t *testing.T, trace, scratch string, drop []int, refused *capturedRefusal) string {
	t.Helper()
	text, err := convertCapturedTrace(trace, scratch, drop, &capturedDebug{refused.step, refused.expect})
	if err != nil {
		t.Fatal(err)
	}
	if text == "" {
		return "(none: the run refused its first step)"
	}
	file := filepath.Join(scratch, capturedModuleName(trace)+"_debug.qnt")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	// Debug runs have no observations to reject. Retain their stdout for the
	// state, rather than treating a checker crash as a successful control.
	cmd := exec.CommandContext(t.Context(), "quint", "test", file, "--main", capturedModuleName(trace)+"_debug", "--match", "^debugTest$", "--backend=rust", "--max-samples=1", "--verbosity=3")
	cmd.Dir = scratch
	cmd.Env = append(cmd.Environ(), "NO_COLOR=1", "FORCE_COLOR=0")
	out, err := cmd.CombinedOutput()
	if err != nil || !capturedPassed.Match(out) || bytes.Contains(out, []byte("Fetching Rust evaluator")) {
		t.Fatalf("Quint gave no state at step %d: %v\n%s", refused.step, err, out)
	}
	values := capturedDebugValue.FindAllStringSubmatchIndex(string(out), -1)
	if len(values) == 0 {
		t.Fatalf("Quint printed no state at step %d\n%s", refused.step, out)
	}
	var state strings.Builder
	for index, value := range values {
		end := len(out)
		if index+1 < len(values) {
			end = values[index+1][0]
		}
		body := out[value[1]:end]
		if blank := capturedDebugEnd.FindIndex(body); blank != nil {
			body = body[:blank[0]]
		}
		fmt.Fprintf(&state, "%s: %s\n", out[value[2]:value[3]], strings.Join(strings.Fields(string(body)), " "))
	}
	return state.String()
}
