package signinlog

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// The programs that write a Line.
const (
	Cipher = "cipher"
	Judge  = "envoy-login"
)

// The exit codes of a comparison.
const (
	ExitSame      = 0
	ExitDifferent = 1
	ExitUnread    = 2
	ExitTooLittle = 3
)

const (
	labelIsNewForMillis = 5000
	mostLastsApart      = 40
	mostHolesPercent    = 1
	mostExamples        = 3
)

// Log is what one program wrote about its sign-ins.
type Log struct {
	Lines       []Line
	WithoutLine []WithoutLine
	PassedOver  int // lines of anything else
}

// WithoutLine counts the sign-ins since a program's last report that have no Line.
type WithoutLine struct {
	At             time.Time
	LetIn, Refused int64
}

// ReadLog reads the log of one program: a JSON object in each line, as a pod writes it, or an array of
// objects, as gcloud writes it. It passes over the lines of another program.
func ReadLog(from io.Reader, program string) (Log, error) {
	var log Log
	failed := func(err error) (Log, error) {
		read := len(log.Lines) + len(log.WithoutLine) + log.PassedOver
		return Log{}, fmt.Errorf("after %d lines: %w", read, err)
	}
	for decoder := json.NewDecoder(from); ; {
		var value json.RawMessage
		if err := decoder.Decode(&value); errors.Is(err, io.EOF) {
			return log, nil
		} else if err != nil {
			return failed(err)
		}
		entries := []json.RawMessage{value}
		if value[0] == '[' {
			entries = nil
			if err := json.Unmarshal(value, &entries); err != nil {
				return failed(err)
			}
		}
		for _, entry := range entries {
			if err := log.take(entry, program); err != nil {
				return failed(err)
			}
		}
	}
}

func (l *Log) take(entry json.RawMessage, program string) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(entry, &members); err != nil {
		return err
	}
	payload, written := entry, members["time"]
	if inside, ok := members["jsonPayload"]; ok {
		payload, written, members = inside, members["timestamp"], nil
		if err := json.Unmarshal(payload, &members); err != nil {
			return err
		}
	}
	var message string
	_ = json.Unmarshal(members["message"], &message)
	switch message {
	case Message:
		var line Line
		if err := unmarshalWhole(members[Member], &line); err != nil {
			return fmt.Errorf("%q: %w", Message, err)
		}
		if line.Program == program {
			l.Lines = append(l.Lines, line)
			return nil
		}
	case MessageWithoutLine:
		var count struct {
			Program string `json:"program"`
			LetIn   int64  `json:"let_in"`
			Refused int64  `json:"refused"`
		}
		var at time.Time
		if err := json.Unmarshal(written, &at); err != nil {
			return fmt.Errorf("%q: %w", MessageWithoutLine, err)
		}
		if err := unmarshalWhole(payload, &count); err != nil {
			return fmt.Errorf("%q: %w", MessageWithoutLine, err)
		}
		if count.Program == program {
			l.WithoutLine = append(l.WithoutLine, WithoutLine{At: at, LetIn: count.LetIn, Refused: count.Refused})
			return nil
		}
	}
	l.PassedOver++
	return nil
}

func unmarshalWhole(raw json.RawMessage, into any) error {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	whole, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(whole, into)
}

// Who is a connection's name with its user.
type Who struct{ Name, User string }

// SessionOn stands for every session on a path, legacy where the path is empty.
func SessionOn(path string) Who { return Who{Name: "session/" + cmp.Or(path, "legacy")} }

func whoOf(line Line) Who {
	if line.Kind == "session" {
		return SessionOn(line.Path)
	}
	return Who{line.Name, line.User}
}

// Comparison is what the logs of two programs say about the sign-ins of the time that both cover.
type Comparison struct {
	From, To    time.Time
	Programs    [2]Program
	Rows        []Row
	Undecided   []Undecided
	Differences []Difference
	NotCompared []Who // expected, and never compared with a yes of both
	LetIn       int64 // the sign-ins that one of the two let in
	Holes       int64 // those of them that were not compared
}

// Program is one program's log within the time compared, but for PassedOver, which counts the whole log.
type Program struct {
	Name                    string
	Lines, PassedOver       int
	LetIn, Refused          int64 // sign-ins without a line
	MedianTook, LongestTook int64
}

// Row counts the sign-ins of one name, or those refused for one reason, at one set of servers.
type Row struct {
	Hub, Name, User, Refusal                      string
	Same, Different, Undecided, NoCipher, NoJudge int
}

// Undecided counts the sign-ins that were not compared because one program could not decide or read.
type Undecided struct {
	Program, Label string
	Count          int
}

// Difference is a group of sign-ins at which two lines differ in the same fields. Both lines are of one
// program where that program decided a sign-in twice.
type Difference struct {
	Fields             string
	Programs, Releases [2]string
	Count              int
	First              [][2]Line
}

// Compare compares the sign-ins of the time that both logs cover, less the margin at each end. It expects
// each name that Cipher let in during that time, and those of expected.
func Compare(cipher, judge Log, expected []Who, margin time.Duration) (Comparison, error) {
	lines := [2][]Line{byTime(cipher.Lines), byTime(judge.Lines)}
	if len(lines[0]) == 0 || len(lines[1]) == 0 {
		return Comparison{}, fmt.Errorf("no time that both logs cover: %d lines of %s and %d of %s", len(lines[0]), Cipher, len(lines[1]), Judge)
	}
	from := max(lines[0][0].At, lines[1][0].At) + margin.Milliseconds()
	to := min(lines[0][len(lines[0])-1].At, lines[1][len(lines[1])-1].At) - margin.Milliseconds()
	if from > to {
		return Comparison{}, fmt.Errorf("no time that both logs cover, less %s at each end", margin)
	}
	c := comparing{
		Comparison:    Comparison{From: time.UnixMilli(from).UTC(), To: time.UnixMilli(to).UTC()},
		labelsSince:   map[string]int64{},
		rows:          map[Row]*Row{},
		letIn:         map[place]bool{},
		compared:      map[place]bool{},
		comparedAtAny: map[Who]bool{},
	}
	for _, line := range lines[0] {
		for _, label := range []string{line.Link, line.List} {
			if _, known := c.labelsSince[label]; !known && label != "" {
				c.labelsSince[label] = line.At
			}
		}
	}
	within := func(line Line) bool { return from <= line.At && line.At <= to }
	c.Programs = [2]Program{c.program(Cipher, cipher, lines[0], within), c.program(Judge, judge, lines[1], within)}
	for _, s := range signIns(lines) {
		if slices.ContainsFunc(s[0], within) || slices.ContainsFunc(s[1], within) {
			c.take(s)
		}
	}
	return c.result(expected), nil
}

func byTime(lines []Line) []Line {
	return slices.SortedStableFunc(slices.Values(lines), func(a, b Line) int { return cmp.Compare(a.At, b.At) })
}

type signIn [2][]Line

func signIns(lines [2][]Line) []*signIn {
	type key struct{ hub, connection string }
	known := map[key]*signIn{}
	var inOrder []*signIn
	for program := range lines {
		for _, line := range lines[program] {
			of := key{line.Hub, line.Connection}
			if known[of] == nil {
				known[of] = &signIn{}
				inOrder = append(inOrder, known[of])
			}
			known[of][program] = append(known[of][program], line)
		}
	}
	return inOrder
}

type place struct {
	hub string
	who Who
}

type comparing struct {
	Comparison
	labelsSince     map[string]int64
	rows            map[Row]*Row
	letIn, compared map[place]bool
	comparedAtAny   map[Who]bool
}

func (c *comparing) program(name string, log Log, lines []Line, within func(Line) bool) Program {
	p := Program{Name: name, PassedOver: log.PassedOver}
	var took []int64
	for _, line := range lines {
		if within(line) {
			took = append(took, line.Took)
		}
	}
	if p.Lines = len(took); p.Lines > 0 {
		slices.Sort(took)
		p.MedianTook, p.LongestTook = took[len(took)/2], took[len(took)-1]
	}
	for _, count := range log.WithoutLine {
		if !count.At.Before(c.From) && !count.At.After(c.To) {
			p.LetIn += count.LetIn
			p.Refused += count.Refused
		}
	}
	c.Comparison.LetIn += p.LetIn
	c.Holes += p.LetIn
	return p
}

func (c *comparing) take(s *signIn) {
	var said [2]Line
	for program, lines := range s {
		if len(lines) > 0 {
			said[program] = slices.MinFunc(lines, func(a, b Line) int { return cmp.Compare(doubt(a), doubt(b)) })
		}
	}
	differs := false
	for program, lines := range s {
		for _, again := range lines {
			differs = c.differ(said[program], again) || differs
		}
	}
	row, hub, compared := c.row(said), cmp.Or(said[0].Hub, said[1].Hub), false
	switch {
	case len(s[0]) == 0:
		row.NoCipher++
	case len(s[1]) == 0:
		row.NoJudge++
	case !bothDecided(said[0], said[1]):
		row.Undecided++
		c.countUndecided(said)
	case c.differ(said[0], said[1]) || differs:
		row.Different++
		compared = true
	default:
		row.Same++
		compared = true
	}
	if said[0].Answer == Yes {
		c.letIn[place{hub, whoOf(said[0])}] = true
	}
	if said[0].Answer == Yes || said[1].Answer == Yes {
		c.LetIn++
		if !compared {
			c.Holes++
		}
	}
	if compared && said[0].Answer == Yes && said[1].Answer == Yes {
		c.compared[place{hub, whoOf(said[0])}] = true
		c.comparedAtAny[whoOf(said[0])] = true
		c.comparedAtAny[Who{said[0].Name, said[0].User}] = true
	}
}

func doubt(line Line) int {
	switch {
	case line.Undecided:
		return 2
	case line.Unread != "":
		return 1
	}
	return 0
}

func bothDecided(a, b Line) bool {
	return !a.Undecided && !b.Undecided && a.Unread == b.Unread && !slices.Contains(strings.Fields(a.Unread), "hold")
}

func (c *comparing) row(said [2]Line) *Row {
	of := Row{Hub: cmp.Or(said[0].Hub, said[1].Hub), Refusal: cmp.Or(said[0].Answer, said[1].Answer)}
	for _, line := range said {
		if line.Answer == Yes {
			who := whoOf(line)
			of.Name, of.User, of.Refusal = who.Name, who.User, ""
			break
		}
	}
	if c.rows[of] == nil {
		counts := of
		c.rows[of] = &counts
	}
	return c.rows[of]
}

func (c *comparing) countUndecided(said [2]Line) {
	for program, line := range said {
		of := Undecided{Program: c.Programs[program].Name, Label: line.Answer}
		switch {
		case line.Undecided:
		case line.Unread != "":
			of.Label = "let in, unread: " + line.Unread
		default:
			continue
		}
		i := slices.IndexFunc(c.Undecided, func(u Undecided) bool { return u.Program == of.Program && u.Label == of.Label })
		if i < 0 {
			i = len(c.Undecided)
			c.Undecided = append(c.Undecided, of)
		}
		c.Undecided[i].Count++
	}
}

func (c *comparing) differ(a, b Line) bool {
	fields := c.fieldsApart(a, b)
	if !bothDecided(a, b) || fields == "" {
		return false
	}
	of := Difference{Fields: fields, Programs: [2]string{a.Program, b.Program}, Releases: [2]string{a.Release, b.Release}}
	i := slices.IndexFunc(c.Differences, func(d Difference) bool {
		return d.Fields == of.Fields && d.Programs == of.Programs && d.Releases == of.Releases
	})
	if i < 0 {
		i = len(c.Differences)
		c.Differences = append(c.Differences, of)
	}
	group := &c.Differences[i]
	if group.Count++; group.Count <= mostExamples {
		group.First = append(group.First, [2]Line{a, b})
	}
	return true
}

func (c *comparing) fieldsApart(a, b Line) string {
	if a.Answer != b.Answer {
		return "answer"
	}
	var apart []string
	for _, field := range []struct {
		name string
		same bool
	}{
		{"name", a.Name == b.Name},
		{"user", a.User == b.User},
		{"account", a.Account == b.Account},
		{"rights", a.Rights == b.Rights},
		{"labels", a.Labels == b.Labels},
		{"path", a.Path == b.Path},
		{"link", c.sameLabel(a, b, a.Link, b.Link)},
		{"list", c.sameLabel(a, b, a.List, b.List)},
		{"lasts_s", max(a.Lasts-b.Lasts, b.Lasts-a.Lasts) <= mostLastsApart},
	} {
		if !field.same {
			apart = append(apart, field.name)
		}
	}
	return strings.Join(apart, ", ")
}

func (c *comparing) sameLabel(a, b Line, ofA, ofB string) bool {
	return ofA == ofB || c.isNew(ofA, a.At) || c.isNew(ofB, b.At)
}

func (c *comparing) isNew(label string, at int64) bool {
	since, known := c.labelsSince[label]
	return known && max(at-since, since-at) <= labelIsNewForMillis
}

func (c *comparing) result(expected []Who) Comparison {
	for _, row := range c.rows {
		c.Rows = append(c.Rows, *row)
	}
	slices.SortFunc(c.Rows, func(a, b Row) int {
		return cmp.Or(cmp.Compare(a.Hub, b.Hub), cmp.Compare(a.Refusal, b.Refusal), cmp.Compare(a.Name, b.Name), cmp.Compare(a.User, b.User))
	})
	for at := range c.letIn {
		if !c.compared[at] {
			c.NotCompared = append(c.NotCompared, at.who)
		}
	}
	for _, who := range expected {
		if !c.comparedAtAny[who] {
			c.NotCompared = append(c.NotCompared, who)
		}
	}
	slices.SortFunc(c.NotCompared, func(a, b Who) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.User, b.User))
	})
	c.NotCompared = slices.Compact(c.NotCompared)
	return c.Comparison
}

// Code is the exit code that the comparison ends with.
func (c Comparison) Code() int {
	switch {
	case len(c.Differences) > 0:
		return ExitDifferent
	case len(c.NotCompared) > 0 || c.tooManyHoles():
		return ExitTooLittle
	}
	return ExitSame
}

func (c Comparison) tooManyHoles() bool { return c.Holes*100 > c.LetIn*mostHolesPercent }

// Text is the comparison for a person to read.
func (c Comparison) Text() string {
	var text strings.Builder
	fmt.Fprintf(&text, "compared: %s to %s\n", c.From.Format(time.RFC3339), c.To.Format(time.RFC3339))
	for _, p := range c.Programs {
		fmt.Fprintf(&text, "%s: %d lines of sign-ins, took %d ms at the median and %d ms at most; without a line %d let in and %d refused; %d other lines in its log\n",
			p.Name, p.Lines, p.MedianTook, p.LongestTook, p.LetIn, p.Refused, p.PassedOver)
	}
	text.WriteByte('\n')
	table := tabwriter.NewWriter(&text, 0, 0, 2, ' ', 0)
	fmt.Fprintf(table, "HUB\tNAME\tUSER\tSAME\tDIFFERENT\tUNDECIDED\tNOT IN %s\tNOT IN %s\n", Cipher, Judge)
	for _, row := range c.Rows {
		name := row.Name
		if row.Refusal != "" {
			name = "refused: " + row.Refusal
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\n", cmp.Or(row.Hub, "-"), name, cmp.Or(row.User, "-"), row.Same, row.Different, row.Undecided, row.NoCipher, row.NoJudge)
	}
	_ = table.Flush()
	text.WriteByte('\n')
	for _, u := range c.Undecided {
		fmt.Fprintf(&text, "undecided: %s: %s: %d\n", u.Program, u.Label, u.Count)
	}
	for _, d := range c.Differences {
		fmt.Fprintf(&text, "different: %s: %d between %s %s and %s %s\n", d.Fields, d.Count, d.Programs[0], cmp.Or(d.Releases[0], "of no release"), d.Programs[1], cmp.Or(d.Releases[1], "of no release"))
		for _, both := range d.First {
			for _, line := range both {
				written, _ := json.Marshal(line)
				fmt.Fprintf(&text, "  %s\n", written)
			}
		}
	}
	for _, who := range c.NotCompared {
		fmt.Fprintf(&text, "not compared with a yes of both: %s\n", strings.TrimSpace(who.Name+" "+who.User))
	}
	fmt.Fprintf(&text, "not compared: %d of the %d sign-ins that one of the two let in\n", c.Holes, c.LetIn)
	switch c.Code() {
	case ExitDifferent:
		text.WriteString("result: the two decide differently\n")
	case ExitTooLittle:
		text.WriteString("result: no difference, but too little was compared\n")
	default:
		text.WriteString("result: the two decide the same\n")
	}
	return text.String()
}
