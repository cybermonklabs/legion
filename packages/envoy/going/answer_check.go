package going

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

// check is the structured call's check of its reply (agentloop.Request.Check). The server fills
// the block after the answer by running the read its spec names (Block.Fill), whether or not the
// run made that read, so the check holds the answer to that read. last says the call that answers
// a refusal is the attempt's last, which agentloop offers no tool: no rule then asks for a read,
// and each reads the run as one that can make none (readLeft). It refuses a reply only where:
//
//   - whatever block it draws, the words ask about the blocks between issues - a word among
//     blockWords, other than a block of a document such as "the ask block", beside an issue
//     noun or an issue key, or on an issue's page (Request.Page), and beside no session noun
//     and no role noun (asksOfLinks), such as "how many blocked issues are in DEMO?" - which no
//     read a run may call returns, and the answer writes no sentence that says the question
//     needs the full answer (fullAnswerWords, in any case), or writes a word among blockWords
//     or the no-answer words (noAnswerWords, in any case) in a sentence that writes none, or
//     outside the full-answer phrase of one that does (fullAnswerPhrase), such as "DEMO has no
//     blocked issues.", "No DEMO issue waits on another.", "Dispatch holds no answer to the
//     question.", "This needs the full answer, but DEMO-30 blocks no other issue." or "The full
//     answer is that DEMO has no blocked issues.". It is asked on any call to say that the
//     question needs the full answer, which reads the links (noLinkRead, linksClaim). This rule
//     is the first, so to such words an answer of no answer is asked with this sentence, never
//     with one that asks for a read;
//   - whatever block it draws, the answer says Dispatch lacks something that no read of the run
//     covers: it writes a sentence whose subject is Dispatch and whose verb is a denied hold or
//     have (noTextClaim), other than the no-answer words (deniedThings), and what that sentence
//     says Dispatch lacks is none of what a read the run made returns (denialKind). A search of
//     the run's own covers the text of a comment, a document or a message and anything else such
//     a sentence names, such as "Dispatch holds no further report of what that comment says" or
//     "Dispatch does not have the planner's update"; read_progress covers issues, such as
//     "Dispatch holds no DEMO issues in testing"; the roster covers sessions and their claims,
//     a session named by its role among them, such as "Dispatch has no session that claims
//     DEMO-9" or "Dispatch holds no implementer on DEMO-30"; and no read a run may call covers
//     what a block between issues decides, such as "Dispatch holds no blocked issues in DEMO".
//     The sentence asks for the read that covers it where the run can still make it
//     (noTextBeforeSearch, noIssueBeforeRead, noSessionBeforeRead), and otherwise names no read
//     (noneWithoutRead); what no read a run may call covers, the links between issues, is asked
//     on any call to say that the question needs the full answer, which reads them (noLinkRead)
//     (uncoveredDenial). This rule comes before the rules below, so an answer that writes both
//     such a sentence and the no-answer words (noAnswerWords) is asked with that sentence, and
//     an answer whose every such claim opens with the no-answer words passes this rule to the
//     rules below;
//   - its block parses (ParseBlock), the words name the block's kind (Drawn), and the run made
//     the block's read, with the same arguments (readSource): an answer that says Dispatch holds
//     no answer (noAnswerWords, in any case), or, beside a block of a kind that draws counts
//     (countedKinds), which says the question asks for them, an answer that gives none of the
//     whole numbers that read holds (givesACount). Where the block fills from what that read
//     answered, the sentence says the read holds the answer (noAnswerBesideRead,
//     noCountBesideRead). Where it does not (Block.Fill), the server drops the block and the
//     reader is shown the words alone, so the sentence says why the read cannot fill the block
//     and names the tables the read holds, so that the model can draw a block it fills, and asks
//     for the answer from that read (noAnswerBesideUnfilled, noCountBesideUnfilled);
//   - its block parses, the words name its kind, and the run did not make the block's read but
//     holds that read and can still make a read: an answer that says Dispatch holds no answer
//     (noAnswerBesideUnread), or, beside a block of a kind that draws counts, one that writes no
//     whole number at all (noCountBesideUnread). The check cannot tell what that read holds, so
//     it says nothing of it and asks the model to make the read and answer from it, rather than
//     accept the reply: the server fills the block from that read all the same, and a reader
//     shown words that give no answer or no count beside it is not told what the block may show;
//   - it draws no block the server draws - no block (ErrNoBlock), a block whose spec does not
//     parse, one of a kind the words do not name, or one filled by a read the request does not
//     hold, each of which leaves the reader the words alone - and the run can still make a read:
//     an answer that says Dispatch holds no answer, which no read of the run backs
//     (noAnswerBeforeReads). Where the words name a kind of block a read the request holds fills
//     (OfferedKinds) and the run has made none of those reads, the sentence names those kinds and
//     reads (noAnswerBeforeRead); otherwise, whatever the words name, where the run has called no
//     read at all and the request holds one, it names every read the request holds and asks for
//     the one the question needs (noAnswerBeforeAnyRead); and, whatever reads the run has left,
//     where a read the run made returned rows that name an issue the words name by its key, the
//     sentence names that read and that key and asks for the answer from those rows
//     (noAnswerAfterNamedRows);
//   - the words name a chart, a table or a kind of block that draws counts (checkedKinds), and
//     the answer writes a whole number (answerNumbers) that is none of the counts and totals the
//     reads the run made returned and none of the numbers the words write (unreturnedNumber),
//     whatever block the reply draws or does not draw: a number no read returned, or one the model
//     worked out from them, such as a difference of two counts, which the reader would take for
//     Dispatch's. A number inside an issue key, a date or a time, or a day or a year written beside
//     a month's name, is no such number, nor is one the words write on their own, such as the 7 of
//     "closed in the last 7 days", which the reader wrote;
//   - the server draws the block the reply writes (drawnBlock), and its title or a label it shows
//     writes a whole numeric token (blockTokens), such as 5, 4.5 or 1-4, that the words do not
//     write whole, with a number in it that no read the run made returned and the words do not
//     write on its own, such as the 5 of "Top 5 statuses" or "Top-5 statuses", or the 10 of "Top
//     10" beside "release 1.10" (blockNumber): the block shows only what its read returned, and
//     the reader would take that number for the read's;
//   - the words name a chart or a table (chartKinds), the server draws no block beside the reply
//     (no block, a block whose spec does not parse, one of a kind the words do not name, one
//     filled by a read the request does not hold, or one the read the run made cannot fill:
//     Block.Fill), and the answer names a chart, a graph, a plot or a table (ChartTerms), which
//     the reader would look for beside it.
//
// The last three hold a reply the others pass, numbers first (unbacked), and one sentence says
// each of them that refuses it. Where the request holds a read that fills a kind of block among
// checkedKinds the words name (heldSources) and the run can still make a read, the answer's
// sentence names those reads and asks the model to call one and answer with the counts it holds
// (countsBeforeRead, chartBeforeRead); otherwise it asks for the answer without a number that no
// read returned and without naming a chart or a table (countsWithoutRead, chartWithoutRead). The
// block's sentence names the number and where the block writes it, and asks for the block without
// it (blockNumber).
//
// A reply is held to one rule more unless a rule above refuses it for its answer of no answer
// (noAnswerAfterKindRows): where the words name a chart, a table or a kind of block that draws
// counts (checkedKinds), which ask for a card the server holds whole, and do not ask about the
// blocks between issues, an answer that says Dispatch holds no answer (noAnswerWords, in any
// case), whatever block it draws, after a read the run made that fills a block of a kind among
// those the words name (heldSources) returned a row (holdsRow). The sentence names that read and
// asks for the answer from its rows, or, where they hold none, for the answer of no answer again
// (noAnswerBesideKindRows): a row of that read need not answer the words, so "how many DEMO issues
// mention the S3 quota?" after read_progress may have no answer in Dispatch at all. It asks for no
// read, since the run made it, so it is the same on the attempt's last call.
//
// Each read and call a refusal asks for stays inside the run's bounds (readMax,
// contracts.GoingModelCallMax); a refusal that asks for a read no block of the reply makes the
// server read, where the run has made none of those reads, has the call that answers it call one
// (askRead). The refusal is the sentence the model is asked again with, and the run asks again
// once at most (answerAskAgain), so that one sentence says everything the check refused: the
// rules above the last (firstRules) and the last are read together. Where a rule above refuses
// the reply for its answer of no answer, which is what the last rule refuses too, the sentence is
// that rule's alone: it says so once, and names the read or the rows the answer is in. Where a
// rule above refuses the reply for something else, a claim of what Dispatch lacks, a number or a
// chart, and the last rule refuses it too, the sentence is the first's and then the last's, and
// has the call that answers it call a read where the first's alone would (agentloop.CallOneOf).
// Every other reply passes.
//
// agentloop does not call the check on the reply to that ask, nor on any other reply the run has
// no ask or no model call left to ask again for. Run holds such a reply to the number and chart
// rule once agentloop has returned it, and to the last rule too unless the sentence the run asked
// again with invites the answer of no answer (lastRules, noAnswerInvited): the last rule's own,
// or the sentence of a rule above that asks the model, where the read, the search or the rows it
// names hold none, to say so. The reply that gives the answer of no answer to such a sentence
// stands. After a sentence that invites none, such as one that asks for the answer from a read
// the run made or from rows that name the issue the words name, the last rule holds that answer
// as it holds any reply: it does not stand where the words name a chart, a table or a kind of
// block that draws counts and ask about no block between issues, and a read the run made that
// fills a block of a kind they name returned a row, and it stands otherwise, such as after the
// sentence of rows that name DEMO-7 to "what is the planner doing on DEMO-7". Run gives the
// reader the server's own sentence in the place of a reply these rules refuse (uncheckedAnswer).
//
// Every rule holds every reply it is given, whether or not some of its answer has reached the
// filter: withheld keeps the answer of a reply check may refuse from the filter where it can tell
// so early, and where a refused reply's answer had begun to stream, replace voids what streamed
// before the model is asked again.
func (r *answerRun) check(value json.RawMessage, last bool) error {
	var final Final
	if json.Unmarshal(value, &final) != nil {
		return nil
	}
	first, ofNoAnswer := r.firstRules(final, last)
	var rows error
	if !ofNoAnswer {
		rows = r.noAnswerAfterKindRows(final.Answer)
	}
	r.noAnswerInvited = invitesNoAnswer(rows) || invitesNoAnswer(first)
	return besides(first, rows)
}

// besides is refusal and also as one refusal, as check asks again with every refusal of a reply in
// one sentence: refusal's sentence, then also's. A refusal that has the call that answers it call
// a read (agentloop.CallOneOf) stays one, and the two invite the answer of no answer where either
// does (invitesNoAnswer). Either alone where the other is nil.
func besides(refusal, also error) error {
	switch {
	case also == nil:
		return refusal
	case refusal == nil:
		return also
	}
	sentence := refusal.Error() + " " + also.Error()
	joined := errors.New(sentence)
	if one, reads := errors.AsType[agentloop.CallOneOf](refusal); reads {
		joined = agentloop.CallOneOf{Sentence: sentence, Tools: one.Tools}
	}
	if invitesNoAnswer(refusal) || invitesNoAnswer(also) {
		return invitation{joined}
	}
	return joined
}

// firstRules is check's rules but its last (noAnswerAfterKindRows): the refusal of the first of
// them that refuses final, in the order check's doc gives them, and nil where none does.
// ofNoAnswer says the refusal is of the answer's saying that Dispatch holds no answer, beside
// the block the reply writes or beside none, which is what the last rule refuses, so check asks
// with that refusal alone. Each refusal is made through refuse or askRead, here and in the rules
// it calls, so one whose sentence is among invitingSentences is marked so.
func (r *answerRun) firstRules(final Final, last bool) (refusal error, ofNoAnswer bool) {
	if refusal := r.uncoveredDenial(final.Answer, last); refusal != nil {
		return refusal, false
	}
	noAnswer := saysNoAnswer(final.Answer)
	block, source, made, read, ok := r.blockRead(final.Block)
	if !ok {
		if noAnswer {
			if refusal := r.noAnswerBesideNoBlock(last); refusal != nil {
				return refusal, true
			}
		}
		return r.unbacked(final.Answer, nil, last), false
	}
	if !read {
		_, held := r.request.Reads[block.Source]
		switch {
		case !held && noAnswer:
			if refusal := r.noAnswerBesideNoBlock(last); refusal != nil {
				return refusal, true
			}
		case !held || !r.readLeft(last):
		case noAnswer:
			return refuse(noAnswerBesideUnread, source.tool, source.arguments), true
		case slices.Contains(countedKinds, block.Kind) && !givesACount(final.Answer, nil):
			return refuse(noCountBesideUnread, source.tool, source.arguments), false
		}
		// The server fills the block from a read the request holds, and draws none from one it
		// does not.
		return r.unbacked(final.Answer, shown(block, held), last), false
	}
	_, unfilled := block.Fill(made.answer)
	lacksCount := slices.Contains(countedKinds, block.Kind) && len(made.counts) > 0 && !givesACount(final.Answer, made.counts)
	switch {
	case !noAnswer && !lacksCount:
		return r.unbacked(final.Answer, shown(block, unfilled == nil), last), false
	case unfilled != nil:
		why, tables := strings.TrimPrefix(unfilled.Error(), "going: "), readTables(made.answer)
		if noAnswer {
			return refuse(noAnswerBesideUnfilled, source.tool, source.arguments, why, tables), true
		}
		return refuse(noCountBesideUnfilled, source.tool, source.arguments, why, tables), false
	case noAnswer:
		return refuse(noAnswerBesideRead, source.tool, source.arguments), true
	}
	return refuse(noCountBesideRead, source.tool, source.arguments), false
}

// blockRead is the block a reply writes and the read that would fill it, as firstRules and
// drawnBlock read them: the block its spec parses to (ParseBlock), the source of its read, and the
// read the run made of that source (made), where read reports that the run made one. ok reports
// that the spec parses and the words name the block's kind; where it does not, the rest is unset.
func (r *answerRun) blockRead(final FinalBlock) (block Block, source readSource, made madeRead, read, ok bool) {
	block, err := ParseBlock(final)
	if err != nil || !slices.Contains(r.named, block.Kind) {
		return Block{}, readSource{}, madeRead{}, false, false
	}
	source = readSource{tool: block.Source, arguments: canonicalArguments(block.Params)}
	r.mu.Lock()
	made, read = r.made[source]
	r.mu.Unlock()
	return block, source, made, read, true
}

// readLeft reports whether the call that answers a refusal may make a read: the run has one left
// (readMax), and that call is not the attempt's last (last), which agentloop offers no tool.
func (r *answerRun) readLeft(last bool) bool {
	return r.reads < readMax && !last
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
// the answer of no answer answerRules asks for where what the model was given holds none, which
// saysNoAnswer reads, and says nothing here; text that writes both that claim and another says
// what the other lacks.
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

// denial is what a claim of noTextClaim's form says Dispatch lacks, by the read that covers it:
// a read covers only what it returns (denialKind).
type denial int

const (
	// deniedText is the text of a comment, a document or a message, or anything else a claim
	// names that none of the kinds below is: a search of the run's own covers it.
	deniedText denial = iota
	// deniedIssues is issues: read_progress returns them, each by its key, its title and its
	// status, and their counts by status.
	deniedIssues
	// deniedSessions is sessions, the agents they are, and the claims they hold: the roster
	// returns them.
	deniedSessions
	// deniedLinks is what a block between issues decides: only a read that returns the issues'
	// blocks and blocked_by links covers it, and no read a run may call returns them.
	deniedLinks
)

// uncoveredDenial is check's refusal of an answer that says Dispatch lacks something
// (deniedThings) that no read of the run covers (denialKind), whatever block the reply draws.
// Text is covered by a search of the run's own, the server's seeding search being the first
// (contracts.GoingSearchMax): its sentence asks for a search of the issue the text is on, named by
// the first issue key the answer writes, else the words (noTextBeforeSearch). Issues are covered
// by read_progress and sessions by the roster, each asked for by a sentence of its own (unread).
// What a block between issues decides no read a run may call covers: its sentence, sent on any
// call, asks the answer to say that the question needs the full answer, which reads the links
// (noLinkRead). Each sentence that names a read is sent through askRead, so the call that answers
// must make it; where the run can make no search or no such read, or the call that answers is the
// attempt's last (last), the sentence names no read (noneWithoutRead).
//
// Before any such claim, it holds an answer to words that ask about the blocks between issues
// (asksOfLinks), on any call: one that does not say the question needs the full answer, or that
// says outside that sentence's full-answer phrase what a block decides or that Dispatch holds no
// answer, is sent noLinkRead (linksClaim). nil where linksClaim passes the answer and the run
// covers every such claim.
func (r *answerRun) uncoveredDenial(answer string, last bool) error {
	if refusal := r.linksClaim(answer); refusal != nil {
		return refusal
	}
	for denied := range deniedThings(answer) {
		switch denialKind(denied) {
		case deniedText:
			switch {
			case r.searches > 1:
			case last || r.searches >= contracts.GoingSearchMax:
				return refuse(noneWithoutRead)
			default:
				issue := cmp.Or(issueKeys.FindString(answer), issueKeys.FindString(r.request.Words), "the issue that text is on")
				return r.askRead([]string{contracts.GoingSearchTool}, noTextBeforeSearch, contracts.GoingSearchTool, issue)
			}
		case deniedIssues:
			if refusal := r.unread(ReadProgress, noIssueBeforeRead, last); refusal != nil {
				return refusal
			}
		case deniedSessions:
			if refusal := r.unread(ReadRoster, noSessionBeforeRead, last); refusal != nil {
				return refusal
			}
		case deniedLinks:
			return refuse(noLinkRead)
		}
	}
	return nil
}

// linksClaim is uncoveredDenial's refusal of an answer to words that ask about the blocks between
// issues (aboutLinks), which no read a run may call returns: an answer none of whose sentences
// (sentences) writes a full-answer phrase (fullAnswerPhrase), or one with a sentence that writes
// a word among blockWords or the no-answer words (noAnswerWords, in any case) outside its
// full-answer phrase, is sent noLinkRead. So "This needs the full answer, which reads the issues'
// blocks and blocked_by links." passes, and "DEMO has no blocked issues, though the full answer
// reads the links." and "This needs the full answer, but DEMO-30 blocks no other issue." do not.
// nil where the words ask about no such block, or the answer's sentences pass.
func (r *answerRun) linksClaim(answer string) error {
	if !r.aboutLinks {
		return nil
	}
	claims := func(text string) bool { return saysNoAnswer(text) || writesAny(text, blockWords) }
	full := false
	for sentence := range sentences(answer) {
		start, end, ok := fullAnswerPhrase(sentence)
		if !ok {
			start, end = len(sentence), len(sentence)
		}
		if claims(sentence[:start]) || claims(sentence[end:]) {
			return refuse(noLinkRead)
		}
		full = full || ok
	}
	if !full {
		return refuse(noLinkRead)
	}
	return nil
}

// unread is uncoveredDenial's refusal of a claim that the read tool covers, where the run has made
// no such read: the sentence format with tool, which asks for that read (askRead), where the
// request holds it and the run can still make a read (readLeft), and otherwise the sentence that
// names no read (noneWithoutRead); nil where the run made it.
func (r *answerRun) unread(tool, format string, last bool) error {
	if r.madeOneOf([]string{tool}) {
		return nil
	}
	if _, held := r.request.Reads[tool]; !held || !r.readLeft(last) {
		return refuse(noneWithoutRead)
	}
	return r.askRead([]string{tool}, format, tool)
}

// noAnswerBesideNoBlock is check's refusal of an answer of no answer beside no block the server
// draws: one written before the reads that would back it (noAnswerBeforeReads), else one written
// after a read whose rows name an issue the words name (noAnswerAfterNamedRows); nil otherwise.
func (r *answerRun) noAnswerBesideNoBlock(last bool) error {
	if refusal := r.noAnswerBeforeReads(last); refusal != nil {
		return refusal
	}
	return r.noAnswerAfterNamedRows()
}

// issueKeys are the issue keys a text writes, such as DEMO-7, each a whole word, in the shape
// Dispatch writes a key in (text.IssueKeyShape).
var issueKeys = regexp.MustCompile(`\b` + dispatchtext.IssueKeyShape + `\b`)

// noAnswerAfterNamedRows is check's refusal of an answer of no answer where a read the run made
// returned rows that name an issue the words name: an issue key the words write stands in the
// read's answer as a whole word, case as written (madeRead.keys). Its sentence names the first
// such read, in the order madeSources gives them, and the key, and asks for the answer from what
// those rows hold (noAnswerBesideNamedRows); nil where the words write no key or no read the run
// made names one, whatever reads the run has left.
func (r *answerRun) noAnswerAfterNamedRows() error {
	keys := issueKeys.FindAllString(r.request.Words, -1)
	if len(keys) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, source := range r.madeSources() {
		for _, key := range keys {
			if r.made[source].keys[key] {
				return refuse(noAnswerBesideNamedRows, source.tool, source.arguments, key)
			}
		}
	}
	return nil
}

// noAnswerAfterKindRows is check's last rule, which holds a reply unless firstRules refuse it for
// its answer of no answer, and one of the rules Run holds the attempt's last reply to where
// agentloop returned it without the check and the sentence the run asked again with invites no
// answer of no answer (lastRules): an answer that says Dispatch holds no answer (saysNoAnswer), to
// words that name a kind of block among checkedKinds and ask about no block between issues
// (aboutLinks), where a read the run made that fills a block of a kind among those the words name
// (heldSources) returned a row (holdsRow). Its sentence names the first such read, in the order
// madeSources gives them, and asks for the answer from its rows, or, where they hold none, for
// the answer of no answer again (noAnswerBesideKindRows), which invites it (invitingSentences); it
// asks for no read, since the run made it. Words that ask about the blocks between issues ask what
// no read returns, and linksClaim asks for the full answer to them instead. nil otherwise.
func (r *answerRun) noAnswerAfterKindRows(answer string) error {
	if r.aboutLinks || !saysNoAnswer(answer) {
		return nil
	}
	sources := r.heldSources(true)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, source := range r.madeSources() {
		if slices.Contains(sources, source.tool) && holdsRow(r.made[source].answer) {
			return refuse(noAnswerBesideKindRows, source.tool, source.arguments)
		}
	}
	return nil
}

// holdsRow reports whether read returned a row a block of a kind among checkedKinds may draw: a
// chart's, a table's, a metric's and a progress block's spec each names its table, which may be
// any table of its read (blockGuides, blockSpec.settle), so a row of any of them counts. Every
// kind of block draws a table of its read and none draws its facts (Block.Fill), so a fact is no
// row.
func holdsRow(read Read) bool {
	for _, rows := range read.Tables {
		if len(rows) > 0 {
			return true
		}
	}
	return false
}

// madeSources is each read the run made, by its tool and then its arguments, read under mu.
func (r *answerRun) madeSources() []readSource {
	return slices.SortedFunc(maps.Keys(r.made), func(a, b readSource) int {
		return cmp.Or(strings.Compare(a.tool, b.tool), strings.Compare(a.arguments, b.arguments))
	})
}

// noAnswerBeforeReads is check's refusal of an answer of no answer beside no block the server
// draws, where the run can still make a read (readLeft): where the words name a kind of block
// that a read the request holds fills and the run has made none of those reads, the sentence that
// names those kinds and reads (noAnswerBeforeRead); otherwise, whatever the words name, where the
// run has called no read at all and the request holds one, the sentence that names every read the
// request holds (noAnswerBeforeAnyRead); nil otherwise. A read the server refused is a read the
// run called: the model was told why, and an answer of no answer after it is the model's to give.
func (r *answerRun) noAnswerBeforeReads(last bool) error {
	if !r.readLeft(last) {
		return nil
	}
	if sources := r.heldSources(false); len(sources) > 0 {
		if r.madeOneOf(sources) {
			return nil
		}
		return r.askRead(sources, noAnswerBeforeRead, strings.Join(OfferedKinds(r.request.Words, r.request.Reads), " or "), strings.Join(sources, " or "))
	}
	held := r.heldReads()
	if r.reads > 0 || len(held) == 0 {
		return nil
	}
	return r.askRead(held, noAnswerBeforeAnyRead, strings.Join(held, " or "))
}

// askRead is a refusal whose sentence, format with args, asks the model to call one of tools, the
// reads it names, marked by invitingSentences (markInvitation). Where the run has made none of
// those reads, the call that answers it must call one (agentloop.CallOneOf); where it has made
// one, the model may answer from that read, and the call is sent as any other. A rule asks for a
// read only where the call that answers may call a tool, which the attempt's last may not
// (check's last), and sends its sentence that names no read there instead.
func (r *answerRun) askRead(tools []string, format string, args ...any) error {
	sentence := fmt.Sprintf(format, args...)
	if r.madeOneOf(tools) {
		return markInvitation(format, errors.New(sentence))
	}
	return markInvitation(format, agentloop.CallOneOf{Sentence: sentence, Tools: tools})
}

// madeOneOf reports whether the run made a read with one of tools.
func (r *answerRun) madeOneOf(tools []string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for source := range r.made {
		if slices.Contains(tools, source.tool) {
			return true
		}
	}
	return false
}

// unbacked is check's refusal of a reply the other rules pass, for what no read or block of the run
// backs: where the words name a chart, a table or a kind of block that draws counts
// (checkedKinds), an answer that writes a whole number that no read the run made returned and the
// words do not write (unreturnedNumber); where they name a chart or a table (chartKinds) and the
// server draws no block beside the reply (drawn is nil), an answer that names one (ChartTerms);
// and a block the server draws (drawn) that writes such a number where it shows its words
// (blockNumber). The answer's sentence names the reads the request holds that fill a kind of block
// among checkedKinds the words name and asks for one, where the run can still make a read
// (readLeft: countsBeforeRead, chartBeforeRead), and otherwise asks for the answer without such a
// number and without naming a chart or a table (countsWithoutRead, chartWithoutRead); the block's
// sentence follows it (besides). nil where none holds. Run holds the attempt's last reply to it
// too where agentloop returned that reply without the check (lastRules).
func (r *answerRun) unbacked(answer string, drawn *Block, last bool) error {
	counts := false
	if r.names(checkedKinds) {
		_, counts = r.unreturnedNumber(answerNumbers(answer), r.asked)
	}
	chart := drawn == nil && r.names(chartKinds) && ChartTerms.MatchString(answer)
	block := r.blockNumber(drawn)
	if !counts && !chart {
		return block
	}
	sources := r.heldSources(true)
	readable := len(sources) > 0 && r.readLeft(last)
	switch {
	case counts && readable:
		return besides(r.askRead(sources, countsBeforeRead, strings.Join(sources, " or ")), block)
	case counts:
		return besides(refuse(countsWithoutRead), block)
	case readable:
		return r.askRead(sources, chartBeforeRead, strings.Join(sources, " or "))
	}
	return refuse(chartWithoutRead)
}

// blockNumber is unbacked's refusal of the block the server draws beside a reply (drawn) where
// its title, or a label it shows beside its figures (Block.shownWords), writes a whole numeric
// token (blockTokens) that the words do not write whole, with a number in it that no read the run
// made returned and the words do not write on its own (unreturnedNumber), such as the 5 of "Top 5
// statuses" or of "Top-5 statuses": the block shows only what its read returned, and the reader
// would take that number for the read's. A number inside an issue key, such as the 12 of "Children
// of DEMO-12", a date, a month or a time writes no token. A token the words write whole, such as
// the 1-4 of "weeks 1-4" or the 1.2 of "v1.2", and a number they write on its own, such as the 7
// of "closed in the last 7 days" or either end of "weeks 1-4" beside "weeks 1 to 4", is the
// reader's own, which the block may repeat; a part of a token is not, such as the 4 of "weeks 1-4"
// or the 10 of "release 1.10". The words are read as a block's are, so an en dash joins their
// range too. The sentence names the number and where the block writes it, and asks for the block
// without it (blockNumber). nil where drawn is nil or writes no such number.
func (r *answerRun) blockNumber(drawn *Block) error {
	if drawn == nil {
		return nil
	}
	// The numbers the words write on their own, as a block's words are read.
	var alone []int64
	for _, asked := range r.blockAsked {
		if asked.alone {
			alone = append(alone, asked.numbers...)
		}
	}
	for field, words := range drawn.shownWords() {
		for token := range blockTokens(words) {
			if slices.ContainsFunc(r.blockAsked, func(asked numberToken) bool { return asked.text == token.text }) {
				continue
			}
			if number, found := r.unreturnedNumber(slices.Values(token.numbers), alone); found {
				return refuse(blockNumber, number, field)
			}
		}
	}
	return nil
}

// lastRules is the server's own rules of the structured attempt's last reply, which Run holds it
// to where agentloop returned it without calling the check: the reply to the run's one ask
// again, or another reply the run had no model call left to ask again for
// (agentloop.Request.Check). A block the server would draw beside the reply (drawnBlock) that
// writes a number no read returned (blockNumber) is dropped rather than refused, since no call is
// left to draw it again without that number: the reader is shown the words alone, as beside a
// block the read cannot fill (Block.Fill), so the reply Run gives is final with no block (kind
// none), and its answer is judged beside none. A blank answer is refused there, since it leaves
// the reader nothing once the block goes. The rules are the number and chart rule (unbacked),
// and the no-answer rule
// (noAnswerAfterKindRows), which holds the reply only where the sentence the run asked again with
// invites no answer of no answer (noAnswerInvited): a sentence that asks the model, where what it
// names holds none, to say so, asked for the answer of no answer it may give, so a reply that
// gives it is the answer the run asked for. No call answers the refusal, so unbacked reads the
// run as one that can make no read, and Run reads the refusal only for whether there is one: it
// gives the reader the server's own sentence in the reply's place (uncheckedAnswer). The error is
// nil where the rules pass the reply, which then stands.
func (r *answerRun) lastRules(final Final) (Final, error) {
	drawn := r.drawnBlock(final.Block)
	if dropped := r.blockNumber(drawn); dropped != nil {
		final.Block, drawn = FinalBlock{Kind: BlockNone}, nil
		if strings.TrimSpace(final.Answer) == "" {
			return final, dropped
		}
	}
	if refusal := r.unbacked(final.Answer, drawn, true); refusal != nil || r.noAnswerInvited {
		return final, refusal
	}
	return final, r.noAnswerAfterKindRows(final.Answer)
}

// drawnBlock is the block the server draws beside a reply, as firstRules tells unbacked of the
// reply it reads: the block's spec parses (ParseBlock), the words name its kind, and its read is
// one the run made, whose answer fills it (Block.Fill), or one the run did not make and the request
// holds, which the server makes to fill it. nil where the server draws none.
func (r *answerRun) drawnBlock(final FinalBlock) *Block {
	block, _, made, read, ok := r.blockRead(final)
	if !ok {
		return nil
	}
	if !read {
		_, held := r.request.Reads[block.Source]
		return shown(block, held)
	}
	_, unfilled := block.Fill(made.answer)
	return shown(block, unfilled == nil)
}

// shown is block where the server draws it (drawnBlock), and nil where it draws none.
func shown(block Block, drawn bool) *Block {
	if !drawn {
		return nil
	}
	return &block
}

// names reports whether the words name a kind of block among kinds.
func (r *answerRun) names(kinds []string) bool {
	return slices.ContainsFunc(r.named, func(kind string) bool { return slices.Contains(kinds, kind) })
}

// unreturnedNumber is the first of numbers - the whole numbers an answer writes on its own
// (answerNumbers), or those of a numeric token a block's words write (blockTokens) - that is none
// of the counts and totals the reads the run made returned (madeRead.counts) and none of asked,
// the numbers the words write on their own as the same reader reads them, and false where there
// is none: a number no read returned, or one worked out from those, such as a difference of two
// counts. A number the words write, such as the 7 of "closed in the last 7 days", is the reader's
// own, which the answer and the block may repeat.
func (r *answerRun) unreturnedNumber(numbers iter.Seq[int64], asked []int64) (int64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	returned := func(number int64) bool {
		for _, made := range r.made {
			if made.counts[number] {
				return true
			}
		}
		return false
	}
	for number := range numbers {
		if !slices.Contains(asked, number) && !returned(number) {
			return number, true
		}
	}
	return 0, false
}

// heldSources is each read the request holds that fills a kind of block the words name, in the
// order a call offers them (readTools); checked keeps it to the kinds whose answer's numbers check
// holds to the run's reads (checkedKinds).
func (r *answerRun) heldSources(checked bool) []string {
	var sources []string
	for _, tool := range readTools {
		if _, held := r.request.Reads[tool.name]; !held {
			continue
		}
		if slices.ContainsFunc(r.named, func(kind string) bool {
			return (!checked || slices.Contains(checkedKinds, kind)) && slices.Contains(blockSources[kind], tool.name)
		}) {
			sources = append(sources, tool.name)
		}
	}
	return sources
}

// heldReads is each read the request holds, in the order a call offers them (readTools).
func (r *answerRun) heldReads() []string {
	var held []string
	for _, tool := range readTools {
		if _, ok := r.request.Reads[tool.name]; ok {
			held = append(held, tool.name)
		}
	}
	return held
}

// readTables is the names of the tables read holds, in order, as the model is told them: a block's
// spec names one of them as its table.
func readTables(read Read) string {
	if len(read.Tables) == 0 {
		return "none"
	}
	return strings.Join(slices.Sorted(maps.Keys(read.Tables)), ", ")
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
