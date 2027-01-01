package question

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

const (
	pickStatus    = "status"
	pickAssignee  = "assignee"
	pickLabel     = "label"
	pickWhen      = "when"
	pickSpan      = "span"
	pickGroup     = "group"
	pickShape     = "shape"
	pickItems     = "items"
	pickAlsoOpen  = "also_open"
	labelCalled   = "called:"
	alsoOpenBound = 0.3
	pickAgent     = "agent"
	pickWaitingOn = "waiting_on"
	priorityAsk   = "priority:"
	listedMax     = 50
	othersNamed   = 8
	childrenRead  = 250
	everSince     = "1970-01-01T00:00:00Z"
	countColumn   = "issues"
	asksColumn    = "asks"
	openAsks      = "open asks"
	monthsBack    = 12
)

const (
	shapeList   = "list"
	shapeNumber = "number"
	shapeTable  = "table"
	shapeChart  = "chart"
)

var statuses = []string{"triage", "backlog", "icebox", "todo", "in_progress", "testing", "needs_review", "retro", "done"}

// A grouping whose held is set leaves out the items that do not hold its field, and held says so
// of those it counts.
type grouping struct {
	field, per, words, held string
	time                    bool
}

var groupings = map[string]grouping{
	"status":         {field: "status", words: "by status"},
	"priority":       {field: "priority", words: "by priority"},
	"assignee":       {field: "assignee", words: "by assignee"},
	"label":          {field: "labels", words: "by label"},
	"project":        {field: "project", words: "by project"},
	"parent":         {field: "parent", words: "by parent", held: "that have a parent"},
	"claim":          {field: going.FieldClaim, words: "by claim holder"},
	"closed_week":    {field: "closed_at", per: going.PerWeek, words: "closed per week", held: "that are closed", time: true},
	"created_week":   {field: "created_at", per: going.PerWeek, words: "created per week", time: true},
	"closed_month":   {field: "closed_at", per: going.PerMonth, words: "closed per month", held: "that are closed", time: true},
	"created_month":  {field: "created_at", per: going.PerMonth, words: "created per month", time: true},
	"closed_day":     {field: "closed_at", per: going.PerDay, words: "closed per day", held: "that are closed", time: true},
	"created_day":    {field: "created_at", per: going.PerDay, words: "created per day", time: true},
	"ask_state":      {field: "state", words: "by state"},
	"ask_waiting_on": {field: "waiting_on_person", words: "by the person they wait on"},
}

type span struct {
	since, before time.Time
	words, title  string
}

func (a *answer) wantsListing(targets []string) bool {
	look := a.look
	switch {
	case look.askListing || look.listing:
		return true
	case look.children && len(targets) == 1 && (look.chart || look.table || look.count):
		return true
	case len(targets) == 0 && (look.chart || look.table || look.count || labelsAsked.MatchString(a.request.Words)):
		return true
	}
	return false
}

func (a *answer) spans() map[string]span {
	now := a.request.Now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monday := day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	january := time.Date(now.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	spans := map[string]span{
		"none":       {words: ""},
		"today":      {since: day, before: day.AddDate(0, 0, 1), words: "today"},
		"yesterday":  {since: day.AddDate(0, 0, -1), before: day, words: "yesterday"},
		"this_week":  {since: monday, before: day.AddDate(0, 0, 1), words: "this week"},
		"last_week":  {since: monday.AddDate(0, 0, -7), before: monday, words: "last week"},
		"this_month": {since: first, before: day.AddDate(0, 0, 1), words: "this month"},
		"last_month": {since: first.AddDate(0, -1, 0), before: first, words: "last month"},
		"this_year":  {since: january, before: day.AddDate(0, 0, 1), words: "this year"},
		"last_year":  {since: january.AddDate(-1, 0, 0), before: january, words: "last year"},
	}
	for _, weeks := range []int{2, 4, 6, 8, 12} {
		spans[fmt.Sprintf("last_%d_weeks", weeks)] = span{since: monday.AddDate(0, 0, -7*(weeks-1)), before: day.AddDate(0, 0, 1),
			words: fmt.Sprintf("in the last %d weeks", weeks)}
	}
	for back := range monthsBack {
		start := first.AddDate(0, -back, 0)
		spans[start.Format("2006-01")] = span{since: start, before: start.AddDate(0, 1, 0), words: "in " + start.Format("January 2006")}
	}
	a.namedSpans(spans)
	return spans
}

func (a *answer) listingQuestions(rows []map[string]any, asks bool) map[string]agentloop.Question {
	questions := map[string]agentloop.Question{}
	shapes := map[string]string{
		shapeList:   "a list of the items themselves",
		shapeNumber: "one number, such as how many there are",
		shapeTable:  "a table of counts or of items",
		shapeChart:  "a chart, a graph or a plot",
	}
	questions[pickShape] = choice(shapes, "Which shape of answer does `request` ask for? Choose chart when it says chart, graph or plot, and when it counts items per day, per week or per month, a series over time, and does not say table. Choose table when it says table or breakdown.")
	groups := map[string]string{"none": "no grouping: one list or one number"}
	allowed := []string{"status", "priority", "assignee", "label", "project", "parent", "claim", "closed_week", "created_week", "closed_month", "created_month", "closed_day", "created_day"}
	if asks {
		allowed = []string{"project", "ask_state", "ask_waiting_on"}
	}
	for _, id := range allowed {
		groups[id] = groupings[id].words
	}
	questions[pickGroup] = choice(groups, "How does `request` ask to group the items it counts or charts, such as per project, by status, by assignee or per week? Choose none when it groups nothing.")
	questions[pickItems] = noul("Does `request` ask for the issues or asks themselves, so that the answer names each one? It does when it asks which they are, what is left, or for a list, and when it only describes them, as in open bugs in OPS or children that aren't done yet. Answer no when it asks how many there are, or how they split into groups, such as per project or by status.")
	spans := a.spans()
	spanWords := map[string]string{}
	for id, s := range spans {
		spanWords[id] = s.words
		if id == "none" {
			spanWords[id] = "no time span"
		}
	}
	questions[pickSpan] = choice(spanWords, "Which time span does `request` limit the items to, by when they were closed or made? Today is %s. Choose none when it names no span.", a.request.Now.UTC().Format("Monday 2 January 2006"))
	if asks {
		questions[pickStatus] = choice(map[string]string{"any": "every ask, answered or not", "open": "only open asks", "answered": "only answered or closed asks"},
			"Which asks does `request` ask about?")
		questions[pickWaitingOn] = choice(a.askWaiters(rows), "Which one person does `request` limit the asks to, by the person each ask waits on? `you` in the state is the person who asks, so mine, my asks and waiting on me mean that person. Choose any when it names none, or when it groups by that person. Choose other only when it names a person who is none of the choices.")
		return questions
	}
	states := map[string]string{"any": "every issue, the closed ones included", "open": "only open issues, of any status but done", "done": "only closed or done issues"}
	for _, status := range statuses {
		if _, held := states[status]; !held {
			states[status] = "only issues in status " + statusWords(status)
		}
	}
	questions[pickStatus] = choice(states, "Which issues does `request` limit to by status? Choose any when it limits none, as in all statuses or every issue, and when it asks whether they are closed or done.")
	questions[pickAlsoOpen] = noul("Does `request` ask how many issues are open now, as one more number beside the items it counts or lists, such as the total and, besides it, how many are open, still open, left or remaining? Answer no when it asks one thing only, and when open only limits the items it counts or lists, as in how many open bugs there are.")
	for priority := range 4 {
		questions[fmt.Sprintf("%sP%d", priorityAsk, priority)] = noul("Does `request` limit the issues to some priorities, and is P%d one of them?", priority)
	}
	people := map[string]string{"any": "no limit by assignee", "nobody": "only issues with no assignee",
		pickOther: "only issues assigned to a person the request names who is none of these choices"}
	for _, address := range a.namedAddresses() {
		people[address] = "only issues assigned to " + address
	}
	labels := map[string]string{"any": "no limit by label", pickOther: "only issues with a label the request names that is none of these choices"}
	for _, row := range rows {
		if person, isText := row["assignee"].(string); isText && person != "" {
			people[person] = "only issues assigned to " + person
		}
		if held, isList := row["labels"].([]any); isList {
			for _, label := range held {
				if text, isText := label.(string); isText {
					labels[text] = "only issues labelled " + text
					if project := a.projectNamed(text); project != nil {
						labels[text] = fmt.Sprintf("%s as the name of the project %s, which is no label: no limit by label", project.Name, project.Key)
						labels[labelCalled+text] = fmt.Sprintf("only issues with the label %s, when `request` says label, tag, labelled or tagged of %s", text, text)
					}
				}
			}
		}
	}
	if a.me != "" {
		people[a.me] = "only issues assigned to " + a.person() + ", the person who asks"
	}
	questions[pickAssignee] = choice(people, "Which assignee does `request` limit the issues to? `you` in the state is the person who asks, so mine, my issues and assigned to me mean that person. Choose any when it names none, or when it groups by person. Choose other only when it names a person who is none of the choices.")
	questions[pickAgent] = choice(a.agentFilters(rows), "Which one agent session does `request` limit the issues to, by the session their events route to or the session that holds their claim? When it says this agent, the session is the one of `page`. Choose any when it names no agent session. Choose other only when it names an agent session that is none of the choices.")
	questions[pickLabel] = choice(labels, "Which one label does `request` limit the issues to, by name or by a word of the same stem, such as bugs for bug or alerts for alert? Choose any when it names none, or when it groups by label. A priority such as P0, a status such as in progress, and a project or a person are no labels. Choose other only when it speaks of a label or a tag that is none of the choices, whatever it groups by.")
	questions[pickWhen] = choice(map[string]string{"closed": "when they were closed", "created": "when they were made"},
		"Which time does `request` count or limit the issues by, when they were closed or when they were made? Choose closed when it says closed, done or finished.")
	return questions
}

type listing struct {
	shape, group string
	items        bool
	chain        going.Chain
	title        string
	steps        []int
	rows         []map[string]any
	asks         bool
	scope        string
	parent       string
	described    []string
	unmatched    []string
	query        url.Values
	countable    bool
	alsoOpen     bool
	source       listed
}

func (a *answer) list(ctx context.Context, targets []string) error {
	a.listed = true
	asks := a.look.listsAsks()
	byParent := a.look.children && len(targets) == 1 && !asks
	if !byParent {
		if found, err := a.sayScope(ctx); err != nil || !found {
			return err
		}
	}
	scope := a.scope()
	var source listed
	var err error
	parent := ""
	switch {
	case byParent:
		parent = targets[0]
		source, err = a.listChildren(ctx, parent)
	case asks:
		source, err = a.listAll(ctx, "asks", scope)
	default:
		source, err = a.listAll(ctx, "issues", scope)
	}
	if err != nil || len(source.steps) == 0 {
		return err
	}
	questions := a.listingQuestions(source.rows, asks)
	state, err := json.Marshal(a.state())
	if err != nil {
		return err
	}
	found, err := a.decideRead(ctx, state, questions, doList)
	if errors.Is(err, errNoCall) {
		return nil
	}
	if err != nil {
		return err
	}
	if missed := misanswered(questions, found); missed != "" {
		return fmt.Errorf("question: the decision model answered no %s", missed)
	}
	l := a.shapeListing(decisions(found), asks, scope, parent)
	if len(l.unmatched) > 0 {
		a.sayUnmatched(l, source)
		return nil
	}
	if asks && decisions(found).pick(pickStatus) == "open" {
		if source, err = a.listAll(ctx, openAsks, scope); err != nil || len(source.steps) == 0 {
			return err
		}
	}
	l.steps, l.rows, l.source = source.steps, source.rows, source
	if parent == "" && !l.countsEachStatus() {
		a.sayPart(source)
	}
	return a.show(ctx, l)
}

func (a *answer) sayUnmatched(l listing, source listed) {
	noun := l.noun()
	limit := strings.Join(l.unmatched, " and ")
	part := ""
	if !source.whole {
		part = fmt.Sprintf(" These are not all%s of them, so say that others may fit.", ofAll(source.counted, source.total))
	}
	a.facts = append(a.facts, fmt.Sprintf("The question limits the %s to %s it names, and none of the %d %s that Dispatch read fits that name.%s Say so in a few words, give no number for it, and never answer for the %s without that limit.",
		noun, limit, len(source.rows), source.of, part, noun))
}

func (l listing) noun() string {
	if l.asks {
		return asksColumn
	}
	return countColumn
}

func (a *answer) listChildren(ctx context.Context, parent string) (listed, error) {
	out := listed{of: "sub-issues of " + parent}
	read, found, err := a.get(ctx, "Read the sub-issues of "+parent, "/api/v2/issues?"+query(map[string]string{"parent": parent, "limit": strconv.Itoa(childrenRead)}), nil)
	if err != nil || !found {
		return out, err
	}
	var body struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := decode(read.Body, &body); err != nil {
		return out, err
	}
	out.rows, out.steps, out.total, out.whole = body.Items, []int{read.Step}, body.Total, len(body.Items) >= body.Total
	return out, nil
}

var (
	groupNamed  = regexp.MustCompile(`(?i)\b(?:by|per)\s+(?:(?:claim|closed|closing|created|creation|ask)\s+)?(?:status|state|priority|assignee|person|label|tag|project|parent|epic|claim|holder|week|month|day)\b|\bper\s+(?:agent|session)\b`)
	countNamed  = regexp.MustCompile(`(?i)\b(?:how\s+many|numbers?\s+of|counts?|totals?)\b`)
	itemsNamed  = regexp.MustCompile(`(?i)\b(?:list|which)\s+(?:(?:all|of|the|every|me|my|our|open|closed|done|finished|blocked|unassigned|P\d|[\p{L}\p{N}]+-(?:labell?ed|tagged)|(?-i:[A-Z][A-Z0-9]+))\s+)*(?:issues|bugs|asks|alerts|tickets|P\ds)\b`)
	itemsMaybe  = regexp.MustCompile(`(?i)\b(?:list\w*|names?|which|what|whose|each|every|sort\w*|order\w*|rank\w*)\b`)
	labelNamed  = regexp.MustCompile(`(?i)([\p{L}\p{N}]+)-(?:labell?ed|tagged)\b|\bwith\s+(?:the|an?)\s+([\p{L}\p{N}_./-]+)\s+(?:label|tag)\b`)
	labelsAsked = regexp.MustCompile(`(?i)\b(?:which|what)\s+(?:labels|tags)\b`)
	labelWord   = regexp.MustCompile(`(?i)\b(?:label|tag)`)
	labelNever  = map[string]bool{"un": true, "non": true, "mis": true, "re": true, "auto": true, "same": true, "top": true}
)

// wantsItems settles whether a request that names a group asks for the issues or for their counts.
// The decision model takes open bugs by priority for a list of the bugs, and which bugs are open, per
// priority for counts, so its wish decides only where the words do not.
func (a *answer) wantsItems(wish float64) bool {
	words := a.request.Words
	counted := countNamed.MatchString(words)
	switch {
	case groupNamed.MatchString(words) && (counted || !itemsMaybe.MatchString(words)):
		return false
	case !counted && itemsNamed.MatchString(words):
		return true
	}
	return wish > sure
}

// projectNamed is the project the request names whose name is the label, or nil.
func (a *answer) projectNamed(label string) *projectRead {
	for at, project := range a.projects {
		if strings.EqualFold(project.Name, label) && a.namesProject(project) {
			return &a.projects[at]
		}
	}
	return nil
}

// labelOf puts the label that the decision model picked right where the words say otherwise. It
// picks none for zebra-labelled issues where the issues it is shown carry no such label, and at
// times a missing one for a question that asks which labels there are.
func (a *answer) labelOf(picked string) string {
	words := a.request.Words
	named := slices.ContainsFunc(labelNamed.FindAllStringSubmatch(words, -1), func(found []string) bool {
		return !labelNever[strings.ToLower(found[1]+found[2])]
	})
	switch {
	case picked == "any" && named:
		return pickOther
	case strings.HasPrefix(picked, labelCalled):
		return strings.TrimPrefix(picked, labelCalled)
	case a.projectNamed(picked) != nil:
		return "any"
	case picked == pickOther && labelsAsked.MatchString(words) && len(labelWord.FindAllString(words, 2)) == 1:
		return "any"
	}
	return picked
}

func (a *answer) shapeListing(found decisions, asks bool, scope, parent string) listing {
	l := listing{shape: found.pick(pickShape), group: found.pick(pickGroup), items: found.yes(pickItems), asks: asks, scope: scope, parent: parent,
		query: url.Values{}, countable: true}
	if groupings[l.group].field != "" {
		l.items = a.wantsItems(found[pickItems].Noul)
	}
	if scope != "" {
		l.query.Set("project", scope)
	}
	if parent != "" {
		l.query.Set("parent", parent)
	}
	if a.look.chart {
		l.shape = shapeChart
	}
	var words []string
	filter := func(t going.Transform, said string) {
		l.chain = append(l.chain, t)
		if said != "" {
			words = append(words, said)
		}
	}
	noun := "issues"
	if asks {
		noun = "asks"
		l.query.Set("state", "all")
		switch state := found.pick(pickStatus); state {
		case "open":
			filter(going.Transform{Op: going.TransformFilter, Field: "state", Is: new(going.Operand("open"))}, "open")
			l.query.Set("state", "open")
		case "answered":
			filter(going.Transform{Op: going.TransformFilter, Field: "state", In: []going.Operand{"answered", "resolved"}}, "answered")
			filter(going.Transform{Op: going.TransformFilter, Field: "resolution.kind", IsNot: new(going.Operand("retracted"))}, "")
			l.countable = false
		}
		switch person := found.pick(pickWaitingOn); person {
		case "", "any":
		case pickOther:
			l.unmatched = append(l.unmatched, "the person the asks wait on")
		default:
			filter(going.Transform{Op: going.TransformFilter, Field: "waiting_on_person", Is: new(going.Operand(person))}, "")
			l.countable = false
			noun += " that wait on " + person
		}
	} else {
		l.alsoOpen = found.pick(pickStatus) != "open" && found[pickAlsoOpen].Noul > alsoOpenBound
		switch status := found.pick(pickStatus); status {
		case "any", "":
		case "open":
			filter(going.Transform{Op: going.TransformFilter, Field: "closed_at", Present: new(false)}, "open")
			l.query.Set("open", "true")
		case "done":
			filter(going.Transform{Op: going.TransformFilter, Field: "closed_at", Present: new(true)}, statusWords("done"))
			l.query.Set("closed_from", everSince)
		default:
			filter(going.Transform{Op: going.TransformFilter, Field: "status", Is: new(going.Operand(status))}, statusWords(status))
			l.query.Set("status", status)
		}
		var priorities []going.Operand
		var named []string
		for priority := range 4 {
			if found.yes(fmt.Sprintf("%sP%d", priorityAsk, priority)) {
				priorities = append(priorities, going.Operand(fmt.Sprint(priority)))
				named = append(named, fmt.Sprintf("P%d", priority))
			}
		}
		if len(priorities) > 0 && len(priorities) < 4 {
			filter(going.Transform{Op: going.TransformFilter, Field: "priority", In: priorities}, strings.Join(named, " and "))
			for _, priority := range priorities {
				l.query.Add("priority", string(priority))
			}
		}
		switch label := a.labelOf(found.pick(pickLabel)); label {
		case "", "any":
		case pickOther:
			l.unmatched = append(l.unmatched, "the label")
		default:
			filter(going.Transform{Op: going.TransformFilter, Field: "labels", Has: new(going.Operand(label))}, "")
			l.query.Set("label", label)
			noun = label + " issues"
		}
		switch person := found.pick(pickAssignee); person {
		case "", "any":
		case "nobody":
			filter(going.Transform{Op: going.TransformFilter, Field: "assignee", Present: new(false)}, "")
			l.countable = false
			noun += " with no assignee"
		case pickOther:
			l.unmatched = append(l.unmatched, "the assignee")
		default:
			filter(going.Transform{Op: going.TransformFilter, Field: "assignee", Is: new(going.Operand(person))}, "")
			l.countable = false
			noun += " assigned to " + person
		}
		if found.pick(pickAgent) == pickOther {
			l.unmatched = append(l.unmatched, "the agent session")
		}
		if by, session, held := strings.Cut(found.pick(pickAgent), ":"); held {
			switch by {
			case "route":
				filter(going.Transform{Op: going.TransformFilter, Field: "route", Is: new(going.Operand(sessionRoute + session))}, "")
				l.countable = false
				noun += " routed to " + a.sessionTitle(session)
			case "claim":
				filter(going.Transform{Op: going.TransformFilter, Field: "claim.actor.id", Is: new(going.Operand(session))}, "")
				l.countable = false
				noun += " claimed by " + a.sessionTitle(session)
			}
		}
	}
	timeField := "created_at"
	if found.pick(pickWhen) == "closed" {
		timeField = "closed_at"
	}
	group, grouped := groupings[l.group]
	if grouped && group.time {
		timeField = group.field
	}
	if s, held := a.spans()[found.pick(pickSpan)]; held && s.words != "" {
		filter(going.Transform{Op: going.TransformFilter, Field: timeField, Since: s.since.Format(time.DateOnly)}, "")
		filter(going.Transform{Op: going.TransformFilter, Field: timeField, Before: s.before.Format(time.DateOnly)}, "")
		verb := "made"
		if timeField == "closed_at" {
			verb = "closed"
			words = slices.DeleteFunc(words, func(said string) bool { return said == "closed" || said == statusWords("done") })
			l.query.Set("closed_from", s.since.Format(time.RFC3339))
			l.query.Set("closed_to", s.before.Format(time.RFC3339))
		} else {
			l.countable = false
		}
		noun += " " + verb + " " + cmp.Or(s.title, s.words)
	} else if a.namesTime() {
		a.facts = append(a.facts, "The question names a time, and Dispatch could not hold the items to it. The items below are of every time. Say which time the answer covers, and never say that Dispatch holds nothing about the time asked for.")
	}
	subject := strings.TrimSpace(strings.Join(append(words, noun), " "))
	titled := subject
	switch {
	case parent != "":
		subject += " under " + parent
		titled = strings.Replace(titled, "issues", "sub-issues", 1)
	case scope != "":
		subject += " of " + scope
		titled += " of " + scope
	}
	saysClosed := group.field == "closed_at" && (slices.Contains(words, "closed") || slices.Contains(words, statusWords("done")) || strings.Contains(noun, " closed "))
	if group.held != "" && !saysClosed {
		subject += " " + group.held
		l.countable = false
	}
	l.described = append(l.described, subject)
	if grouped {
		if group.time {
			l.chain = append(l.chain, going.Transform{Op: going.TransformFilter, Field: group.field, Present: new(true)})
		}
		if l.group == "parent" {
			l.chain = append(l.chain, going.Transform{Op: going.TransformFilter, Field: "parent", Present: new(true)})
		}
		column := countColumn
		if asks {
			column = asksColumn
		}
		l.chain = append(l.chain, going.Transform{Op: going.TransformGroup, Field: group.field, Per: group.per, As: groupColumn(l.group, group)},
			going.Transform{Op: going.TransformCount, As: column})
		if group.time {
			l.chain = append(l.chain, going.Transform{Op: going.TransformSort, Field: groupColumn(l.group, group), Order: "asc"})
		} else {
			l.chain = append(l.chain, going.Transform{Op: going.TransformSort, Field: column, Order: "desc"})
		}
		said := group.words
		if strings.Contains(titled, "closed ") {
			said = strings.TrimPrefix(group.words, "closed ")
		}
		titled += " " + said
	}
	l.title = sentenceCase(numberless(titled))
	return l
}

func groupColumn(id string, group grouping) string {
	switch {
	case group.per != "":
		return group.per
	case id == "label":
		return "label"
	}
	return group.field
}

var standaloneDigit = regexp.MustCompile(`(^|[^\p{L}\p{N}_])\p{Nd}`)

func numberless(words string) string {
	return strings.Join(slices.DeleteFunc(strings.Fields(words), standaloneDigit.MatchString), " ")
}

func sentenceCase(words string) string {
	if words == "" {
		return words
	}
	return strings.ToUpper(words[:1]) + words[1:]
}

func (a *answer) show(ctx context.Context, l listing) error {
	refs := make([]going.StepRef, 0, len(l.steps))
	for _, step := range l.steps {
		refs = append(refs, going.StepRef{Step: step, Call: 1})
	}
	grouped := l.group != "" && l.group != "none" && groupings[l.group].field != ""
	matched, err := l.filters().Run(l.rows)
	if err != nil {
		return err
	}
	itemsAsked, byGroup := l.items && l.shape != shapeChart, grouped
	group, within := groupings[l.group], ""
	groups, unheld := l.chain.Run(l.rows)
	// No row holds the group's field where nobody holds a claim, so all the rows are one group.
	byStatus := l.countsEachStatus()
	if one := unheld != nil || len(groups) == 1; grouped && !byStatus && (unheld != nil || l.shape != shapeChart && (itemsAsked || one)) {
		grouped, l.chain = false, l.filters()
		if !one {
			within = group.field
		}
		if one || group.time {
			l.title = strings.TrimSuffix(l.title, " "+strings.TrimPrefix(group.words, "closed "))
		}
		if l.shape == shapeChart {
			l.shape = shapeNumber
			a.facts = append(a.facts, fmt.Sprintf("None of the %s can be grouped %s, because Dispatch holds that for none of them, so no chart is shown. Say so in the answer.", l.described[0], group.words))
		}
	}
	noun := l.noun()
	if err := a.countFact(ctx, l, matched); err != nil {
		return err
	}
	if l.alsoOpen {
		if err := a.openCount(ctx, l); err != nil {
			return err
		}
	}
	if !l.asks && labelsAsked.MatchString(a.request.Words) {
		a.facts = append(a.facts, labelsOf(matched, l.source.whole))
	}
	if !l.asks {
		var issues []issueRead
		for _, row := range matched[:min(len(matched), listedMax)] {
			var issue issueRead
			if remarshal(row, &issue) == nil {
				issues = append(issues, issue)
			}
		}
		if err := a.readRouteTitles(ctx, issues...); err != nil {
			return err
		}
	}
	a.citeRows(matched, l.asks)
	switch {
	case byStatus:
		return a.drawEachStatus(ctx, l)
	case grouped && len(groups) == 0:
		return nil
	case grouped:
		kind := going.BlockTable
		switch {
		case l.shape == shapeChart && len(groups) > 1:
			kind = going.BlockChart
		case l.shape == shapeChart:
			a.facts = append(a.facts, "All of these "+a.oneGroup(l.group, groups[0])+", so a table of one row is shown in place of a chart. Say it in the answer, and name it.")
		}
		return a.draw(ctx, going.RunBlock{Kind: kind, Title: l.title, Steps: refs, Chain: l.chain}, len(groups))
	case !itemsAsked && (l.shape == shapeNumber || a.look.count && l.shape != shapeTable && l.shape != shapeChart):
		if !l.source.whole {
			return nil
		}
		chain := append(slices.Clone(l.chain), going.Transform{Op: going.TransformCount, As: noun})
		return a.draw(ctx, going.RunBlock{Kind: going.BlockMetric, Title: l.title, Steps: refs, Chain: chain, Field: noun, Label: sentenceCase(noun)}, 1)
	case (itemsAsked || l.shape == shapeTable) && len(matched) > 0 && (!l.asks || byGroup):
		columns, order := []string{"key", "title", "status", "assignee", "priority"}, "key"
		if l.asks {
			columns, order = askColumns(matched), "issue"
		}
		sorted := columns[0]
		columns = inNamedOrder(a.request.Words, columns)
		if fact := spreadFact(spreadOf(matched, columns), len(matched), noun); fact != "" {
			a.facts = append(a.facts, fact)
		}
		chain := append(slices.Clone(l.chain), going.Transform{Op: going.TransformSort, Field: sorted, Order: "asc"})
		if within != "" {
			chain, order = append(chain, going.Transform{Op: going.TransformSort, Field: within, Order: "asc"}), groupColumn(l.group, group)
			if !slices.Contains(columns, within) {
				columns = append(columns, within)
			}
		}
		if len(matched) > listedMax {
			a.facts = append(a.facts, fmt.Sprintf("The table lists the first %d of them by %s, and %d more are not in it.", listedMax, order, len(matched)-listedMax))
		}
		return a.draw(ctx, going.RunBlock{Kind: going.BlockTable, Title: l.title, Steps: refs, Chain: chain, Columns: columns}, len(matched))
	}
	return nil
}

// oneGroup says where the items of a listing are when they are all in one group. A chart is refused
// fewer than two points.
func (a *answer) oneGroup(id string, row map[string]any) string {
	group := groupings[id]
	value := when(fmt.Sprint(row[groupColumn(id, group)]), a.request.Now)
	if group.time {
		return "fall in the " + group.per + " of " + value
	}
	return "are in one group " + group.words + ", " + value
}

// askColumns are the columns of a table of asks. A row whose ask waits on nobody holds no
// waiting_on_person, and a table is refused a column that none of its rows holds.
func askColumns(rows []map[string]any) []string {
	columns := []string{"issue_key", "question", "state"}
	if slices.ContainsFunc(rows, func(row map[string]any) bool { return row["waiting_on_person"] != nil }) {
		columns = append(columns, "waiting_on_person")
	}
	return columns
}

// countFact says how many items the answer is about. It gives a number only when the server
// counted it: the list read was whole, or a count read of the same filters answers it. Where the
// question's filters keep some of a whole read, it gives the whole too, or says that they keep all.
func (a *answer) countFact(ctx context.Context, l listing, rows []map[string]any) error {
	matched := len(rows)
	if l.source.whole && (matched > 0 || !l.countable) {
		a.keepCount(l.described[0], matched)
		fact := fmt.Sprintf("Number of %s: %d.", l.described[0], matched)
		if whole := len(l.rows); len(l.filters()) > 0 && l.source.of != "" {
			switch others, keys := otherIssues(l.rows, rows); {
			case matched < whole && matched > 0 && !l.asks && len(others) == 1:
				fact += fmt.Sprintf(" Of all %d %s, the other is %s: give both numbers, and name it.", whole, l.source.of, others[0])
				a.others = keys
			case matched < whole && matched > 0 && !l.asks && len(others) <= othersNamed:
				fact += fmt.Sprintf(" Of all %d %s, the other %d are %s: give both numbers, and name them.", whole, l.source.of, len(others), strings.Join(others, ", "))
				a.others = keys
			case matched < whole:
				fact += fmt.Sprintf(" That is %d of all %d %s: give both numbers.", matched, whole, l.source.of)
			case matched == whole:
				fact += fmt.Sprintf(" That is every one of the %d %s: say so.", whole, l.source.of)
			}
		}
		a.facts = append(a.facts, fact)
		return nil
	}
	if l.countable {
		base, label := "/api/v2/issues", "Count the "+l.described[0]
		if l.asks {
			base = "/api/v2/asks"
		}
		total, counted, err := a.count(ctx, base, label, l.query)
		if err != nil {
			return err
		}
		switch {
		case counted && l.source.whole && total == 0:
			a.keepCount(l.described[0], 0)
			a.facts = append(a.facts, fmt.Sprintf("Number of %s: 0.", l.described[0]))
			return nil
		case counted && l.countsEachStatus():
			a.keepCount(l.described[0], total)
			a.facts = append(a.facts, fmt.Sprintf("Number of %s: %d. This number is the server's count.", l.described[0], total))
			return nil
		case counted:
			a.keepCount(l.described[0], total)
			a.facts = append(a.facts, fmt.Sprintf("Number of %s: %d. This number is the server's count. The items and any block below are the %d rows Dispatch read, not all of them.",
				l.described[0], total, matched))
			return nil
		case l.source.whole:
			a.facts = append(a.facts, fmt.Sprintf("Dispatch read all %d %s and found no %s among them, but it could not confirm that with its own count. Say that it found none in what it read, and never say that there are none.",
				len(l.rows), l.noun(), l.described[0]))
			return nil
		}
	}
	if matched == 0 {
		a.facts = append(a.facts, fmt.Sprintf("Dispatch read %d %s, which are not all of them, and found no %s among them. The others were not read: say so, and never say that there are none.",
			len(l.rows), l.noun(), l.described[0]))
		return nil
	}
	a.facts = append(a.facts, fmt.Sprintf("Dispatch read %d %s, which is not all of them, and it could not count them all. Say that the answer is of these %d, and give no number for all of them.",
		matched, l.described[0], matched))
	return nil
}

// openCount says how many issues of the listing's project or parent are open, for a question that
// asks that beside the items it limits. The number is the server's count, or the count of a whole read.
func (a *answer) openCount(ctx context.Context, l listing) error {
	of, values, whole := "open issues", url.Values{"open": {"true"}}, ""
	if l.source.counted && l.source.of != "" {
		whole = fmt.Sprintf(", of all %d %s", l.source.total, l.source.of)
	}
	switch {
	case l.parent != "":
		of += " under " + l.parent
		values.Set("parent", l.parent)
	case l.scope != "":
		of += " of " + l.scope
		values.Set("project", l.scope)
	}
	if l.source.whole {
		open := 0
		for _, row := range l.rows {
			if row["closed_at"] == nil {
				open++
			}
		}
		a.facts = append(a.facts, fmt.Sprintf("Number of %s: %d%s. Give both numbers.", of, open, whole))
		return nil
	}
	total, counted, err := a.count(ctx, "/api/v2/issues", "Count the "+of, values)
	switch {
	case err != nil:
		return err
	case counted:
		a.facts = append(a.facts, fmt.Sprintf("Number of %s: %d%s. This number is the server's count: give both numbers.", of, total, whole))
	default:
		a.facts = append(a.facts, fmt.Sprintf("Dispatch could not count the %s. Say so, and give no number for them.", of))
	}
	return nil
}

// countsEachStatus says that the listing shows its issues by status, and Dispatch read only some of
// them, so that one count of the server for each status gives the block its rows.
func (l listing) countsEachStatus() bool {
	return l.group == "status" && l.countable && !l.asks && !l.source.whole && len(l.source.steps) > 0 && (!l.items || l.shape == shapeChart)
}

// drawEachStatus draws the listing's issues by status from one count read of the server for each status.
func (a *answer) drawEachStatus(ctx context.Context, l listing) error {
	var refs []going.StepRef
	counted := 0
	named := l.query.Get("status")
	for _, status := range statuses {
		if named != "" && named != status {
			continue
		}
		values := url.Values{}
		for key, held := range l.query {
			values[key] = slices.Clone(held)
		}
		values.Set("status", status)
		total, held, err := a.count(ctx, "/api/v2/issues", "Count the "+l.described[0]+" in status "+statusWords(status), values)
		switch {
		case err != nil:
			return err
		case !held:
			a.facts = append(a.facts, fmt.Sprintf("Dispatch could not count the %s in status %s, so it shows no count of them by status. Say so.", l.described[0], statusWords(status)))
			return nil
		case total > 0:
			counted += total
			refs = append(refs, going.StepRef{Step: a.made["/api/v2/issues?"+values.Encode()].Step, Call: 1, Total: countColumn, With: map[string]string{"status": status}})
		}
	}
	if len(refs) == 0 {
		return nil
	}
	block := going.RunBlock{Kind: going.BlockTable, Title: l.title, Steps: refs, Chain: going.Chain{{Op: going.TransformSort, Field: countColumn, Order: "desc"}},
		Columns: []string{"status", countColumn}}
	if l.shape == shapeChart && len(refs) > 1 {
		block.Kind, block.Columns, block.X, block.Y = going.BlockChart, nil, "status", countColumn
	}
	drawn := len(a.blocks)
	if err := a.draw(ctx, block, len(refs)); err != nil || len(a.blocks) == drawn {
		return err
	}
	fact := fmt.Sprintf("The %s counts %d %s by status, the server's count of each status.", blockWords(block.Kind), counted, l.described[0])
	if whole, held := a.countedTotal(l.query); held && whole > counted {
		fact += fmt.Sprintf(" The server counts %d of them in all, so %d are in a status Dispatch did not count: say so.", whole, whole-counted)
	}
	a.facts = append(a.facts, fact)
	return nil
}

// countedTotal is the total of the count read of the query that the answer made, if it made one.
func (a *answer) countedTotal(query url.Values) (int, bool) {
	values := url.Values{}
	for key, held := range query {
		values[key] = slices.Clone(held)
	}
	values.Set("limit", "1")
	values.Set("offset", "0")
	var body struct {
		Total *int `json:"total"`
	}
	read, made := a.made["/api/v2/issues?"+values.Encode()]
	if !made || decode(read.Body, &body) != nil || body.Total == nil {
		return 0, false
	}
	return *body.Total, true
}

// otherIssues are the issues of a whole read that the question's filters left out, each with its
// status.
func otherIssues(read, kept []map[string]any) (others, keys []string) {
	held := map[string]bool{}
	for _, row := range kept {
		held[fmt.Sprint(row["key"])] = true
	}
	for _, row := range read {
		if key := fmt.Sprint(row["key"]); !held[key] {
			others = append(others, fmt.Sprintf("%s (%s)", key, statusWords(fmt.Sprint(row["status"]))))
			keys = append(keys, strings.ToUpper(key))
		}
	}
	return others, keys
}

func (a *answer) keepCount(described string, count int) {
	a.counted, a.none = fmt.Sprintf("The number of %s is %d", described, count), count == 0
	if a.none {
		a.counted = "There are no " + described
	}
}

func (a *answer) askWaiters(rows []map[string]any) map[string]string {
	waiters := map[string]string{"any": "no limit by the person an ask waits on",
		pickOther: "only asks that wait on a person the request names who is none of these choices"}
	for _, address := range a.namedAddresses() {
		waiters[address] = "only asks that wait on " + address
	}
	for _, row := range rows {
		if person, isText := row["waiting_on_person"].(string); isText && person != "" {
			waiters[person] = "only asks that wait on " + person
		}
	}
	if a.me != "" {
		waiters[a.me] = "only asks that wait on " + a.person() + ", the person who asks"
	}
	return waiters
}

var mailAddress = regexp.MustCompile(`[\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)+`)

func (a *answer) namedAddresses() []string {
	return mailAddress.FindAllString(strings.ToLower(a.request.Words), -1)
}

const sessionRoute = "session:"

func (a *answer) agentFilters(rows []map[string]any) map[string]string {
	filters := map[string]string{"any": "no limit by agent session",
		pickOther: "only issues of an agent session the request names that is none of these choices"}
	for _, row := range rows {
		var issue issueRead
		if remarshal(row, &issue) != nil {
			continue
		}
		if issue.Route != nil && strings.HasPrefix(*issue.Route, sessionRoute) {
			session := strings.TrimPrefix(*issue.Route, sessionRoute)
			filters["route:"+session] = "only issues whose events route to " + a.sessionNamed(session)
		}
		if claim := issue.Claim; claim != nil && claim.Actor.Kind == "session" {
			if claim.Actor.Origin != nil && claim.Actor.Origin.SessionTitle != "" {
				a.claimTitles[claim.Actor.ID] = claim.Actor.Origin.SessionTitle
			}
			filters["claim:"+claim.Actor.ID] = "only issues whose claim " + a.sessionNamed(claim.Actor.ID) + " holds"
		}
	}
	return filters
}

func (a *answer) sessionTitle(session string) string {
	for _, row := range a.roster {
		if row.SessionID == session && strings.TrimSpace(row.Title) != "" {
			return row.Title
		}
	}
	if title := a.claimTitles[session]; title != "" {
		return title
	}
	for _, issue := range a.issues {
		if claim := issue.Claim; claim != nil && claim.Actor.ID == session && claim.Actor.Origin != nil && claim.Actor.Origin.SessionTitle != "" {
			return claim.Actor.Origin.SessionTitle
		}
	}
	return "the agent session " + session
}

// authorNamed names the author of a comment, a message or an ask; a session by its title too where
// the answer knows it, so that its words are said to be the words of the session the answer names.
func (a *answer) authorNamed(author actorRead) string {
	if author.Kind == "session" && (author.Origin == nil || author.Origin.SessionTitle == "") {
		return a.sessionNamed(author.ID)
	}
	return author.named()
}

func (a *answer) sessionNamed(session string) string {
	if title := a.sessionTitle(session); title != "the agent session "+session {
		return fmt.Sprintf("the agent session %q (%s)", title, session)
	}
	return "the agent session " + session
}

func (l listing) filters() going.Chain {
	return slices.DeleteFunc(slices.Clone(l.chain), func(t going.Transform) bool { return t.Op != going.TransformFilter })
}

func labelsOf(rows []map[string]any, whole bool) string {
	var labels []string
	for _, row := range rows {
		var issue issueRead
		if remarshal(row, &issue) == nil {
			labels = append(labels, issue.Labels...)
		}
	}
	slices.Sort(labels)
	said, others := "The labels that these issues carry: "+strings.Join(slices.Compact(labels), ", ")+".", "others can carry more"
	if len(labels) == 0 {
		said, others = "None of these issues carries a label.", "others can"
	}
	if !whole {
		said += " Dispatch did not read all of the issues, so " + others + "."
	}
	return said
}

func (a *answer) citeRows(rows []map[string]any, asks bool) {
	for at, row := range rows {
		if at == listedMax {
			a.facts = append(a.facts, fmt.Sprintf("Only the first %d of them are among the items below.", listedMax))
			return
		}
		if asks {
			var ask askRead
			if remarshal(row, &ask) == nil && ask.IssueKey != nil {
				a.cite(Item{Kind: "ask", ID: ask.ID, Title: "an ask on " + *ask.IssueKey, Href: "dispatch://" + *ask.IssueKey + "/ask/" + ask.ID},
					cut(ask.whole(*ask.IssueKey, a.authorNamed(ask.Author), a.request.Now), itemChars))
			}
			continue
		}
		var issue issueRead
		if remarshal(row, &issue) == nil && issue.Key != "" {
			line := issue.line()
			if labelWord.MatchString(a.request.Words) {
				line += " · labels " + joinedOr(issue.Labels, "none")
			}
			if issue.Claim != nil {
				line += " · claim held by " + issue.Claim.Actor.named()
			}
			if issue.Route != nil && *issue.Route != "" {
				line += " · updates go to " + a.sessionNamed(strings.TrimPrefix(*issue.Route, sessionRoute))
			}
			if issue.ClosedAt != nil {
				line += " · closed " + when(*issue.ClosedAt, a.request.Now)
			}
			a.citeIssue(issue, line)
		}
	}
}

func (a *answer) draw(ctx context.Context, block going.RunBlock, rows int) error {
	drawn, err := a.run.Draw(ctx, block)
	if err != nil {
		var refused BlockRefusal
		if asRefusal(err, &refused) {
			a.facts = append(a.facts, "Dispatch could not draw the "+blockWords(block.Kind)+", so give the answer in words.")
			return nil
		}
		return err
	}
	if rows > len(drawn.Rows) && block.Kind != going.BlockMetric {
		a.facts = append(a.facts, fmt.Sprintf("The %s holds %d of the %d rows the reads make, and the %d others are not drawn in it: say so.",
			blockWords(block.Kind), len(drawn.Rows), rows, rows-len(drawn.Rows)))
	}
	a.blocks = append(a.blocks, drawn)
	a.shaped = true
	return nil
}

func blockWords(kind string) string {
	if kind == going.BlockMetric {
		return "number"
	}
	return kind
}

func rowsText(rows []map[string]any, now time.Time) string {
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		parts := make([]string, 0, len(row))
		for _, name := range slices.Sorted(maps.Keys(row)) {
			value := fmt.Sprint(row[name])
			if text, isText := row[name].(string); isText {
				value = when(text, now)
			}
			parts = append(parts, name+" "+value)
		}
		lines = append(lines, strings.Join(parts, ", "))
	}
	return strings.Join(lines, "\n")
}

var timeWords = regexp.MustCompile(`(?i)\b(yesterday|today|tomorrow|quarter|fortnight|ago|since|before|between|until|recent|recently|lately|earlier|latest|newest|oldest|q[1-4])\b`)

// namesTime says whether the person's words name a time, so that an answer that holds the items
// to no time says so.
func (a *answer) namesTime() bool {
	return len(namedDays(a.request.Words, a.request.Now.UTC())) > 0 || timeWords.MatchString(a.request.Words)
}
