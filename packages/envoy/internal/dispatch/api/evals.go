package api

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
)

// What the items route (evals_items.go) reads of an eval read: the registry over this server's
// database, the window and the compare range a read asks for, the repositories it reads and its
// page, and the refusals of a query key it does not take.
//
// A window is the UTC days its [from, to) covers, a window ending inside a day covering that day:
// the day rows are whole days, so the answer states the days it folded rather than the instants
// it was asked for (evalDaysOf).

const (
	// evalPageDefault and evalPageMax are an eval read's page: limit is 1 to evalPageMax,
	// evalPageDefault where the caller names none.
	evalPageDefault = 50
	evalPageMax     = 200

	// evalRepoMax is the most repositories an eval read's `repo` names, a repository the query
	// repeats counted once, and evalRepoBytes the most bytes one of them holds, the bound of a
	// reading's attributes.repo (evals' key bound): a longer name is the repository of no stored
	// row. Every statement of the read sends the list among its parameters, and at these bounds it
	// takes at most 100 × (512 + 4) bytes, about 50 KiB of the 256 KiB a statement's parameters
	// take at most (evals' statementBytes), as a slug's 512 bytes keep the parameters of each
	// statement of a write under it.
	evalRepoMax   = 100
	evalRepoBytes = 512

	// evalSessionQueryKey is the one query key every eval route takes beside those its shape
	// declares: the `session` parameter every operation carries (actingPerson, openapi.go's
	// openAPISessionParameter).
	evalSessionQueryKey = "session"
)

// evalQueryKeys is the query keys one eval read takes, read from the query struct its route
// names (routeRow.Query, in the route's file): every key it declares, the struct's `query` tags
// (queryKeysOf), any other of which the read refuses (undeclaredQueryKey), and those it takes one
// value of, in name order, each of which it refuses named twice (repeatedQueryKey): the fields
// that are no list (oneValueQueryKeys) and the global session parameter, which every route reads
// one value of (actingPerson). A list field there is a key the read takes any number of values of.
type evalQueryKeys struct {
	declared, oneValue []string
}

// evalQueryKeysOf is the query keys of params, an eval read's query struct.
func evalQueryKeysOf(params any) evalQueryKeys {
	oneValue := append(oneValueQueryKeys(params), evalSessionQueryKey)
	slices.Sort(oneValue)
	return evalQueryKeys{declared: queryKeysOf(params), oneValue: oneValue}
}

// evalItemsQueryKeys is the query keys the items read takes (evalQueryKeysOf), read once when the
// package starts.
var evalItemsQueryKeys = evalQueryKeysOf(evalItemsQuery{})

// queryKeysOf is the keys params, a route's query struct, declares: each field's `query` tag.
func queryKeysOf(params any) []string {
	structure := reflect.TypeOf(params)
	keys := make([]string, 0, structure.NumField())
	for index := range structure.NumField() {
		if key, tagged := structure.Field(index).Tag.Lookup("query"); tagged {
			keys = append(keys, key)
		}
	}
	return keys
}

// oneValueQueryKeys is the keys params, a route's query struct, declares for one value: the
// `query` tag of each field that is no list, in the order params declares them. A list field is a
// key the route takes any number of values of.
func oneValueQueryKeys(params any) []string {
	structure := reflect.TypeOf(params)
	keys := make([]string, 0, structure.NumField())
	for index := range structure.NumField() {
		field := structure.Field(index)
		if key, tagged := field.Tag.Lookup("query"); tagged && field.Type.Kind() != reflect.Slice {
			keys = append(keys, key)
		}
	}
	return keys
}

// undeclaredQueryKey refuses a query carrying a key its eval route does not take: 400
// INVALID_QUERY naming the first such key in name order, where declared is the keys the route's
// shape declares and the global session parameter is taken by every route; nil where every key
// is one of those. A read that passed over a key it does not take would answer a question other
// than the one asked: a caller still sending the old `scope=` would be answered every issue as if
// it had been answered the roots.
func undeclaredQueryKey(query url.Values, declared []string) error {
	for _, key := range slices.Sorted(maps.Keys(query)) {
		if key == evalSessionQueryKey || slices.Contains(declared, key) {
			continue
		}
		// The key is the request's, of any length, and the refusal of a write is the answer its
		// idempotency key keeps, so it names the key cut to a field's bound.
		if len(declared) == 0 {
			return errorf(apicode.InvalidQuery, "%q is no query key of this route, which takes none but %s", evals.BoundedField(key), evalSessionQueryKey)
		}
		return errorf(apicode.InvalidQuery, "%q is no query key of this route, which takes %s and %s",
			evals.BoundedField(key), strings.Join(declared, ", "), evalSessionQueryKey)
	}
	return nil
}

// evalRange is a range of whole UTC days an answer folded: [from, to), both UTC midnights, and how
// many days that is.
type evalRange struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Days int       `json:"days"`
}

func newEvalRange(days evals.Range) evalRange {
	return evalRange{From: days.From, To: days.To, Days: int(days.To.Sub(days.From) / (24 * time.Hour))}
}

// evalCompareRange is the answer's compare range, null where the request named none.
func evalCompareRange(compare *evals.Range) *evalRange {
	if compare == nil {
		return nil
	}
	return new(newEvalRange(*compare))
}

// registry is the eval registry over this server's database, writing `evals-md` through its
// document service and its events through its broker, and attributing the pull requests its day
// rows count through its Attributor (Deps.Attributor).
func (s *server) registry() *evals.Store {
	return evals.New(s.deps.Store, s.deps.Docs, s.deps.Events, s.deps.Attributor)
}

// evalRanges is the window and the compare range one eval read asked for: each as the whole UTC
// days it covers, and each as the instants it was asked for, [from, to), whose end the
// failing-jobs rows look back measures.FailingWindow from, as the Pipeline route looks back from
// its at.
type evalRanges struct {
	window      evals.Range
	compare     *evals.Range
	from, to    time.Time
	compareFrom time.Time
	compareTo   time.Time
}

// evalDaysOf is the UTC days [from, to) covers: from the midnight of from's day to the midnight
// after the day of to's last instant, so a window ending inside a day covers that day.
func evalDaysOf(from, to time.Time) evals.Range {
	first := measures.Midnight(from)
	return evals.Range{From: first, To: measures.Midnight(to.Add(-time.Nanosecond)).AddDate(0, 0, 1)}
}

// evalRangeDays is the UTC days of days, a range of whole UTC days (evalDaysOf), oldest first, as
// YYYY-MM-DD: the days a fold over the range's day rows puts its parts on.
func evalRangeDays(days evals.Range) []string {
	var shown []string
	for day := days.From; day.Before(days.To); day = day.AddDate(0, 0, 1) {
		shown = append(shown, day.Format(time.DateOnly))
	}
	return shown
}

// parseEvalRanges reads an eval read's window and compare range: from and to as every delivery
// route reads them (parseDeliveryWindow: RFC3339 in the UTC years 1 to 9999, the last 7 days by
// default, at most 84 days), and compare_from and compare_to, both or neither, read the same way
// and held to the same bound, though the two ranges need not be of one length. A range whose days
// end past the year 9999 is refused too (R18): its answer states the midnight after its last day,
// so a to on 9999-12-31 would end it at 10000-01-01, which no JSON answer can write.
func parseEvalRanges(query url.Values) (evalRanges, error) {
	from, to, err := parseDeliveryWindow(query)
	if err != nil {
		return evalRanges{}, err
	}
	ranges := evalRanges{window: evalDaysOf(from, to), from: from.UTC(), to: to.UTC()}
	if err := evalDaysAnswerable("to", ranges.window); err != nil {
		return evalRanges{}, err
	}
	if query.Has("compare_from") != query.Has("compare_to") {
		return evalRanges{}, errors.New("compare_from and compare_to come together: name both, or neither")
	}
	if !query.Has("compare_from") {
		return ranges, nil
	}
	compareFrom, err := parseOptionalRFC3339(query, "compare_from", time.Time{})
	if err != nil {
		return evalRanges{}, err
	}
	compareTo, err := parseOptionalRFC3339(query, "compare_to", time.Time{})
	if err != nil {
		return evalRanges{}, err
	}
	if !compareFrom.Before(compareTo) {
		return evalRanges{}, errors.New("compare_from must be before compare_to")
	}
	if compareTo.Sub(compareFrom) > maxDeliveryWindow {
		return evalRanges{}, errors.New("compare_from..compare_to must not span more than 84 days")
	}
	ranges.compare = new(evalDaysOf(compareFrom, compareTo))
	if err := evalDaysAnswerable("compare_to", *ranges.compare); err != nil {
		return evalRanges{}, err
	}
	ranges.compareFrom, ranges.compareTo = compareFrom.UTC(), compareTo.UTC()
	return ranges, nil
}

// evalDaysAnswerable refuses days whose end, the midnight after their last day, is past the year
// 9999, naming the key, to or compare_to, that ends them there.
func evalDaysAnswerable(key string, days evals.Range) error {
	if days.To.Year() > 9999 {
		return fmt.Errorf("%s ends its days at %s, past the year 9999, which no answer can write: the last day a window may cover is 9999-12-30",
			key, days.To.Format(time.RFC3339))
	}
	return nil
}

// evalReadQuery is what every eval read reads of its query: the window and the compare range, the
// repositories whose day rows it folds (repo, none for the project's own rows), and the page.
type evalReadQuery struct {
	ranges evalRanges
	repos  []string
	limit  int
	offset int
}

// parseEvalReadQuery reads what every eval read takes of its query; keys is the keys the reading
// route takes (evalItemsQueryKeys), any other of which is refused (undeclaredQueryKey), as is a
// key named more than once that the read takes one value of (repeatedQueryKey). A malformed key
// is 400 INVALID_QUERY naming it; the page is limit, 1 to evalPageMax (evalPageDefault where
// absent), and offset, from 0.
func parseEvalReadQuery(query url.Values, keys evalQueryKeys) (evalReadQuery, error) {
	if err := undeclaredQueryKey(query, keys.declared); err != nil {
		return evalReadQuery{}, err
	}
	if err := repeatedQueryKey(query, keys.oneValue); err != nil {
		return evalReadQuery{}, err
	}
	ranges, err := parseEvalRanges(query)
	if err != nil {
		return evalReadQuery{}, invalidEvalQuery(err)
	}
	repos, err := parseEvalRepos(query)
	if err != nil {
		return evalReadQuery{}, invalidEvalQuery(err)
	}
	limit, offset, err := parseOffsetPage(query, evalPageDefault, evalPageMax)
	if err != nil {
		return evalReadQuery{}, err
	}
	return evalReadQuery{ranges: ranges, repos: repos, limit: limit, offset: offset}, nil
}

// invalidEvalQuery is err as the 400 INVALID_QUERY an eval read answers a malformed key with.
func invalidEvalQuery(err error) error {
	return errorf(apicode.InvalidQuery, "%s", err.Error())
}

// repeatedQueryKey refuses a query naming more than once a key its route takes one value of: 400
// INVALID_QUERY naming the first such key in the order oneValue gives them, nil where none is. An
// eval read's oneValue is the keys of its query struct that are no list and the global session
// parameter, in name order (evalQueryKeys).
// Such a key is read as its first value, so ?from=A&from=B would be answered the window from A: a
// question other than the one asked, as a key the route does not take would be
// (undeclaredQueryKey). A list key of the shape (every read's repositories) is taken any number of
// times.
func repeatedQueryKey(query url.Values, oneValue []string) error {
	for _, key := range oneValue {
		if err := namedOnce(query, key); err != nil {
			return err
		}
	}
	return nil
}

// namedOnce refuses a query naming key more than once, for a route that reads one value of it:
// 400 INVALID_QUERY naming the key and how many times the query names it, nil where it names the
// key once or not at all.
func namedOnce(query url.Values, key string) error {
	if named := len(query[key]); named > 1 {
		return errorf(apicode.InvalidQuery, "%q is named %d times, and this route reads one value of it", key, named)
	}
	return nil
}

// parseEvalRepos reads `repo`, repeatable: the repositories whose day rows a read folds in place
// of the project's own, each once, in the order the query first names it. An empty value names no
// repository and is refused, and so is one of more than evalRepoBytes bytes, and one starting
// with ':', which the stored rows keep the day rows of what a repository attributes and of what
// reaches a project only through its default repository under (evals.OwnerKey,
// legionfacts.DefaultRepo): no repository is called that, and a read names repositories alone. A
// query naming more than evalRepoMax repositories is refused, so the list stays a small part of
// each statement of the read that sends it.
func parseEvalRepos(query url.Values) ([]string, error) {
	named := query["repo"]
	if slices.Contains(named, "") {
		return nil, errors.New("repo names a repository, and an empty repo names none")
	}
	if at := slices.IndexFunc(named, func(repo string) bool { return len(repo) > evalRepoBytes }); at >= 0 {
		return nil, fmt.Errorf("repo %q holds %d bytes, and a repository name holds at most %d", evals.BoundedField(named[at]), len(named[at]), evalRepoBytes)
	}
	if at := slices.IndexFunc(named, func(repo string) bool { return strings.HasPrefix(repo, ":") }); at >= 0 {
		return nil, fmt.Errorf("repo names a repository, and %q is no repository name", named[at])
	}
	var repos []string
	seen := make(map[string]bool, len(named))
	for _, repo := range named {
		if !seen[repo] {
			seen[repo] = true
			repos = append(repos, repo)
		}
	}
	if len(repos) > evalRepoMax {
		return nil, fmt.Errorf("repo names %d repositories, and a read takes at most %d", len(repos), evalRepoMax)
	}
	return repos, nil
}

// evalNotFound is the 404 EVAL_NOT_FOUND of a slug no eval of project holds.
func evalNotFound(project, slug string) error {
	return errorf(apicode.EvalNotFound, "project %s holds no eval %q", project, slug)
}
