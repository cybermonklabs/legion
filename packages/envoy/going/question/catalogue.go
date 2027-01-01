package question

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	pickReadGroup = "read_group"
	readChars     = 12000
	readsChars    = 40000
	recordChars   = 900
	valueChars    = 300
	heldChars     = 4000
	labelRunes    = 110
	shownValue    = 40
	knownOffered  = 40
	knownLabel    = 120
	renderDepth   = 3
	levelStandard = "standard"
	levelFast     = "fast"
)

var readBounds = map[string]int{levelFast: 1, levelStandard: 4, "deep": 12}

// NoRead is the option of a Reads' Groups that the question needs no read of the catalogue.
const NoRead = "none"

// Reads chooses, with typed decisions over the operations of its Catalogue, the reads of the
// Dispatch API that an answer makes beside its own, and settles their values. Groups are the
// options of the typed choice of the group of reads whose answers hold what the question asks,
// with NoRead for covered. Choose is the operation, by name, that gives what the question asks
// beyond what held says the reads so far hold, among the groups that group, an answer of that
// choice, weighs: "" for none, and never one that left names. Fill is its calls, each value settled
// from the page, the question's words, the records the source knows or the route's own enums, or
// why the question settles none, and the optional values it left out; optional says whether it
// may give the values the route leaves optional. Fill gives more than one call when the question
// asks about each of the records a path value may be, one for each. Every read either makes goes
// through source.
type Reads interface {
	Catalogue() goingapi.Catalogue
	Groups(covered string) map[string]string
	Choose(ctx context.Context, source ReadSource, group agentloop.Decision, held string, left []string) (string, error)
	Fill(ctx context.Context, source ReadSource, operation string, optional bool) (calls []goingapi.Call, why string, left []string, err error)
}

// ReadSource is what choosing and filling a read needs of the answer that makes it, each as the
// run's person. Read makes a read of the catalogue that settles a value of another, and says
// whether it found what path names; a read past the answer's bound finds nothing. Known gives the
// records the reads so far hold of a collection, such as "broadcasts", by the value of member, such
// as "id", each with its name. Issue gives an issue's title, and whether the person may read it.
// Projects are the projects the person may read, each as its key, a space and its name, and whether
// they are every one of them.
type ReadSource interface {
	Read(ctx context.Context, path string, query url.Values) (json.RawMessage, bool, error)
	Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error)
	Known(collection, member string) map[string]string
	Issue(ctx context.Context, key string) (title string, found bool, err error)
	Projects() (projects []string, whole bool)
}

const readGroupAsk = "Which group of Dispatch's records holds what `request` asks for, where the reads Dispatch makes first do not give it? " +
	"Those reads give one issue the request names or is asked on, with its comments, asks, messages, documents, history, sub-issues and blockers; " +
	"lists, counts, tables and charts of issues and of asks; what a search of Dispatch's words finds; the projects; and which agent sessions work on which issues. " +
	"Choose none when those give all that `request` asks for, or when general knowledge alone answers it."

const readCovered = "None: the reads Dispatch makes first give all that `request` asks for, or general knowledge alone answers it."

var (
	wholeKey   = regexp.MustCompile(`^` + keyshape.IssueKeyShape + `$`)
	recordUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	nameFirst  = []string{"key", "title", "name", "label", "slug", "question", "state", "status"}
	titleNames = []string{"title", "name", "label", "question", "slug", "email", "login", "body"}
	labelVerbs = []string{"List", "Read", "Page", "Count", "Relay"}
	threadKind = map[string]string{"comments": "comment", "asks": "ask", "messages": "message"}
)

func (a *answer) askReadGroup(questions map[string]agentloop.Question) {
	if a.request.Reads != nil {
		questions[pickReadGroup] = choice(a.request.Reads.Groups(readCovered), "%s", readGroupAsk)
	}
}

type catalogueReader struct {
	a         *answer
	catalogue goingapi.Catalogue
	bound     int
	used      int
	chars     int
	known     map[string]map[string]map[string]string
	answers   map[string]heldAnswer
	rendered  map[string]bool
	stopped   bool
	filling   bool
}

func (a *answer) readCatalogue(ctx context.Context) error {
	group := a.look.readGroup
	if a.request.Reads == nil || group.Choice == "" || group.Choice == NoRead {
		return nil
	}
	bound, held := readBounds[a.request.Level]
	if !held {
		bound = readBounds[levelStandard]
	}
	r := &catalogueReader{a: a, catalogue: a.request.Reads.Catalogue(), bound: bound, known: map[string]map[string]map[string]string{},
		answers: map[string]heldAnswer{}, rendered: map[string]bool{}}
	left := r.madeBefore()
	for tries := 0; tries < bound && r.used < bound && r.chars < readsChars; tries++ {
		name, err := a.request.Reads.Choose(ctx, r, group, a.held(), left)
		if r.stopped {
			return nil
		}
		if err != nil || name == "" {
			return err
		}
		left = append(left, name)
		r.filling = true
		calls, why, unsaid, err := a.request.Reads.Fill(ctx, r, name, a.request.Level != levelFast)
		r.filling = false
		if r.stopped {
			return nil
		}
		if err != nil {
			return err
		}
		operation, _ := r.catalogue.Named(name)
		label := r.label(operation, "")
		if why != "" {
			a.facts = append(a.facts, fmt.Sprintf("Dispatch did not make the read %q, because the question does not settle which record it is of: %s "+
				"Say so in a few words and ask it, and never say that Dispatch holds nothing about it.", label, why))
			continue
		}
		for _, note := range unsaid {
			a.facts = append(a.facts, fmt.Sprintf("%s. So the read %q is of every one.", strings.TrimSuffix(note, "."), label))
		}
		calls = slices.DeleteFunc(calls, func(call goingapi.Call) bool {
			_, made := a.madeAlready(call.Target(operation))
			return made
		})
		switch {
		case len(calls) > 1:
			if err := r.readEach(ctx, operation, calls); err != nil {
				return err
			}
		case len(calls) == 1 && r.used < bound:
			if err := r.readCall(ctx, operation, calls[0]); err != nil {
				return err
			}
		}
	}
	return nil
}

var pagingKeys = []string{"limit", "offset", "cursor"}

func (a *answer) madeAlready(target string) (Read, bool) {
	if read, made := a.made[target]; made {
		return read, true
	}
	path, query, _ := strings.Cut(target, "?")
	if !onlyPaging(query) {
		return Read{}, false
	}
	for _, made := range slices.Sorted(maps.Keys(a.made)) {
		if madePath, madeQuery, _ := strings.Cut(made, "?"); madePath == path && onlyPaging(madeQuery) {
			return a.made[made], true
		}
	}
	return Read{}, false
}

func onlyPaging(query string) bool {
	values, err := url.ParseQuery(query)
	if err != nil {
		return false
	}
	for key := range values {
		if !slices.Contains(pagingKeys, key) {
			return false
		}
	}
	return true
}

func (r *catalogueReader) madeBefore() []string {
	var names []string
	for _, operation := range r.catalogue.Operations() {
		if _, made := r.a.madeAlready(operation.Pattern); made && operation.Method == http.MethodGet && !strings.Contains(operation.Pattern, "{") {
			names = append(names, operation.Name)
		}
	}
	return names
}

func (r *catalogueReader) readEach(ctx context.Context, operation goingapi.Operation, calls []goingapi.Call) error {
	var labels, targets []string
	for _, call := range calls {
		target := call.Target(operation)
		if _, read := r.answers[target]; !read && !r.rendered[target] && !slices.Contains(targets, target) {
			labels, targets = append(labels, r.label(operation, call.Path)), append(targets, target)
		}
	}
	if len(targets) > 0 {
		reads, err := r.a.run.GetEach(ctx, labels, targets)
		if err != nil {
			return err
		}
		for at, read := range reads {
			r.used++
			r.keep(labels[at], targets[at], operation, read)
		}
	}
	for _, call := range calls {
		if err := r.readCall(ctx, operation, call); err != nil {
			return err
		}
	}
	r.sayEach(operation, calls)
	return nil
}

func (r *catalogueReader) sayEach(operation goingapi.Operation, calls []goingapi.Call) {
	pattern, first, second := strings.Split(operation.Pattern, "/"), strings.Split(calls[0].Path, "/"), strings.Split(calls[1].Path, "/")
	for at := 1; at < min(len(pattern), len(first), len(second)); at++ {
		member, placeholder := strings.CutPrefix(pattern[at], "{")
		if !placeholder || first[at] == second[at] {
			continue
		}
		collection := pattern[at-1]
		if held := len(r.known[collection][strings.TrimSuffix(member, "}")]); held > len(calls) {
			r.a.facts = append(r.a.facts, fmt.Sprintf("The question asks about each of the %d %s that Dispatch's reads hold, and Dispatch made the read %q for %d of them. "+
				"Say so, with both numbers.", held, collection, r.label(operation, ""), len(calls)))
		}
		return
	}
}

func (a *answer) held() string {
	var b strings.Builder
	for _, fact := range a.facts {
		b.WriteString(fact + "\n")
	}
	for _, cited := range a.cites {
		b.WriteString(cut(strings.Join(strings.Fields(cited.text), " "), itemChars/4) + "\n")
	}
	return cut(b.String(), heldChars)
}

// Issue gives the title of an issue the person may read, read as the answer reads one.
func (r *catalogueReader) Issue(ctx context.Context, key string) (string, bool, error) {
	issue, found, err := r.a.issue(ctx, key)
	return issue.Title, found && err == nil, err
}

// Projects are the projects the answer read, each as its key, a space and its name, and whether it
// read every project that the person may list.
func (r *catalogueReader) Projects() ([]string, bool) {
	projects := make([]string, len(r.a.projects))
	for at, project := range r.a.projects {
		projects[at] = strings.TrimSpace(project.Key + " " + project.Name)
	}
	return projects, r.a.projectsRead.whole && !r.a.projectsRead.moved && !r.a.projectsRead.unread
}

// Read makes a read that settles a value of the read chosen, and keeps one read of the bound for
// that read itself. A read made before in this answer, by the answer or for the catalogue, is not
// made again.
func (r *catalogueReader) Read(ctx context.Context, path string, values url.Values) (json.RawMessage, bool, error) {
	operation, _, held := r.catalogue.Match(http.MethodGet, path, nil)
	target := path
	if len(values) != 0 {
		target += "?" + values.Encode()
	}
	if made, read := r.a.madeAlready(target); held && read {
		if made.Status/100 != 2 {
			return nil, false, nil
		}
		if _, kept := r.answers[target]; !kept {
			r.hold(operation, made.Body)
			r.answers[target] = heldAnswer{body: made.Body, status: made.Status}
		}
		return made.Body, true, nil
	}
	if _, read := r.answers[target]; !held || !read && r.used+1 >= r.bound {
		return nil, false, nil
	}
	body, status, err := r.get(ctx, r.label(operation, path), target, operation, false)
	if err != nil || status/100 != 2 {
		return nil, false, err
	}
	return body, true, nil
}

func (r *catalogueReader) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	if r.stopped {
		return nil, errNoCall
	}
	kept := r.a.kept()
	if r.filling {
		kept = r.a.keptToFill()
	}
	found, err := r.a.decideKeeping(ctx, state, questions, doCatalogue, kept)
	r.stopped = errors.Is(err, errNoCall)
	return found, err
}

// Known gives up to forty of the records the reads so far hold of collection, by member.
func (r *catalogueReader) Known(collection, member string) map[string]string {
	held := r.known[collection][member]
	offered := map[string]string{}
	for _, value := range slices.Sorted(maps.Keys(held)) {
		if len(offered) == knownOffered {
			break
		}
		offered[value] = held[value]
	}
	return offered
}

func (r *catalogueReader) get(ctx context.Context, label, target string, operation goingapi.Operation, fresh bool) ([]byte, int, error) {
	if held, read := r.answers[target]; read && !fresh {
		return held.body, held.status, nil
	}
	r.used++
	read, err := r.a.run.Get(ctx, label, target)
	if err != nil {
		return nil, 0, err
	}
	body, status := r.keep(label, target, operation, read)
	return body, status, nil
}

func (r *catalogueReader) keep(label, target string, operation goingapi.Operation, read Read) ([]byte, int) {
	if why := unreadWhy(read); why != "" {
		r.a.unread(label, why)
		r.answers[target] = heldAnswer{}
		return nil, 0
	}
	if read.Status/100 == 2 {
		r.hold(operation, read.Body)
		if degraded, wordsLeftOut := searchMarks(read.Body); degraded || wordsLeftOut {
			r.a.searchPartial(label)
		}
	}
	r.answers[target] = heldAnswer{body: read.Body, status: read.Status}
	return read.Body, read.Status
}

type heldAnswer struct {
	body   []byte
	status int
}

type catalogueRows struct {
	pages   []any
	targets []string
	total   int
	counted bool
	status  int
	moved   bool
	cut     bool
}

func (r *catalogueReader) readCall(ctx context.Context, operation goingapi.Operation, call goingapi.Call) error {
	label := r.label(operation, call.Path)
	if r.rendered[call.Target(operation)] {
		return nil
	}
	var read catalogueRows
	for reading := 1; reading <= listReads; reading++ {
		var err error
		if read, err = r.readRows(ctx, operation, call, label, reading); err != nil {
			return err
		}
		if !read.moved {
			break
		}
	}
	if read.status == http.StatusNotFound || read.status == http.StatusGone {
		r.a.facts = append(r.a.facts, fmt.Sprintf("The read %q found nothing that the person may read.", label))
		return nil
	}
	if read.status/100 != 2 {
		return nil
	}
	r.a.catalogued = true
	filters := readFilters(operation, call)
	for at, page := range read.pages {
		r.rendered[read.targets[at]] = true
		r.render(operation, label, filters, page)
	}
	switch {
	case read.moved:
		r.a.facts = append(r.a.facts, fmt.Sprintf("The list %q changed each time Dispatch read it, so only part of it is given here: say so, and give no number for all of them.", label))
	case read.cut && !read.counted:
		r.a.facts = append(r.a.facts, fmt.Sprintf("Only part of the list %q is given here, and Dispatch has no count of it all: say so, and give no number for all of them.", label))
	case read.cut:
		r.a.facts = append(r.a.facts, fmt.Sprintf("The list %q holds %d in all, and only part of it is given here: say so, and give no other number for all of them.", label, read.total))
	}
	return nil
}

func (r *catalogueReader) readRows(ctx context.Context, operation goingapi.Operation, call goingapi.Call, label string, reading int) (catalogueRows, error) {
	var read catalogueRows
	first := 0
	if sent := call.Query["offset"]; len(sent) == 1 {
		if held, err := strconv.Atoi(sent[0]); err == nil {
			first = held
		}
	}
	seen := map[string]bool{}
	last, rows, spent, next := "", 0, 0, first
	for {
		offset := first + max(rows-1, 0)
		if len(read.pages) > 0 && !read.counted {
			offset = next
		}
		paged, shown := call, label
		if reading > 1 {
			shown += " again"
		}
		if offset > 0 {
			paged.Query = maps.Clone(call.Query)
			if paged.Query == nil {
				paged.Query = map[string]goingapi.QueryValues{}
			}
			paged.Query["offset"] = goingapi.QueryValues{strconv.Itoa(offset)}
			shown = fmt.Sprintf("%s, from row %d", shown, offset+1)
		}
		target := paged.Target(operation)
		body, status, err := r.get(ctx, shown, target, operation, reading > 1)
		if err != nil {
			return read, err
		}
		var value any
		if status/100 == 2 && decode(body, &value) != nil {
			r.a.unread(shown, "its answer did not read as JSON")
			status = 0
		}
		if status/100 != 2 {
			if len(read.pages) == 0 {
				read.status = status
			} else {
				read.cut = true
			}
			return read, nil
		}
		items, total, counted := listOf(value)
		more, says := moreOf(value)
		if len(read.pages) > 0 {
			overlaps := len(items) > 0 && itemKey(items[0]) == last
			if counted != read.counted || counted && (len(items) < 2 || !overlaps || total != read.total) {
				read.moved = true
				return read, nil
			}
			if overlaps {
				items = items[1:]
				value.(map[string]any)["items"] = items
			}
		}
		read.status, read.total, read.counted = status, total, counted
		if counted || says {
			for _, item := range items {
				if seen[itemKey(item)] {
					read.moved = true
					return read, nil
				}
				seen[itemKey(item)] = true
			}
		}
		if counted && first+rows+len(items) > total {
			read.moved = true
			return read, nil
		}
		read.pages, read.targets = append(read.pages, value), append(read.targets, target)
		rows += len(items)
		span := pageSpan(value, paged.Query["limit"])
		next = offset + span - 1
		switch {
		case counted && (len(items) == 0 || first+rows == total):
			return read, nil
		case !counted && (!says || !more):
			return read, nil
		}
		if len(items) > 0 {
			last = itemKey(items[len(items)-1])
		}
		spent += min(len(body), readChars)
		if !takes(operation, "offset") || !counted && span < 2 || r.used >= r.bound || r.chars+spent >= readsChars {
			read.cut = true
			return read, nil
		}
	}
}

func listOf(value any) (items []any, total int, counted bool) {
	object, isObject := value.(map[string]any)
	if !isObject {
		items, _ = value.([]any)
		return items, 0, false
	}
	items, _ = object["items"].([]any)
	if number, isNumber := object["total"].(json.Number); isNumber && items != nil {
		if whole, err := number.Int64(); err == nil {
			return items, int(whole), true
		}
	}
	return items, 0, false
}

func moreOf(value any) (more, says bool) {
	object, _ := value.(map[string]any)
	more, says = object["has_more"].(bool)
	return more, says
}

func pageSpan(value any, asked goingapi.QueryValues) int {
	object, _ := value.(map[string]any)
	if number, isNumber := object["limit"].(json.Number); isNumber {
		if limit, err := number.Int64(); err == nil {
			return int(limit)
		}
	}
	if len(asked) != 1 {
		return 0
	}
	limit, _ := strconv.Atoi(asked[0])
	return limit
}

func itemKey(item any) string {
	if record, isRecord := item.(map[string]any); isRecord {
		return rowKey(record)
	}
	encoded, _ := json.Marshal(item)
	return string(encoded)
}

func takes(operation goingapi.Operation, key string) bool {
	return slices.ContainsFunc(operation.Query, func(parameter goingapi.Parameter) bool { return parameter.Name == key })
}

func (r *catalogueReader) label(operation goingapi.Operation, path string) string {
	return readLabel(r.catalogue, operation, path, "")
}

// ReadLabel is the words a run's line shows for a read of path, the same for a question and for a
// plan: "Read DEMO-15" for an issue, "Read the asks of DEMO-15" for one of an issue's threads or
// documents, "Read the document “Export limits”" for one document that called names, and else what
// the catalogue's operation of path reads, with the values path names. called is the words the plan
// shows for the record path reads, empty where it shows none.
func ReadLabel(catalogue goingapi.Catalogue, path, called string) string {
	operation, _, found := catalogue.Match(http.MethodGet, path, nil)
	if !found {
		return "Read " + path
	}
	return readLabel(catalogue, operation, path, called)
}

const (
	issuesPattern   = "/api/v2/issues/{key}"
	documentPattern = "/api/v2/artifacts/{id}"
)

func readLabel(catalogue goingapi.Catalogue, operation goingapi.Operation, path, called string) string {
	if operation.Pattern == documentPattern {
		return documentLabel(called)
	}
	_, values, _ := catalogue.Match(http.MethodGet, path, nil)
	if key := values["key"]; key != "" {
		switch strings.TrimPrefix(operation.Pattern, issuesPattern) {
		case "":
			return "Read " + key
		case "/comments", "/asks", "/messages":
			return threadLabel(collectionOf(operation.Pattern), key)
		case "/artifacts":
			return documentsLabel(key)
		}
	}
	said := catalogueLabel(strings.NewReplacer("The caller's", "Your", "the caller's", "your", "The caller", "You", "the caller", "you").Replace(operation.Says()))
	var shown []string
	for _, segment := range strings.Split(operation.Pattern, "/") {
		name, placeholder := strings.CutPrefix(segment, "{")
		value, err := url.PathUnescape(values[strings.TrimSuffix(name, "}")])
		if placeholder && err == nil && value != "" && len([]rune(value)) <= shownValue && !recordUUID.MatchString(value) {
			shown = append(shown, value)
		}
	}
	if len(shown) != 0 {
		said += " (" + strings.Join(shown, ", ") + ")"
	}
	return cut(said, labelRunes)
}

func catalogueLabel(said string) string {
	verb, rest, _ := strings.Cut(said, " ")
	switch {
	case verb == "Reads":
		return "Read " + rest
	case slices.Contains(labelVerbs, verb):
		past, _ := pastOf(strings.ToLower(verb))
		return past + " " + rest
	}
	runes := []rune(said)
	if len(runes) > 1 && !unicode.IsUpper(runes[1]) {
		runes[0] = unicode.ToLower(runes[0])
	}
	return "Read " + string(runes)
}

func collectionOf(pattern string) string {
	segments := strings.Split(pattern, "/")
	for at := len(segments) - 1; at >= 0; at-- {
		if segments[at] != "" && !strings.HasPrefix(segments[at], "{") {
			return segments[at]
		}
	}
	return ""
}

func (r *catalogueReader) render(operation goingapi.Operation, label, filters string, value any) {
	collection := collectionOf(operation.Pattern)
	items, listed := value.([]any)
	object, isObject := value.(map[string]any)
	if isObject {
		items, listed = object["items"].([]any)
	}
	spent := 0
	if !listed {
		if isObject {
			r.record(collection, label, object, &spent)
		} else {
			r.fact(fmt.Sprintf("%s: %s", answeredRead(label), cut(words(value, r.a.request.Now, 0), recordChars)), &spent)
		}
		return
	}
	if degraded, wordsLeftOut := searchMarks(encoded(value)); len(items) == 0 && !degraded && !wordsLeftOut {
		empty := answeredRead(label) + ", and the list it reads is empty: Dispatch holds no such record now"
		if filters != "" {
			empty = answeredRead(label) + ", and the list it reads with the filters " + filters + " is empty: Dispatch holds no record that these filters match now"
		}
		r.a.facts = append(r.a.facts, empty+". This is an answer, not a read that failed.")
	}
	if isObject {
		rest := maps.Clone(object)
		for _, name := range []string{"items", "total", "limit", "offset", "has_more"} {
			delete(rest, name)
		}
		if len(rest) != 0 {
			r.fact(fmt.Sprintf("The read %q also answered: %s", label, cut(words(rest, r.a.request.Now, 1), recordChars)), &spent)
		}
	}
	for _, item := range items {
		if spent >= readChars || r.chars >= readsChars {
			r.a.facts = append(r.a.facts, fmt.Sprintf("Not every record the read %q answered is given here, as they are too long: say so.", label))
			return
		}
		record, isRecord := item.(map[string]any)
		if !isRecord {
			r.fact(fmt.Sprintf("From the read %q: %s", label, cut(words(item, r.a.request.Now, 1), recordChars)), &spent)
			continue
		}
		r.record(collection, label, record, &spent)
	}
}

func encoded(value any) []byte {
	body, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return body
}

func answeredRead(label string) string {
	return fmt.Sprintf("The read %q answered", label)
}

func readFilters(operation goingapi.Operation, call goingapi.Call) string {
	target, err := url.Parse(call.Target(operation))
	if err != nil {
		return ""
	}
	values := target.Query()
	var said []string
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if !slices.Contains(pagingKeys, key) && key != "sort" && key != "order" {
			said = append(said, key+" "+strings.Join(values[key], " or "))
		}
	}
	return strings.Join(said, ", ")
}

func (r *catalogueReader) fact(line string, spent *int) {
	*spent += len(line)
	r.chars += len(line)
	r.a.facts = append(r.a.facts, line)
}

func (r *catalogueReader) record(collection, label string, record map[string]any, spent *int) {
	line := fmt.Sprintf("A record from the read %q: %s", label, cut(words(record, r.a.request.Now, 0), recordChars))
	item, linked := itemOf(collection, record)
	if !linked {
		r.fact(line, spent)
		return
	}
	*spent += len(line)
	r.chars += len(line)
	r.a.cite(item, line)
}

func textOf(record map[string]any, name string) string {
	held, _ := record[name].(string)
	return strings.TrimSpace(held)
}

func titleOf(record map[string]any) string {
	for _, name := range titleNames {
		if held := textOf(record, name); held != "" {
			return cut(held, knownLabel)
		}
	}
	return ""
}

func itemOf(collection string, record map[string]any) (Item, bool) {
	id, key, title := textOf(record, "id"), textOf(record, "key"), titleOf(record)
	owner := textOf(record, "issue_key")
	href := textOf(record, "href")
	switch {
	case strings.HasPrefix(href, "dispatch://") || strings.HasPrefix(href, "/") && !strings.HasPrefix(href, "//") && !strings.HasPrefix(href, "/api/"):
		return Item{Kind: singularOf(collection), ID: firstOf(id, key, href), Title: title, Href: href}, true
	case collection == "issues" && wholeKey.MatchString(key):
		return Item{Kind: "issue", ID: key, Title: textOf(record, "title"), Href: issueHref(key)}, true
	case collection == "agents" && textOf(record, "session_id") != "":
		session := textOf(record, "session_id")
		return Item{Kind: "session", ID: session, Title: title, Href: "/agents/" + url.PathEscape(session) + "/live"}, true
	case collection == "artifacts" && textOf(record, "slug") != "" && (owner != "" || textOf(record, "project") != ""):
		primary, _ := record["primary"].(bool)
		artifact := artifactRead{ID: id, Project: textOf(record, "project"), Slug: textOf(record, "slug"), Name: textOf(record, "name"), Primary: primary}
		if owner != "" {
			artifact.IssueKey = &owner
		}
		return Item{Kind: "document", ID: artifact.Slug, Title: artifact.title(), Href: artifact.href()}, true
	case threadKind[collection] != "" && id != "" && wholeKey.MatchString(owner):
		kind := threadKind[collection]
		return Item{Kind: kind, ID: id, Title: "a " + kind + " on " + owner, Href: "dispatch://" + owner + "/" + kind + "/" + id}, true
	}
	return Item{}, false
}

func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func singularOf(collection string) string {
	switch {
	case strings.HasSuffix(collection, "ies"):
		return strings.TrimSuffix(collection, "ies") + "y"
	case strings.HasSuffix(collection, "s"):
		return strings.TrimSuffix(collection, "s")
	}
	return collection
}

func words(value any, now time.Time, depth int) string {
	switch typed := value.(type) {
	case nil:
		return "none"
	case string:
		if _, err := time.Parse(time.RFC3339Nano, typed); err == nil {
			return when(typed, now)
		}
		return cut(strings.Join(strings.Fields(typed), " "), valueChars)
	case json.Number:
		return typed.String()
	case bool:
		return strconv.FormatBool(typed)
	case []any:
		if depth >= renderDepth {
			return "a list"
		}
		parts := make([]string, 0, len(typed))
		for _, member := range typed {
			parts = append(parts, words(member, now, depth+1))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		if depth >= renderDepth {
			return "a record"
		}
		names := slices.Sorted(maps.Keys(typed))
		slices.SortStableFunc(names, func(a, b string) int {
			at, bt := slices.Index(nameFirst, a), slices.Index(nameFirst, b)
			switch {
			case at >= 0 && bt >= 0:
				return at - bt
			case at >= 0:
				return -1
			case bt >= 0:
				return 1
			}
			return 0
		})
		parts := make([]string, 0, len(names))
		for _, name := range names {
			member := typed[name]
			if empty(member) {
				continue
			}
			parts = append(parts, name+": "+words(member, now, depth+1))
		}
		if depth == 0 {
			return strings.Join(parts, "; ")
		}
		return "{" + strings.Join(parts, "; ") + "}"
	}
	return fmt.Sprint(value)
}

func empty(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(typed) == ""
	case []any:
		return len(typed) == 0
	case map[string]any:
		return len(typed) == 0
	}
	return false
}

func (r *catalogueReader) hold(operation goingapi.Operation, body []byte) {
	var value any
	if decode(body, &value) != nil {
		return
	}
	r.holdIn(collectionOf(operation.Pattern), value, 0)
}

func (r *catalogueReader) holdIn(collection string, value any, depth int) {
	if depth > renderDepth {
		return
	}
	switch typed := value.(type) {
	case []any:
		for _, member := range typed {
			record, isRecord := member.(map[string]any)
			if !isRecord {
				continue
			}
			r.holdRecord(collection, record)
			r.holdIn(collection, record, depth+1)
		}
	case map[string]any:
		for name, member := range typed {
			if list, isList := member.([]any); isList {
				if name == "items" {
					r.holdIn(collection, list, depth)
				} else {
					r.holdIn(name, list, depth+1)
				}
			}
		}
	}
}

func (r *catalogueReader) holdRecord(collection string, record map[string]any) {
	title := titleOf(record)
	for name, member := range record {
		if !idName(name) {
			continue
		}
		var value string
		switch typed := member.(type) {
		case string:
			value = strings.TrimSpace(typed)
		case json.Number:
			if _, err := typed.Int64(); err == nil {
				value = typed.String()
			}
		}
		if value == "" {
			continue
		}
		if r.known[collection] == nil {
			r.known[collection] = map[string]map[string]string{}
		}
		if r.known[collection][name] == nil {
			r.known[collection][name] = map[string]string{}
		}
		r.known[collection][name][value] = title
	}
}

func idName(name string) bool {
	return slices.Contains([]string{"id", "key", "slug", "number", "login"}, name) || strings.HasSuffix(name, "_id") || strings.HasSuffix(name, "_key")
}
