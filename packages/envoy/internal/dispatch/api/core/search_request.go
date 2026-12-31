package core

import (
	"context"
	"fmt"

	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type SearchParameters struct {
	Text           string      `json:"-" dispatch:"private"`
	Project        string      `json:"-" dispatch:"private"`
	Projects       []string    `json:"-" dispatch:"private"`
	NumberProject  string      `json:"-" dispatch:"private"`
	Status         string      `json:"-" dispatch:"private"`
	Author         string      `json:"-" dispatch:"private"`
	Since          *time.Time  `json:"-" dispatch:"private"`
	Until          *time.Time  `json:"-" dispatch:"private"`
	Kinds          SearchKinds `json:"-" dispatch:"private"`
	KindsNamed     bool        `json:"-" dispatch:"private"`
	Limit          int         `json:"-" dispatch:"private"`
	Offset         int         `json:"-" dispatch:"private"`
	KeywordsOnly   bool        `json:"-" dispatch:"private"`
	WaitForMeaning bool        `json:"-" dispatch:"private"`
	Trees          bool        `json:"-" dispatch:"private"`
	VectorArms     bool        `json:"-" dispatch:"private"`
	RerankAsked    bool        `json:"-" dispatch:"private"`
	Display        bool        `json:"-" dispatch:"private"`
	ownKeys        []string
	stopWordsOnly  bool
	hiddenProject  bool
	Reading        *searchReading      `json:"-" dispatch:"private"`
	Engine         *searchEngine       `json:"-" dispatch:"private"`
	Versions       *store.TextVersions `json:"-" dispatch:"private"`
	missingIndexes store.SearchIndexSet
	builtin        bool
	rerank         bool
	lists          searchKeywordLists
	wideRows       int
	Who            model.Actor  `json:"-" dispatch:"private"`
	Viewer         model.Viewer `json:"-" dispatch:"private"`
	LogKey         string       `json:"-" dispatch:"private"`
	Clock          clock.Clock  `json:"-" dispatch:"private"`
	Deadline       time.Time    `json:"-" dispatch:"private"`
}

func (p SearchParameters) boundClock() clock.Clock {
	if p.Clock == nil {
		return clock.Real()
	}
	return p.Clock
}

func (p SearchParameters) projectScope() searchProjectScope {
	if len(p.Projects) > 0 {
		return searchSeveralProjects
	}
	return searchOneProject
}

func (p SearchParameters) namesProjects() bool {
	return p.Project != "" || p.projectScope() == searchSeveralProjects
}

func (p SearchParameters) everyProjectOfARestrictedMember() bool {
	return p.Viewer.Restricted && !p.namesProjects()
}

func (p SearchParameters) projectArgument() any {
	if p.projectScope() == searchSeveralProjects {
		if readable := p.readableProjects(); len(readable) > 0 {
			return readable
		}
		return p.Projects
	}
	return p.Project
}

func (p SearchParameters) readableProjects() []string {
	named := p.Projects
	if p.projectScope() == searchOneProject {
		if p.Project == "" {
			return nil
		}
		named = []string{p.Project}
	}
	if p.Viewer.All {
		return named
	}
	return slices.DeleteFunc(slices.Clone(named), func(project string) bool { return !p.Viewer.Reads(project) })
}

func (p SearchParameters) numberScope() string {
	switch {
	case p.projectScope() == searchSeveralProjects:
		return ""
	case p.Project != "":
		return p.Project
	}
	return p.NumberProject
}

func (p SearchParameters) filtered() bool {
	return p.Status != "" || p.Author != "" || p.Since != nil || p.Until != nil
}

func (p SearchParameters) ranksFirstAtACut() bool {
	return !p.filtered() && len(p.queryReading().words) > 0 && !p.stopWordsOnly
}

func (p SearchParameters) wordsAloneAtACut() bool {
	return p.Versions != nil && !p.Kinds.hasMeaningArm()
}

func (p SearchParameters) queryReading() searchReading {
	if p.Reading != nil {
		return *p.Reading
	}
	return ReadSearchQuery(p.Text)
}

type searchReading struct {
	words []string
}

func ReadSearchQuery(q string) searchReading {
	var reading searchReading
	isBreak := func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`!&|()<`, r) }
	dashes := 0
	readTerm := func(term string) {
		switch {
		case strings.EqualFold(term, "or"):
			dashes = 0
		case !searchHasWordRune(term):
			dashes += strings.Count(term, "-")
		default:
			word := strings.TrimLeft(term, "-")
			dashes += len(term) - len(word)
			if dashes%2 == 0 {
				reading.words = append(reading.words, strings.TrimRight(word, "-"))
			}
			dashes = 0
		}
	}
	for rest := q; rest != ""; {
		end := strings.IndexFunc(rest, func(r rune) bool { return r == '"' || isBreak(r) })
		switch {
		case end < 0:
			readTerm(rest)
			rest = ""
		case rest[end] != '"':
			readTerm(rest[:end])
			rest = strings.TrimLeftFunc(rest[end:], isBreak)
		default:
			readTerm(rest[:end])
			var body string
			body, rest, _ = strings.Cut(rest[end+1:], `"`)
			if dashes%2 == 0 {
				for _, piece := range strings.FieldsFunc(body, isBreak) {
					if piece = strings.Trim(piece, "-"); searchHasWordRune(piece) {
						reading.words = append(reading.words, piece)
					}
				}
			}
			dashes = 0
		}
	}
	return reading
}

func searchHasWordRune(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

func (r searchReading) FirstTerm() string {
	if len(r.words) == 0 {
		return ""
	}
	return r.words[0]
}

const (
	searchKeyProjectForm = `[A-Za-z][A-Za-z0-9]{1,9}`
	searchKeyGapForm     = `[-\s]`
	searchKeyNumberForm  = `[0-9]{1,9}`
)

var (
	searchIssueKeyPattern        = regexp.MustCompile(`^(` + searchKeyProjectForm + `)` + searchKeyGapForm + `+(` + searchKeyNumberForm + `)$`)
	searchCompactIssueKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{2,18}$`)
	SearchIssueNumberPattern     = regexp.MustCompile(`^([0-9]{1,9})$`)
	searchIssueKeyInWordPattern  = regexp.MustCompile(`([A-Za-z][A-Za-z0-9]{1,9})-([0-9]{1,9})`)
)

func searchKeyForms(q string) (keys []string, number int) {
	text := strings.TrimSpace(q)
	if match := searchIssueKeyPattern.FindStringSubmatch(text); match != nil {
		if parsed, _ := strconv.Atoi(match[2]); parsed > 0 {
			return []string{fmt.Sprintf("%s-%d", strings.ToUpper(match[1]), parsed)}, 0
		}
		return nil, 0
	}
	if match := SearchIssueNumberPattern.FindStringSubmatch(text); match != nil {
		parsed, _ := strconv.Atoi(match[1])
		return nil, parsed
	}
	if searchCompactIssueKeyPattern.MatchString(text) {
		for split := len(text) - 1; split >= 2 && len(text)-split <= 9; split-- {
			if text[split] < '0' || text[split] > '9' {
				break
			}
			if parsed, _ := strconv.Atoi(text[split:]); split <= 10 && parsed > 0 {
				keys = append(keys, fmt.Sprintf("%s-%d", strings.ToUpper(text[:split]), parsed))
			}
		}
	}
	return keys, 0
}

func SearchKeyProjectsSQL(words string) string {
	project, number := `left(`+words+`, cut.at)`, `substr(`+words+`, cut.at + 1)`
	return `(select upper(` + project + `) from generate_series(2, 10) as cut (at)
		where ` + number + ` ~ '^` + searchKeyGapForm + `*` + searchKeyNumberForm + `$' and ` + number + ` ~ '[1-9]'
		  and ` + project + ` ~ '^` + searchKeyProjectForm + `$')`
}

func searchKeysIn(words []string) []string {
	var keys []string
	for _, word := range words {
		for _, at := range searchKeyMatches(word) {
			number, _ := strconv.Atoi(word[at[4]:at[5]])
			key := fmt.Sprintf("%s-%d", strings.ToUpper(word[at[2]:at[3]]), number)
			if slices.Contains(keys, key) {
				continue
			}
			if keys = append(keys, key); len(keys) == contracts.SearchKindDepth {
				return keys
			}
		}
	}
	return keys
}

func searchKeyMatches(word string) [][]int {
	var matches [][]int
	continues := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || unicode.Is(unicode.Pc, r)
	}
	for _, at := range searchIssueKeyInWordPattern.FindAllStringSubmatchIndex(word, -1) {
		before, _ := utf8.DecodeLastRuneInString(word[:at[0]])
		rest := word[at[1]:]
		after, _ := utf8.DecodeRuneInString(rest)
		version := len(rest) > 1 && rest[0] == '.' && rest[1] >= '0' && rest[1] <= '9'
		if at[0] > 0 && continues(before) || rest != "" && continues(after) || version {
			continue
		}
		if number, _ := strconv.Atoi(word[at[4]:at[5]]); number == 0 {
			continue
		}
		matches = append(matches, at)
	}
	return matches
}

func searchKeyProjectsAlone(text string) []string {
	var projects []string
	for _, word := range strings.Fields(text) {
		last := 0
		for _, at := range searchKeyMatches(word) {
			if searchHasWordRune(word[last:at[0]]) {
				return nil
			}
			if project := strings.ToUpper(word[at[2]:at[3]]); !slices.Contains(projects, project) {
				projects = append(projects, project)
			}
			last = at[1]
		}
		if searchHasWordRune(word[last:]) {
			return nil
		}
	}
	return projects
}

func searchKeyCredential(ctx context.Context) []byte {
	lazy, ok := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if !ok {
		return nil
	}
	credential, err := access.CredentialArgument(lazy.Caller)
	if err != nil {
		return nil
	}
	return credential
}

func searchOwnIssueKeys(ctx context.Context, q store.Queryer, text, scope string, viewer model.Viewer) ([]string, error) {
	keys, number := searchKeyForms(text)
	if len(keys) != 0 {
		return keys, nil
	}
	if number == 0 {
		return []string{}, nil
	}
	rows, err := q.Query(ctx,
		`select key from issues where number = $1 and ($2 = '' or project_key = $2) and `+
			access.ProjectClause("project_key", "$3")+` order by project_key`,
		number, scope, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (p SearchParameters) leadKeys(ctx context.Context, q store.Queryer) ([]string, error) {
	keys, err := searchOwnIssueKeys(ctx, q, p.Text, p.numberScope(), p.Viewer)
	if err != nil || len(keys) != 0 {
		return keys, err
	}
	return searchKeysIn(p.queryReading().words), nil
}

func searchQueryBase(parameters SearchParameters) []any {
	return []any{parameters.Text, parameters.projectArgument(), parameters.Limit,
		parameters.queryReading().FirstTerm(), headlineOptions, parameters.Offset,
		contracts.SearchKindDepth, searchFusionK}
}

func searchQOpenerArguments(parameters SearchParameters) []any {
	keys := parameters.ownKeys
	if keys == nil {
		keys = []string{}
	}
	arguments := []any{keys, parameters.Status, parameters.Author, parameters.Since}
	if parameters.Until != nil {
		arguments = append(arguments, parameters.Until)
	}
	return arguments
}

func searchQueryArguments(ctx context.Context, parameters SearchParameters) []any {
	arguments := append(searchQueryBase(parameters), searchQOpenerArguments(parameters)...)
	arguments = append(arguments, refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer))
	return appendSearchOrigins(ctx, arguments, parameters.Trees)
}

func searchMeaningQueryArguments(ctx context.Context, parameters SearchParameters, vector []float32, identity string) []any {
	arguments := append(searchQueryBase(parameters), embed.Literal(vector), searchMeaningFloor, identity)
	arguments = append(arguments, searchQOpenerArguments(parameters)...)
	arguments = append(arguments, refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer))
	return appendSearchOrigins(ctx, arguments, parameters.Trees)
}
