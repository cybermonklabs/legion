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
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/viper"
	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/report"
)

// RulesSecret is the launch secret that carries the deployment's private-name rule file to every
// launch the daemon makes, and RulesFileVar the variable the guard reads the rule file's path
// from, in a role and in the daemon alike. A runtime hands each launch secret to the agent as a
// file behind `<NAME>_FILE` (internal/runtime's secretfiles.go), so the pointer a role's guard
// reads is the secret's own pointer. One is written as the other and the suffix, so the two
// cannot part.
const (
	RulesSecret  = "LEGION_PRIVATE_NAME_RULES"
	RulesFileVar = RulesSecret + "_FILE"
)

// MaxRulesFile is the most of a rule file the guard reads, and the most of the deployment's the
// daemon reads at boot (internal/daemon's readPrivateNameRulesFile), each through
// ReadRulesContent. A rule file is a page of regular expressions: a deployment's runs to a few
// kilobytes. The bound is also one a launch must be able to carry. The daemon hands the file's
// bytes to every launch as the launch secret RulesSecret, and under `runtime: kubernetes` that
// secret rides the launch's start command: one frame, which a launcher refuses past
// shimwire.MaxFrameBytes (internal/runtime/sandbox's checkStartFrame), shared with the role's
// system prompt and the launch's other files, all of it JSON-encoded, where each backslash of a
// regular expression doubles. A file near the frame's bound would fail every launch
// (runtime.PromptTooLarge). 256 KiB is far past any deployment's file and leaves that frame room,
// so no rule file meets the bound, and a pointer to a log or an image by mistake is refused rather
// than read into memory whole.
const MaxRulesFile = 256 << 10

const (
	maxMatchShown   = 200
	maxContextShown = 120
	maxLinesShown   = 40
)

// RuleSet is a compiled rule file: one detector every record of a write is scanned with. One set
// can serve any number of writes, as the one the daemon compiles at boot serves each of its
// branch creates (RuleSet.Check): the detector keeps nothing of a scan, since Detect of a fragment
// answers its findings and holds none of them.
type RuleSet struct {
	detector *detect.Detector
	sha256   string
}

// Count is the number of rules the set holds.
func (r *RuleSet) Count() int {
	return len(r.detector.Config.Rules)
}

// SHA256 is the sha256, in hex, of the content the set was compiled from.
func (r *RuleSet) SHA256() string {
	return r.sha256
}

// LoadRules compiles content, a gitleaks rule file, into a rule set. It refuses what would
// otherwise lose a rule without a word:
//
//   - content past MaxRulesFile;
//   - content that is no TOML;
//   - a key gitleaks' rule format does not have, named in the error: gitleaks' own read ignores an
//     unknown key, so a misspelt `[[rule]]` would compile to no rule at all;
//   - an `[extend]` section: gitleaks reads an extended file through its package-level viper and
//     a package-level depth it never resets, so a third compile in one process skips the extension,
//     and it reads `extend.path` relative to the working directory, which a daemon and a role do
//     not share;
//   - a file that holds no rule, which would run nothing while it reads as cover;
//   - two rules of one id: gitleaks keeps a file's rules by id, so the second would replace the
//     first without a word;
//   - and a pattern that does not compile, a panic of regexp.MustCompile inside gitleaks'
//     Translate, recovered here into an error so that a broken file refuses the write where it
//     would otherwise end the process that read it.
//
// It asks for no rule of any id: the file is the deployment's, and what it holds is the whole of
// what the guard detects. Each call compiles content, and nothing is kept between calls: a role's
// process makes one write, which reads its rule file at most once (Guard.rules), and none for a
// push the hook clears as local, and the daemon compiles its file once, at boot, so no process
// compiles one content twice.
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
	return &RuleSet{detector: detector, sha256: sum}, nil
}

// ReadRulesContent is the rule file at path, its bytes as they stand, which LoadRules compiles:
// the one read of a rule file, the guard's (Guard.rules) and the daemon's at boot
// (internal/daemon's readPrivateNameRulesFile) alike, bounded by MaxRulesFile (readBounded), so
// that a longer file is refused rather than compiled short. Its error is readBounded's phrase —
// "could not be opened: <why>", "could not be read: <why>", "is longer than 262144 bytes" — so
// that each caller names the file, and what named it, in its own words.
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

// Check is the rule pass over records and nothing else: no shared check, no visibility read, and
// no read of any environment. It answers nil where no rule matches, a *Refusal of what, the write
// in the caller's words, whose report is RuleSet.scan's, and a *SetupFailure of what where the
// pass could not finish. It is the last step of a gh call and of a text the guard runs a rule over
// (GhCall, Text) — a push runs the same pass a record at a time, as git writes them (Guard.Push) —
// and the whole of the check of a write with no repository behind it: the daemon's branch create
// (internal/ghbranch's Create), which holds a ref name and no checkout at all, and runs the set
// the daemon compiled at boot, so that the create depends on no rule file its process's
// environment may name.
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
