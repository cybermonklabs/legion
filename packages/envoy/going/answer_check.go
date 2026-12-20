package going

import (
	"encoding/json"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strings"
	"unicode"

	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

// check is the structured call's check of its reply (agentloop.Request.Check). The card's call is
// offered no tool and makes no read, and no block is drawn beside its answer, since a block is
// filled by a read: the check holds the answer to what the run's one search found. It refuses a
// reply only where:
//
//   - the seeding search found an item, and the answer says Dispatch holds no answer
//     (noAnswerWords, in any case): it is asked to link the items that come closest and say what
//     each holds that bears on the question (noAnswerBesideItems, noAnswerBesideItems);
//   - whatever block it draws, the words ask about the blocks between issues - a word among
//     blockWords, other than a block of a document such as "the ask block", beside an issue
//     noun or an issue key, or on an issue's page (Request.Page), and beside no session noun
//     and no role noun (asksOfLinks), such as "how many blocked issues are in DEMO?" - which no
//     item the run found holds, and the answer writes a word among blockWords: it says what those
//     links decide, and is asked for the items that come closest instead (noLinkRead,
//     linksClaim);
//   - whatever block it draws, the answer says Dispatch lacks something: it writes a sentence
//     whose subject is Dispatch and whose verb is a denied hold or have (noTextClaim), other
//     than the no-answer words (deniedThings). The run made its one search and no read, so no
//     such claim is backed: what a block between issues decides is asked for as the previous
//     rule asks (noLinkRead), and any other claim to be left out (noneWithoutRead)
//     (uncoveredDenial);
//   - the words name a chart, a table or a kind of block that draws counts (checkedKinds), and
//     the answer writes a whole number (answerNumbers) that none of the numbers the words write
//     on their own is (unreturnedNumber): a number no read returned, or one the model worked out,
//     which the reader would take for Dispatch's. A number inside an issue key, a date or a time,
//     or a day or a year written beside a month's name, is no such number, nor is one the words
//     write on their own, such as the 7 of "closed in the last 7 days", which the reader wrote
//     (countsWithoutRead);
//   - the words name a chart or a table (chartKinds), and the answer names a chart, a graph, a
//     plot or a table (ChartTerms), which the reader would look for beside it and the server
//     does not draw (chartWithoutRead).
//
// The rules are read in that order, and the first that refuses the reply is the sentence the model
// is asked again with, once a run at most (answerAskAgain). agentloop does not call the check on
// the reply to that ask, nor on any other reply the run has no model call left to ask again for:
// Run holds such a reply to the number and chart rules once agentloop has returned it (lastRules),
// and gives the reader the server's own sentence in the place of a reply they refuse
// (uncheckedAnswer). Every rule holds every reply it is given, whether or not some of its answer
// has reached the filter: withheld keeps the answer of a reply check may refuse from the filter
// where it can tell so early, and where a refused reply's answer had begun to stream, replace
// voids what streamed before the model is asked again. Every rule reads the answer with its links'
// reference numbers read as their hits (withHrefs), as the filter reads them.
func (r *answerRun) check(value json.RawMessage, _ bool) error {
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

// referenceTarget is a markdown link whose target is a number, as the call names each hit by its
// reference (writeItem): the ](3) of [DEMO-7](3).
var referenceTarget = regexp.MustCompile(`\]\(([0-9]+)\)`)

// withHrefs is answer with the target of each link to a reference number read as the hit it names:
// that hit's href where the number names a hit the run was given, and no target where it names
// none, a link the filter drops (answerFilter.inline). So a reference is never a number of the
// answer (answerNumbers), which skips a number inside an href, and the rules read the answer as
// they read it when the call was given hrefs.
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

// noAnswerBesideItems is check's refusal of an answer that says Dispatch holds no answer
// (saysNoAnswer) where the seeding search found an item: the model was given what comes closest,
// so it is asked to link that and say what each holds (noAnswerBesideItems). nil where the search
// found nothing, which leaves no item to link, or the answer does not say so.
func (r *answerRun) noAnswerBesideItems(answer string) error {
	r.mu.Lock()
	found := len(r.seedBodies) > 0
	r.mu.Unlock()
	if found && saysNoAnswer(answer) {
		return refuse(noAnswerBesideItems)
	}
	return nil
}

// noTextClaim is the form of a claim that Dispatch holds no text of something, whatever it names:
// Dispatch is the subject and a denied hold or have the verb, in any case - "Dispatch holds no",
// "Dispatch has no", "Dispatch holds nothing", "Dispatch has none", "Dispatch does not hold",
// "Dispatch doesn't have", each in the past tense too, such as "Dispatch held no" or "Dispatch
// didn't hold", and with either apostrophe - with at most two words between Dispatch and its verb,
// such as "Dispatch currently holds no", "Dispatch itself has no" or "Dispatch, however, holds
// no", and at most one between the denial and the verb, such as "Dispatch does not yet hold".
// "Dispatch's" is no subject, so "Dispatch's roster holds no rows" is no such claim.
var noTextClaim = regexp.MustCompile(`(?i)\bDispatch(?:[\s,]+\p{L}+){0,2}[\s,]+(?:(?:holds|has|held|had)\s+(?:no|nothing|none)|(?:does|did)(?:\s+not|n['’]?t)(?:\s+\p{L}+)?\s+(?:hold|have))\b`)

// deniedThings is what each claim of noTextClaim's form in text says Dispatch lacks, in order: the
// words after its verb, to the end of its clause - a full stop, a semicolon, a colon, a question
// or an exclamation mark, or a line's end. A claim that opens with noAnswerWords, in any case, is
// the answer of no answer, which saysNoAnswer reads, and says nothing here; text that writes both
// that claim and another says what the other lacks.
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

// uncoveredDenial is check's refusal of an answer that says Dispatch lacks something
// (deniedThings), whatever block the reply draws: the run made its one search and no read, so no
// such claim is backed. What a block between issues decides, a claim that writes a word among
// blockWords, is asked for the items that come closest (noLinkRead); any other claim to be left
// out (noneWithoutRead).
//
// Before any such claim, it holds an answer to words that ask about the blocks between issues:
// one that says what those links decide is sent noLinkRead (linksClaim). nil where linksClaim
// passes the answer and it makes no such claim.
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

// linksClaim is uncoveredDenial's refusal of an answer to words that ask about the blocks between
// issues (aboutLinks), which no item the run found holds: an answer that writes a word among
// blockWords says what those links decide, and is sent noLinkRead. So "DEMO-30's spec says it
// waits on the auth change." passes, and "DEMO has no blocked issues." does not. nil where the
// words ask about no such block, or the answer names none.
func (r *answerRun) linksClaim(answer string) error {
	if r.aboutLinks && writesAny(answer, blockWords) {
		return refuse(noLinkRead)
	}
	return nil
}

// issueKeys are the issue keys a text writes, such as DEMO-7, each a whole word, in the shape
// Dispatch writes a key in (text.IssueKeyShape).
var issueKeys = regexp.MustCompile(`\b` + dispatchtext.IssueKeyShape + `\b`)

// unbacked is check's refusal of a reply the other rules pass, for what nothing the run found
// backs: where the words name a chart, a table or a kind of block that draws counts
// (checkedKinds), an answer that writes a whole number the words do not write (unreturnedNumber),
// asked for without that number and without naming a chart or a table (countsWithoutRead); where
// they name a chart or a table (chartKinds), an answer that names one (ChartTerms), which the
// server does not draw, asked for without naming one (chartWithoutRead). nil where neither holds.
// Run holds the attempt's last reply to it too where agentloop returned that reply without the
// check (lastRules).
func (r *answerRun) unbacked(answer string) error {
	if _, unreturned := r.unreturnedNumber(answer); unreturned && r.names(checkedKinds) {
		return refuse(countsWithoutRead)
	}
	if r.names(chartKinds) && ChartTerms.MatchString(answer) {
		return refuse(chartWithoutRead)
	}
	return nil
}

// lastRules is the server's own rules of the structured attempt's last reply, which Run holds it
// to where agentloop returned it without calling the check: the reply to the run's one ask again,
// or another reply the run had no model call left to ask again for (agentloop.Request.Check). They
// are the number and chart rules (unbacked). No call answers the refusal, so Run reads it only for
// whether there is one: it gives the reader the server's own sentence in the reply's place
// (uncheckedAnswer). nil where the rules pass the reply, which then stands. Like check, it reads
// the answer with its references read as their hits (withHrefs).
func (r *answerRun) lastRules(final Final) error {
	return r.unbacked(r.withHrefs(final.Answer))
}

// names reports whether the words name a kind of block among kinds.
func (r *answerRun) names(kinds []string) bool {
	return slices.ContainsFunc(r.named, func(kind string) bool { return slices.Contains(kinds, kind) })
}

// unreturnedNumber is the first whole number text writes on its own (answerNumbers) that none of
// the numbers the words write on their own (asked) is, nor any number a body of the seed's items
// carries (carried), and false where it writes none. A number the words write, such as the 7 of
// "closed in the last 7 days", is the reader's own, which the answer may repeat; one an item
// carries, such as the open-children count of an issue hit's fields, is backed by that item.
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

// refuse is the refusal whose sentence is format, one of check's sentences, with args.
func refuse(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}

// withheld reports whether a structured reply's answer, as far as the model has written it, is
// kept from the filter for now, as a reply check may refuse: none of the answer has reached the
// filter, and past its leading whitespace the answer is the start of noAnswerWords or opens with
// them, in any case. Its words wait for the reply to end; Run feeds the filter the answer of the
// reply the run accepts once agentloop returns it, and a refused reply's words reach no reader.
// An answer is fed from its first byte at the first snapshot where this does not hold, and
// streams from there as every other answer does; where check refuses its reply after all,
// replace voids what streamed.
func (r *answerRun) withheld(answer string) bool {
	if r.answered() {
		return false
	}
	lead := strings.TrimLeftFunc(answer, unicode.IsSpace)
	n := min(len(lead), len(noAnswerWords))
	return strings.EqualFold(lead[:n], noAnswerWords[:n])
}
