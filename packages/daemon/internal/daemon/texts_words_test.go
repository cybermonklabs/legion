package daemon

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// goldenWordsOf is a kind of the list whose record holds another author's words: each field that
// holds them (texts.WordsPaths), with the act whose words it carries and the bound its builder
// holds them to (dispatch://INFRA-3686's R1).
type goldenWordsOf struct {
	kind   texts.Kind
	fields []goldenWordsField
}

// goldenWordsField is one field of a record that holds another author's words.
type goldenWordsField struct {
	// path is the field's path in the record, as texts.WordsPaths names it, with a list's index
	// written [].
	path string
	// act is whose words the field holds, and of which act.
	act string
	// bound is the bound in UTF-16 units the builder cuts the words at: texts.OneAct for the words
	// of one act, texts.EachOfSeveral for each of several, texts.Summary for a worker's summary,
	// or the builder's own. It is 0 where the builder carries the words whole, or writes none, for
	// the reason why gives.
	bound int
	// several says that bound is texts.OneAct where the text carries the words of one act of the
	// fields that say several, and texts.EachOfSeveral each where it carries several.
	several bool
	// wholeBy are the authors whose words of the field the builder carries whole, past the bound:
	// the agents' own, which R1 does not bound.
	wholeBy []claim.Role
	// unlessRef says that the builder holds the words to the bound only where the text names ref,
	// and carries them whole where it names none, as no item reads them whole then.
	unlessRef bool
	// ref are the fields that name the item whose words a cut leaves out, where they are read
	// whole: a dispatch:// link, a review's id, the handoff's phase and version. A list's index is
	// written [], which is the index of the words' own record. None only where whyNoRef says why.
	ref []string
	// whyNoRef says why ref names no item, where bound is above 0: no item holds the words whole,
	// or no words the bound cuts reach the field. A bounded row with neither fails
	// TestEveryKindWithAnotherAuthorsWordsNamesTheirAct, and a sample that cuts the words of a row
	// with neither fails goldenWordsProblems.
	whyNoRef string
	// by and at are the fields of a task that name the author and the time of the words where
	// the block does not (texts.Words.By, At). A list's index is written [], as for ref. A
	// notice's and a role message's words object names both for every words field
	// (goldenPayloadFields).
	by, at string
	// why says why the builder carries the words whole or writes none, where bound is 0.
	why string
}

// goldenRoleAgents are the roles of Legion's own agents, whose own words a field that wholeBy
// names goes whole for.
var goldenRoleAgents = claim.Roles

// goldenWords is every kind whose record holds another author's words, each field with the act its
// words are of and the bound its builder holds them to. A kind added to the list with such a field,
// or a field added to a record, fails TestEveryKindWithAnotherAuthorsWordsNamesTheirAct until it
// has a row here, and every sample of the golden file is held to its row (goldenWordsProblems).
var goldenWords = []goldenWordsOf{
	{kind: texts.ArchitectEscalation, fields: []goldenWordsField{
		{path: "reason", act: "the reporting architect's request to the controller", bound: texts.OneAct,
			whyNoRef: "the escalation route has no separate event item; the reporting session's transcript holds the call"}},
	},
	{kind: texts.PRLinkRefused, fields: []goldenWordsField{
		{path: "detail", act: "the daemon's diagnostic from its read of the linked pull request",
			why: "this diagnostic is not a person's act and is carried whole with the daemon as its author"}},
	},
	{kind: texts.PRHoldsClose, fields: []goldenWordsField{
		{path: "detail", act: "the daemon's diagnostic from its read of the linked pull request",
			why: "this diagnostic is not a person's act and is carried whole with the daemon as its author"}},
	},
	// A reason's text is cut at R1's bound, and the issue's close-wait.md holds it whole under the
	// reason's kind and id (record's writeWaitReason).
	{kind: texts.CloseWaitStanding, fields: []goldenWordsField{
		{path: "reasons[].text", act: "each stored reason of a next change, by its reporting role, requester or the daemon",
			bound: texts.OneAct, several: true, ref: []string{"reasons[].id"}},
	}},
	{kind: texts.NextChange, fields: []goldenWordsField{
		{path: "reasons[].text", act: "each reason the started or open next change carries, by its reporting role, requester or the daemon",
			bound: texts.OneAct, several: true, ref: []string{"reasons[].id"}},
	}},
	{kind: texts.NextChangeCount, fields: []goldenWordsField{
		{path: "reasons[].text", act: "each reason this next change carries, by its reporting role, requester or the daemon",
			bound: texts.OneAct, several: true, ref: []string{"reasons[].id"}},
	}},
	{kind: texts.PhaseAssignment, fields: []goldenWordsField{
		{path: "carried_defects[].text", act: "the defects a return carries, by the reporting role",
			bound: texts.OneAct, several: true, ref: []string{"carried_defects[].id"}},
		{path: "change_reasons[].text", act: "the reasons a next change carries, by the reporting role, requester or the daemon",
			bound: texts.OneAct, several: true, ref: []string{"change_reasons[].id"}},
		{path: "held_words", act: "the words behind the cause of a held testing, reviewing or accepting that a wait for open children held, " +
			"which the task the return builds for it carries: the reason of an agent's own move back, by its role, the architect's among them, " +
			"or the architect's words of its retry (workflow's heldCause, retryHeldCause)",
			bound: texts.OneAct, wholeBy: goldenRoleAgents,
			whyNoRef: "no person's words reach it, so the bound cuts none: only the return that builds the task of a held testing, reviewing " +
				"or accepting gives it the wait's words (workflow's returnTask, rebuilt), and a review that asked for changes holds implementing, " +
				"or a step of the type implementation (workflow's stepRows, review_rejected into implementing, and Walk.returnTarget), whose " +
				"return starts the held task, which carries the review's body in body with review_id; the words it does carry are an agent's " +
				"own, which go whole (wholeBy)"},
		{path: "reason", act: "a worker's own move back, by its role, or the architect's words of its retry; or the reason an earlier release kept beside " +
			"its prose report for the start after a step's wait for its agent, a move back's or a restart's (workflow's EarlierReleaseStart)", by: "retried",
			bound: texts.OneAct, wholeBy: goldenRoleAgents,
			whyNoRef: "no item the task can name holds the reason an earlier release kept whole: that release kept it beside the start in the " +
				"task's row alone (record.WaitedStart.StartReason), and the one of legion-v26.106.0 or v26.107.0 holds the text of each defect and " +
				"change reason it carried, a person's request among them, so the task carries its first texts.OneAct units with no author and no " +
				"time and counts the rest (workflow's EarlierReleaseStart); the field's other words are an agent's own, which R1 does not bound " +
				"and which go whole (wholeBy): a move back posts its reason on the issue, so Dispatch's own bound holds it (workflow's " +
				"backwardReasonRefusal), and the architect's retry carries its words whole (workflow's PhaseAssignment)"},
		{path: "body", act: "the body of a review that asked for changes: a person's, or the reviewer's own", bound: texts.OneAct,
			wholeBy: []claim.Role{claim.RoleReviewer}, ref: []string{"review_id"}},
		{path: "report_summary", act: "a worker's summary: the summary of a role the deployment defines with its report",
			bound: texts.Summary, unlessRef: true, ref: []string{"handoff_phase", "handoff_version"}},
		{path: "task_text", act: "the text of the task's block, which the owner gave in its plan",
			why: "the owner's own words of the work, which R1 does not bound: the task carries them whole (workflow's ownersText)"},
	}},
	{kind: texts.PhaseResume, fields: []goldenWordsField{
		{path: "task_text", act: "the text of the task's block, which the owner gave in its plan",
			why: "the owner's own words of the work, which R1 does not bound: the task carries them whole (workflow's ownersText)"},
	}},
	{kind: texts.RootResume, fields: []goldenWordsField{
		{path: "answer", act: "a person's answer of an ask, with the options it chose", bound: texts.OneAct, several: true,
			ref: []string{"ask"}, by: "by", at: "at"},
		{path: "reply", act: "a person's reply in an ask's thread", bound: texts.OneAct, several: true, ref: []string{"ask"}, by: "by", at: "at"},
		{path: "reason", act: "the reason of a person's changes request", bound: texts.OneAct, several: true, ref: []string{"document"}, by: "by", at: "at"},
		{path: "note", act: "a person's note on a decline of an ask", bound: texts.OneAct, several: true, ref: []string{"ask"}, by: "by", at: "at"},
		{path: "later_reason", act: "the reason of a person's later changes request on the document, which did not answer the wait",
			bound: texts.OneAct, several: true, ref: []string{"document"}},
	}},
	{kind: texts.CheckLook, fields: []goldenWordsField{
		{path: "unread_checks", act: "the daemon's cause that its newest read of the issue's checks cannot be used: no read, the read's " +
			"failure, or an answer that does not decode (workflow's lookChecksOf)",
			why: "this diagnostic is not a person's act and is carried whole with the daemon as its author (workflow's CheckLookWithRead)"},
		{path: "summary", act: "the checking role's own pending summary, which named the wake of this look",
			why: "a worker's summary that R1 bounds in phase-finished and in a notice in its place, and the look's task is neither: it gives " +
				"the checking role back its own words whole (workflow's checkTask)"},
	}},
	{kind: texts.KeptDecisions, fields: []goldenWordsField{
		{path: "kept[].answer", act: "a person's act on a tree nobody could hear: an answer with the options it chose, a reply, a comment, " +
			"a changes request's reason", bound: texts.OneAct, several: true, ref: []string{"kept[].ref"}, by: "kept[].by", at: "kept[].at"},
	}},
	{kind: texts.DesignNews, fields: []goldenWordsField{
		{path: "items[].reason", act: "Dispatch's reason that a version or a change list of the document could not be read",
			bound: texts.OneAct, ref: []string{"items[].document"}},
		{path: "sections[].heading", act: "a heading of the document a person approved", bound: texts.EachOfSeveral,
			ref: []string{"sections[].item"}, by: "sections[].item", at: "sections[].item"},
		{path: "sections[].after_heading", act: "a heading of the document a person approved", bound: texts.EachOfSeveral,
			ref: []string{"sections[].item"}, by: "sections[].item", at: "sections[].item"},
		{path: "blocks[].id", act: "the id of a block of the document a person approved", bound: texts.EachOfSeveral,
			ref: []string{"blocks[].item"}, by: "blocks[].item", at: "blocks[].item"},
		{path: "blocks[].other_type", act: "the type of a block of the document a person approved", bound: texts.EachOfSeveral,
			ref: []string{"blocks[].item"}, by: "blocks[].item", at: "blocks[].item"},
	}},
	{kind: texts.PhaseFinished, fields: []goldenWordsField{
		{path: "summary", act: "a worker's summary of its completion", bound: texts.Summary, unlessRef: true, ref: []string{"handoff_phase", "handoff_version"}},
		{path: "reason", act: "a worker's own words of its move back",
			why: "an agent's own words, which R1 does not bound: a move back posts its reason on the issue, so Dispatch's own bound holds it " +
				"(workflow's backwardReasonRefusal)"},
	}},
	{kind: texts.Held, fields: []goldenWordsField{
		{path: "escalation", act: "the architect's own words of its escalation",
			why: "an agent's own words, which R1 does not bound: the notice carries them whole (workflow's HeldEscalationNotice)"},
	}},
	{kind: texts.MessageRefused, fields: []goldenWordsField{
		{path: "begins", act: "the first line of the writer's own message or status write that Dispatch refused", bound: messageRefusedPreview,
			whyNoRef: "Dispatch refused the words, so no item holds them whole: the notice quotes the head of their first line with the count " +
				"of the rest, and quotes a status write's reason only where the reason was not posted (daemon's quoteRefused, statusWriteRefused)"},
	}},
	{kind: texts.DesignChangesRequested, fields: []goldenWordsField{
		{path: "reason", act: "the reason of a person's changes request", bound: texts.OneAct, ref: []string{"ref"}},
	}},
	{kind: texts.CatchUp, fields: []goldenWordsField{
		{path: "catch_up.kept.decisions[].answer", act: "a person's act on a tree nobody could hear: an answer with the options it chose, " +
			"a reply, a comment, a changes request's reason", bound: texts.OneAct, several: true, ref: []string{"catch_up.kept.decisions[].ref"}},
	}},
	{kind: texts.AwaitingChildren, fields: []goldenWordsField{
		{path: "held_words", act: "the words behind the cause of the start the wait holds: a worker's move back, or the body of a review " +
			"that asked for changes, a person's or the reviewer's (workflow's heldCause)", bound: texts.OneAct, wholeBy: goldenRoleAgents,
			ref: []string{"pull_request", "review_id"}},
		{path: "summary", act: "a worker's summary, which the notice carries in phase-finished's place", bound: texts.Summary, unlessRef: true,
			ref: []string{"handoff_phase", "handoff_version"}},
	}},
	{kind: texts.BasisEnded, fields: []goldenWordsField{
		{path: "reason", act: "the reason of a person's changes request that ended the wait", bound: texts.OneAct, ref: []string{"ref"}},
	}},
	{kind: texts.BasisChangesRequested, fields: []goldenWordsField{
		{path: "reason", act: "the reason of a person's changes request on the ancestor's version", bound: texts.OneAct, ref: []string{"ref"}},
	}},
	{kind: texts.RestingRoot, fields: []goldenWordsField{
		{path: "reason", act: "the reason of a person's changes request that ended the wait", bound: texts.OneAct, ref: []string{"ref"}},
	}},
	{kind: texts.OwnerStep, fields: []goldenWordsField{
		{path: "reason", act: "the daemon's own task of the owner's acceptance, which the agent of the step is given",
			why: "the daemon's own words, which R1 does not bound: the notice carries the task whole (workflow's tellOwner)"},
	}},
	{kind: texts.KeptDecisionNotice, fields: []goldenWordsField{
		{path: "reason", act: "the reason of a person's changes request on a tree Legion is not running", bound: texts.OneAct, ref: []string{"ref"}},
		{path: "answer", act: "a person's answer of an ask on a tree Legion is not running, with the options it chose", bound: texts.OneAct, ref: []string{"ref"}},
	}},
	{kind: texts.ProjectPaused, fields: []goldenWordsField{
		{path: "pause.reason", act: "the words of who paused the project: the operator or the controller", bound: texts.OneAct, ref: []string{"pause.id"}},
	}},
	{kind: texts.ProjectResumed, fields: []goldenWordsField{
		{path: "pause.reason", act: "none: the record shares the pause with project-paused",
			why: "a resume carries no reason of its own, so the builder writes none (pause's ResumedNotice)"},
	}},
}

// field is the row of the field at path, a list's index written [] or not.
func (w goldenWordsOf) field(path string) (goldenWordsField, bool) {
	path = goldenIndex.ReplaceAllString(path, "[]")
	for _, field := range w.fields {
		if field.path == path {
			return field, true
		}
	}
	return goldenWordsField{}, false
}

// bounded says whether the builder of the kind cuts the words of any of its fields.
func (w goldenWordsOf) bounded() bool {
	return slices.ContainsFunc(w.fields, func(field goldenWordsField) bool { return field.bound > 0 })
}

// goldenWordsOfKind is the row of kind, and false where goldenWords has none.
func goldenWordsOfKind(kind texts.Kind) (goldenWordsOf, bool) {
	at := slices.IndexFunc(goldenWords, func(w goldenWordsOf) bool { return w.kind == kind })
	if at < 0 {
		return goldenWordsOf{}, false
	}
	return goldenWords[at], true
}

// goldenWordsFieldsOf is the path of each field of the type t, at path, that holds another
// author's words, as texts.WordsPaths reads a record's: a Words or *Words field, and a string
// tagged texts:"words", each at its json path after the json names of the objects that hold it,
// with a list's index written [], and the fields of an embedded struct with no json tag in its
// place.
func goldenWordsFieldsOf(t reflect.Type, path string) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		return goldenWordsFieldsOf(t.Elem(), path+"[]")
	case t.Kind() != reflect.Struct || t == reflect.TypeFor[time.Time]():
		return nil
	}
	var paths []string
	for i := range t.NumField() {
		field := t.Field(i)
		tag, tagged := field.Tag.Lookup("json")
		if tag == "-" || !field.IsExported() {
			continue
		}
		if field.Anonymous && !tagged {
			paths = append(paths, goldenWordsFieldsOf(field.Type, path)...)
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = field.Name
		}
		if path != "" {
			name = path + "." + name
		}
		switch {
		case field.Type == reflect.TypeFor[texts.Words]() || field.Type == reflect.TypeFor[*texts.Words]() || field.Tag.Get("texts") == "words":
			paths = append(paths, name)
		default:
			paths = append(paths, goldenWordsFieldsOf(field.Type, name)...)
		}
	}
	return paths
}

// R1 of dispatch://INFRA-3686 covers each daemon text that carries another author's words: a
// person's act, and a worker's summary in phase-finished or in a notice in its place. The kinds
// are read from the one list (texts.Entries): each kind whose record type holds a field of another
// author's words has a row of goldenWords that names each such field with the act its words are
// of, and the bound its builder holds them to, or why it carries them whole. A bounded field names
// the reference of the item a cut leaves the rest of the words in, or why it names none (whyNoRef).
// A row of a kind whose record holds no such field, or of a field the record does not hold, fails
// too.
func TestEveryKindWithAnotherAuthorsWordsNamesTheirAct(t *testing.T) {
	t.Parallel()
	rows := map[texts.Kind]goldenWordsOf{}
	for _, row := range goldenWords {
		if _, twice := rows[row.kind]; twice {
			t.Errorf("goldenWords names %s twice", row.kind)
		}
		rows[row.kind] = row
	}
	for _, entry := range texts.Entries() {
		paths := goldenWordsFieldsOf(reflect.TypeOf(entry.Record), "")
		row, named := rows[entry.Kind]
		delete(rows, entry.Kind)
		switch {
		case len(paths) == 0 && named:
			t.Errorf("goldenWords names %s, whose record %T holds no field of another author's words", entry.Kind, entry.Record)
			continue
		case len(paths) == 0:
			continue
		case !named:
			t.Errorf("%s's record %T holds another author's words in %s, and goldenWords has no row of the kind that names the act of each "+
				"and the bound its builder holds them to", entry.Kind, entry.Record, strings.Join(paths, ", "))
			continue
		}
		for _, path := range paths {
			if _, ok := row.field(path); !ok {
				t.Errorf("%s's record %T holds another author's words in %s, and the kind's row of goldenWords does not name that field, "+
					"the act of its words and their bound", entry.Kind, entry.Record, path)
			}
		}
		for _, field := range row.fields {
			switch {
			case !slices.Contains(paths, field.path):
				t.Errorf("goldenWords names %s of %s, which is no field of another author's words its record %T holds", field.path, entry.Kind, entry.Record)
			case field.act == "":
				t.Errorf("goldenWords names %s of %s with no act its words are of", field.path, entry.Kind)
			case field.bound == 0 && field.why == "":
				t.Errorf("goldenWords holds %s of %s to no bound and says not why", field.path, entry.Kind)
			case field.bound > 0 && field.why != "":
				t.Errorf("goldenWords holds %s of %s to the bound %d and says why it has none", field.path, entry.Kind, field.bound)
			case field.bound > 0 && len(field.ref) == 0 && field.whyNoRef == "":
				t.Errorf("goldenWords holds %s of %s to the bound %d, names no reference of the item a cut leaves the rest of its words in, "+
					"and says not why no item holds them whole", field.path, entry.Kind, field.bound)
			case field.whyNoRef != "" && (field.bound == 0 || len(field.ref) > 0):
				t.Errorf("goldenWords says why %s of %s names no reference, and holds its words to no bound or names a reference", field.path, entry.Kind)
			}
		}
	}
	for kind := range rows {
		t.Errorf("goldenWords names %s, which is no kind of the list", kind)
	}
}

// goldenWordsProblems is each rule of R1 that the words of s break, field by field (goldenWords):
// a field that no row names; words past their bound, which is texts.EachOfSeveral each where the
// text carries several acts of fields that say several; a cut (a rest counted, or more that
// follows) that names no item's reference, or of a field whose row names none and says not why
// (whyNoRef); words the builder was given past their bound (the sample's want at path@whole) that
// the sample does not carry as their first part at the bound with the count of the rest; a block
// of a task that names no author or no time where no field of the task does; and an author or a
// time of the words that the sample's want gives otherwise.
func goldenWordsProblems(s *goldenSample, fields goldenFields) []string {
	var problems []string
	row, _ := goldenWordsOfKind(s.Kind)
	meta := func(path, key string) string {
		if s.Form == texts.Task {
			return fields.values[path+"@"+key]
		}
		return fields.values["words."+path+"."+key]
	}
	several := 0
	for _, path := range fields.words {
		if field, ok := row.field(path); ok && field.several {
			several++
		}
	}
	for _, path := range fields.words {
		field, ok := row.field(path)
		if !ok {
			problems = append(problems, fmt.Sprintf("field %s carries another author's words, and no row of goldenWords names it", path))
			continue
		}
		if s.Form == texts.Task {
			if meta(path, "by") == "" && !goldenNames(fields, field.by, path) {
				problems = append(problems, fmt.Sprintf("block %s names no author, and no field of the task names it", path))
			}
			if meta(path, "at") == "" && !goldenNames(fields, field.at, path) {
				problems = append(problems, fmt.Sprintf("block %s names no time, and no field of the task names it", path))
			}
		}
		bound := field.bound
		if field.several && several > 1 {
			bound = texts.EachOfSeveral
		}
		named := slices.IndexFunc(field.ref, func(ref string) bool { return !goldenNames(fields, ref, path) }) < 0
		by := meta(path, "by")
		if by == "" && field.by != "" {
			by = fields.values[goldenAt(field.by, path)]
		}
		if bound == 0 || field.unlessRef && !named || slices.Contains(field.wholeBy, claim.Role(by)) {
			continue
		}
		value := fields.values[path]
		if units := texts.Units(value); units > bound {
			problems = append(problems, fmt.Sprintf("it carries %d UTF-16 units of %s (%s), past the bound %d", units, path, field.act, bound))
		}
		rest, more := meta(path, "rest"), meta(path, "more") == "true"
		switch cuts := rest != "" || more; {
		case cuts && len(field.ref) == 0 && field.whyNoRef == "":
			problems = append(problems, fmt.Sprintf("it cuts %s, and its row of goldenWords names no reference of the item it is read whole "+
				"in and says not why no item holds it", path))
		case cuts && !named:
			problems = append(problems, fmt.Sprintf("it cuts %s and does not name %s, the reference of the item it is read whole in",
				path, strings.Join(field.ref, " and ")))
		}
		whole, given := s.want[path+"@whole"]
		if !given || texts.Units(whole) <= bound {
			continue
		}
		head, cut := texts.Bound(whole, bound)
		if value != head {
			problems = append(problems, fmt.Sprintf("it carries %q of %s, not the first %d UTF-16 units of the %d the builder was given",
				goldenCut(value), path, bound, texts.Units(whole)))
		}
		if rest != strconv.Itoa(cut) && !more {
			problems = append(problems, fmt.Sprintf("it names the rest of %s as %q, not as the %d units the cut left off", path, rest, cut))
		}
	}
	for key, want := range s.want {
		if !goldenAuthorKey(s.Form, key) {
			continue
		}
		if got, ok := fields.values[key]; !ok || got != want {
			problems = append(problems, fmt.Sprintf("it gives %s as %q, not %q, which the test gave the builder", key, got, want))
		}
	}
	return problems
}

// goldenAuthorKey says whether key names the author or the time of words: a block's path@by and
// path@at in a task, and words.path.by and words.path.at in a payload.
func goldenAuthorKey(form texts.Form, key string) bool {
	if form == texts.Task {
		return strings.HasSuffix(key, "@by") || strings.HasSuffix(key, "@at")
	}
	return strings.HasPrefix(key, "words.") && (strings.HasSuffix(key, ".by") || strings.HasSuffix(key, ".at"))
}

// goldenNames says whether fields holds a value at field, read against path (goldenAt); an empty
// field names nothing.
func goldenNames(fields goldenFields, field, path string) bool {
	if field == "" {
		return false
	}
	value, ok := fields.values[goldenAt(field, path)]
	return ok && value != ""
}

// goldenAt is field with each [] in it the index path holds at the same place: kept[].by read
// against kept[1].answer is kept[1].by.
func goldenAt(field, path string) string {
	indices := goldenIndex.FindAllString(path, -1)
	for _, index := range indices {
		field = strings.Replace(field, "[]", index, 1)
	}
	return field
}

// goldenShowsCut says whether a sample of a kind of goldenWords shows its builder's cut: words of
// a field the builder bounds, with the rest counted or more that follows.
func goldenShowsCut(s *goldenSample, entry texts.Entry) bool {
	row, ok := goldenWordsOfKind(s.Kind)
	if !ok {
		return false
	}
	fields, _ := goldenFieldsOf(s, entry)
	for _, path := range fields.words {
		if field, ok := row.field(path); !ok || field.bound == 0 {
			continue
		}
		rest, more := fields.values[path+"@rest"], fields.values[path+"@more"]
		if s.Form != texts.Task {
			rest, more = fields.values["words."+path+".rest"], fields.values["words."+path+".more"]
		}
		if rest != "" && rest != "0" || more == "true" {
			return true
		}
	}
	return false
}
