package going

import (
	"encoding/json"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strings"
	"unicode"

	dispatchtext "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func (r *answerRun) check(value json.RawMessage) error {
	var final Final
	if json.Unmarshal(value, &final) != nil {
		return nil
	}
	answer := r.withHrefs(final.Answer)
	if refusal := r.noAnswerBesideItems(answer); refusal != nil {
		return refusal
	}
	if refusal := r.uncoveredDenial(answer); refusal != nil {
		return refusal
	}
	return r.unbacked(answer)
}

var referenceTarget = regexp.MustCompile(`\]\(([0-9]+)\)`)

func (r *answerRun) withHrefs(answer string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return referenceTarget.ReplaceAllStringFunc(answer, func(link string) string {
		if hit, cited := r.citations[link[2:len(link)-1]]; cited {
			return "](" + hit.Href + ")"
		}
		return "]()"
	})
}

func (r *answerRun) noAnswerBesideItems(answer string) error {
	r.mu.Lock()
	found := len(r.seedBodies) > 0
	r.mu.Unlock()
	if found && saysNoAnswer(answer) {
		return refuse(noAnswerBesideItems)
	}
	return nil
}

var noTextClaim = regexp.MustCompile(`(?i)\bDispatch(?:[\s,]+\p{L}+){0,2}[\s,]+(?:(?:holds|has|held|had)\s+(?:no|nothing|none)|(?:does|did)(?:\s+not|n['’]?t)(?:\s+\p{L}+)?\s+(?:hold|have))\b`)

func deniedThings(text string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, claim := range noTextClaim.FindAllStringIndex(text, -1) {
			if opens := text[claim[0]:]; len(opens) >= len(noAnswerWords) && strings.EqualFold(opens[:len(noAnswerWords)], noAnswerWords) {
				continue
			}
			denied := text[claim[1]:]
			if end := strings.IndexAny(denied, ".;:!?\n"); end >= 0 {
				denied = denied[:end]
			}
			if !yield(denied) {
				return
			}
		}
	}
}

func (r *answerRun) uncoveredDenial(answer string) error {
	if refusal := r.linksClaim(answer); refusal != nil {
		return refusal
	}
	for denied := range deniedThings(answer) {
		if writesAny(denied, blockWords) {
			return refuse(noLinkRead)
		}
		return refuse(noneWithoutRead)
	}
	return nil
}

func (r *answerRun) linksClaim(answer string) error {
	if r.aboutLinks && writesAny(answer, blockWords) {
		return refuse(noLinkRead)
	}
	return nil
}

var issueKeys = regexp.MustCompile(`\b` + dispatchtext.IssueKeyShape + `\b`)

func (r *answerRun) unbacked(answer string) error {
	if _, unreturned := r.unreturnedNumber(answer); unreturned && r.names(checkedKinds) {
		return refuse(countsWithoutRead)
	}
	if r.names(chartKinds) && ChartTerms.MatchString(answer) {
		return refuse(chartWithoutRead)
	}
	return nil
}

func (r *answerRun) lastRules(final Final) error {
	return r.unbacked(r.withHrefs(final.Answer))
}

func (r *answerRun) names(kinds []string) bool {
	return slices.ContainsFunc(r.named, func(kind string) bool { return slices.Contains(kinds, kind) })
}

func (r *answerRun) unreturnedNumber(text string) (int64, bool) {
	r.mu.Lock()
	carried := r.carried
	r.mu.Unlock()
	for number := range answerNumbers(text) {
		if !slices.Contains(r.asked, number) && !slices.Contains(carried, number) {
			return number, true
		}
	}
	return 0, false
}

func refuse(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}

func (r *answerRun) withheld(answer string) bool {
	if r.answered() {
		return false
	}
	lead := strings.TrimLeftFunc(answer, unicode.IsSpace)
	n := min(len(lead), len(noAnswerWords))
	return strings.EqualFold(lead[:n], noAnswerWords[:n])
}
