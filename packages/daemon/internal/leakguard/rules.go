package leakguard

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/viper"
	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/report"
)

const (
	RulesSecret  = "LEGION_PRIVATE_NAME_RULES"
	RulesFileVar = RulesSecret + "_FILE"
)

const MaxRulesFile = 256 << 10

const (
	maxMatchShown   = 200
	maxContextShown = 120
	maxLinesShown   = 40
)

type RuleSet struct {
	detector *detect.Detector
	sha256   string
	lineSpan int
}

func (r *RuleSet) Count() int {
	return len(r.detector.Config.Rules)
}

func (r *RuleSet) SHA256() string {
	return r.sha256
}

func LoadRules(content []byte) (*RuleSet, error) {
	if len(content) > MaxRulesFile {
		return nil, fmt.Errorf("the rules are longer than %d bytes", MaxRulesFile)
	}
	sum := sha256.Sum256(content)
	return compileRules(content, hex.EncodeToString(sum[:]))
}

func compileRules(content []byte, sum string) (set *RuleSet, err error) {
	defer func() {
		if panicked := recover(); panicked != nil {
			set, err = nil, fmt.Errorf("the rules did not compile: %v", panicked)
		}
	}()
	vp := viper.New()
	vp.SetConfigType("toml")
	if err := vp.ReadConfig(bytes.NewReader(content)); err != nil {
		return nil, fmt.Errorf("the rules are not TOML: %s", oneLine.Replace(err.Error()))
	}
	if vp.IsSet("extend") {
		return nil, errors.New("the rules hold an [extend] section, which the guard does not read: write the extended rules into the file itself")
	}
	var raw config.ViperConfig
	if err := vp.UnmarshalExact(&raw); err != nil {
		return nil, fmt.Errorf("the rules are not gitleaks' rule format: %s", oneLine.Replace(err.Error()))
	}
	ids := make(map[string]bool, len(raw.Rules))
	for _, rule := range raw.Rules {
		if ids[rule.ID] {
			return nil, fmt.Errorf("the rules hold two rules of the id %q, and gitleaks would run the last of them alone", rule.ID)
		}
		ids[rule.ID] = true
	}
	cfg, err := raw.Translate()
	if err != nil {
		return nil, fmt.Errorf("the rules did not compile: %w", err)
	}
	if len(cfg.Rules) == 0 {
		return nil, errors.New("the rules hold no rule")
	}
	detector := detect.NewDetector(cfg)
	detector.IgnoreGitleaksAllow = true
	return &RuleSet{detector: detector, sha256: sum, lineSpan: rulesLineSpan(cfg)}, nil
}

func rulesLineSpan(cfg config.Config) int {
	span, near := 0, 0
	for _, rule := range cfg.Rules {
		if rule.Regex != nil {
			re, err := syntax.Parse(rule.Regex.String(), syntax.Perl)
			if err != nil {
				return -1
			}
			n := lineFeeds(re)
			if n < 0 {
				return -1
			}
			span = max(span, n)
		}
		for _, required := range rule.RequiredRules {
			if required.WithinLines == nil {
				return -1
			}
			near = max(near, *required.WithinLines)
		}
	}
	return span + near
}

func lineFeeds(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		return strings.Count(string(re.Rune), "\n")
	case syntax.OpCharClass:
		for i := 0; i+1 < len(re.Rune); i += 2 {
			if re.Rune[i] <= '\n' && '\n' <= re.Rune[i+1] {
				return 1
			}
		}
		return 0
	case syntax.OpAnyChar:
		return 1
	case syntax.OpCapture, syntax.OpQuest:
		return lineFeeds(re.Sub[0])
	case syntax.OpStar, syntax.OpPlus:
		if lineFeeds(re.Sub[0]) != 0 {
			return -1
		}
		return 0
	case syntax.OpRepeat:
		n := lineFeeds(re.Sub[0])
		switch {
		case n == 0:
			return 0
		case n < 0 || re.Max < 0:
			return -1
		}
		return n * re.Max
	case syntax.OpConcat:
		total := 0
		for _, sub := range re.Sub {
			n := lineFeeds(sub)
			if n < 0 {
				return -1
			}
			total += n
		}
		return total
	case syntax.OpAlternate:
		most := 0
		for _, sub := range re.Sub {
			n := lineFeeds(sub)
			if n < 0 {
				return -1
			}
			most = max(most, n)
		}
		return most
	}
	return 0
}

func ReadRulesContent(path string) ([]byte, error) {
	return readBounded(path, MaxRulesFile)
}

func readBounded(path string, bound int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, &boundedReadError{phrase: "could not be opened", err: withoutPath(err)}
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, int64(bound)+1))
	if err != nil {
		return nil, &boundedReadError{phrase: "could not be read", err: withoutPath(err)}
	}
	if len(content) > bound {
		return nil, &boundedReadError{phrase: fmt.Sprintf("is longer than %d bytes", bound), longer: true}
	}
	return content, nil
}

type boundedReadError struct {
	phrase string
	err    error
	longer bool
}

func (e *boundedReadError) Error() string {
	if e.err == nil {
		return e.phrase
	}
	return e.phrase + ": " + e.err.Error()
}

func (e *boundedReadError) Unwrap() error {
	return e.err
}

func withoutPath(err error) error {
	var path *fs.PathError
	if errors.As(err, &path) {
		return path.Err
	}
	return err
}

func (r *RuleSet) Check(ctx context.Context, what string, records ...Record) error {
	pass := r.newPass(ctx)
	for _, record := range records {
		if pass.add(record) != nil {
			break
		}
	}
	return pass.end(what)
}

type pass struct {
	ctx    context.Context
	rules  *RuleSet
	report shownReport
	err    error
}

func (r *RuleSet) newPass(ctx context.Context) *pass {
	return &pass{ctx: ctx, rules: r}
}

func (p *pass) add(record Record) error {
	if p.err == nil {
		p.err = p.rules.scan(p.ctx, record, &p.report)
	}
	return p.err
}

func (p *pass) end(what string) error {
	if p.err != nil {
		return &SetupFailure{What: what, Why: "the private-name rules did not finish", Err: p.err}
	}
	lines := p.report.lines()
	if len(lines) == 0 {
		return nil
	}
	return &Refusal{What: what, By: byRules, Lines: lines}
}

func (r *RuleSet) scan(ctx context.Context, record Record, rep *shownReport) error {
	return r.scanFrom(ctx, record, rep, 0)
}

func (r *RuleSet) scanFrom(ctx context.Context, record Record, rep *shownReport, from int) error {
	findings := r.detector.DetectContext(ctx, detect.Fragment{Raw: record.Text, FilePath: record.Path})
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(findings) == 0 {
		return nil
	}
	text := newRecordText(record.Text)
	places := make([]placed, len(findings))
	for i := range findings {
		places[i] = r.place(text, &findings[i])
	}
	slices.SortFunc(places, func(a, b placed) int {
		return cmp.Or(
			cmp.Compare(a.line, b.line),
			strings.Compare(a.finding.Description, b.finding.Description),
			strings.Compare(a.finding.Match, b.finding.Match),
			cmp.Compare(a.at, b.at),
		)
	})
	for _, p := range places {
		if from > 0 && (p.line < 0 || (p.found && p.at+len(p.finding.Match) <= from)) {
			continue
		}
		rep.add(text.reportLine(record, p))
	}
	return nil
}

type shownReport struct {
	shown []string
	left  int
}

func (s *shownReport) add(line string) {
	if slices.Contains(s.shown, line) {
		return
	}
	if len(s.shown) < maxLinesShown {
		s.shown = append(s.shown, line)
		return
	}
	s.left++
}

func (s *shownReport) lines() []string {
	if s.left == 0 {
		return s.shown
	}
	return append(s.shown, fmt.Sprintf("… and %d more matches not shown", s.left))
}

type recordText struct {
	text     string
	newlines []int
}

func newRecordText(text string) *recordText {
	t := &recordText{text: text}
	for at := 0; ; {
		i := strings.IndexByte(text[at:], '\n')
		if i < 0 {
			return t
		}
		t.newlines = append(t.newlines, at+i)
		at += i + 1
	}
}

func (t *recordText) start(k int) int {
	if k == 0 {
		return 0
	}
	return t.newlines[k-1] + 1
}

func (t *recordText) end(k int) int {
	if k < len(t.newlines) {
		return t.newlines[k]
	}
	return len(t.text)
}

func (t *recordText) lineOf(at int) int {
	k, _ := slices.BinarySearch(t.newlines, at)
	return k
}

type placed struct {
	finding  *report.Finding
	line, at int
	found    bool
}

func (r *RuleSet) place(text *recordText, finding *report.Finding) placed {
	if r.detector.Config.Rules[finding.RuleID].Regex == nil {
		return placed{finding: finding, line: -1}
	}
	k := min(max(finding.StartLine, 0), len(text.newlines))
	start := text.start(k)
	at := start + finding.StartColumn - 1
	if k > 0 {
		at--
	}
	for at >= 0 && at < len(text.text) && text.text[at] == '\n' {
		at++
	}
	if at < 0 || at > len(text.text) || !strings.HasPrefix(text.text[at:], finding.Match) {
		i := strings.Index(text.text[start:], finding.Match)
		if i < 0 {
			return placed{finding: finding, line: k, at: start}
		}
		at = start + i
	}
	return placed{finding: finding, line: text.lineOf(at), at: at, found: true}
}

func (t *recordText) reportLine(record Record, p placed) string {
	head := shownText(record.Label) + ": " + p.finding.Description + ": matched "
	if p.line < 0 {
		return head + "the path"
	}
	if record.Masked {
		return head + "[redacted] on line " + strconv.Itoa(max(record.FirstLine, 1)+p.line)
	}
	shown := p.finding.Match
	if len(shown) > maxMatchShown {
		shown = shown[:runeBack(shown, maxMatchShown, 0)]
	}
	match := shown
	if len(shown) < len(p.finding.Match) {
		match += "…"
	}
	begin, finish := t.start(p.line), t.end(p.line)
	end := p.at
	if p.found {
		end = min(p.at+len(shown), finish)
	}
	from := runeOn(t.text, max(begin, p.at-maxContextShown), p.at)
	to := runeBack(t.text, min(finish, end+maxContextShown), end)
	line := t.text[from:to]
	if from > begin {
		line = "…" + line
	}
	if to < finish {
		line += "…"
	}
	return head + strconv.Quote(match) + " on line " + strconv.Itoa(max(record.FirstLine, 1)+p.line) + ": " + strconv.Quote(line)
}

const (
	maxTextShown    = 200
	textShownBefore = 60
	textShownAfter  = 140
)

func shownText(text string) string {
	width, head := 0, 0
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		width += len(shownRune(text[i : i+size]))
		if width > maxTextShown {
			tail, kept := len(text), 0
			for tail > head {
				_, size := utf8.DecodeLastRuneInString(text[head:tail])
				if kept += len(shownRune(text[tail-size : tail])); kept > textShownAfter {
					break
				}
				tail -= size
			}
			return shownRunes(text[:head]) + "…" + shownRunes(text[tail:])
		}
		i += size
		if width <= textShownBefore {
			head = i
		}
	}
	return shownRunes(text)
}

func shownRunes(text string) string {
	var shown strings.Builder
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		shown.WriteString(shownRune(text[i : i+size]))
		i += size
	}
	return shown.String()
}

func shownRune(unit string) string {
	r, size := utf8.DecodeRuneInString(unit)
	if r != '\\' && (r != utf8.RuneError || size > 1) && strconv.IsPrint(r) {
		return unit
	}
	quoted := strconv.Quote(unit)
	return quoted[1 : len(quoted)-1]
}

func cutLabel(label string) string {
	if len(label) <= 2*maxTextShown {
		return label
	}
	return label[:runeBack(label, maxTextShown, 0)] + label[runeOn(label, len(label)-maxTextShown, len(label)):]
}

func runeBack(s string, i, floor int) int {
	for n := 1; n < utf8.UTFMax && i > floor && i < len(s) && !utf8.RuneStart(s[i]); n++ {
		i--
	}
	return i
}

func runeOn(s string, i, ceiling int) int {
	for n := 1; n < utf8.UTFMax && i < ceiling && i < len(s) && !utf8.RuneStart(s[i]); n++ {
		i++
	}
	return i
}
