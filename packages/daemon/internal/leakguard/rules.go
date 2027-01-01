package leakguard

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/viper"
	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/report"
)

const maxLinesShown = 40

type RuleSet struct {
	detector *detect.Detector
}

func loadRules(content []byte) (set *RuleSet, err error) {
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
	return &RuleSet{detector: detector}, nil
}

func withoutPath(err error) error {
	var path *fs.PathError
	if errors.As(err, &path) {
		return path.Err
	}
	return err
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
