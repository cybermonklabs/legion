package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
)

var updateEntry = flag.String("update-entry", "", "write again the fixture of the entry of this id, as -update writes the fixture of an entry that has none")

var entryRequests = flag.String("entry-requests", "", "a file of what each entry, by id, changes of the requests, which -update and -update-entry write in place of what the request types read")

func rewritingFixtures() bool {
	return *updateGolden || *updateEntry != ""
}

type entryFixture struct {
	Answers        []answerChange       `json:"answers"`
	Routes         []routeChange        `json:"routes"`
	AnswerRows     []entryAnswerRow     `json:"answerRows"`
	EnumeratedRows []entryEnumeratedRow `json:"enumeratedRows"`
}

type answerChange struct {
	Answer         AnswerID            `json:"answer"`
	Change         string              `json:"change,omitempty"`
	NoBody         *bool               `json:"noBody,omitempty"`
	AddKeyPaths    []string            `json:"addKeyPaths,omitempty"`
	RemoveKeyPaths []string            `json:"removeKeyPaths,omitempty"`
	AddValues      map[string][]string `json:"addValues,omitempty"`
	RemoveValues   map[string][]string `json:"removeValues,omitempty"`
}

type routeChange struct {
	Route            string   `json:"route"`
	Change           string   `json:"change,omitempty"`
	AddFieldPaths    []string `json:"addFieldPaths,omitempty"`
	RemoveFieldPaths []string `json:"removeFieldPaths,omitempty"`
}

type entryAnswerRow struct {
	ID            AnswerID            `json:"id"`
	Routes        []string            `json:"routes"`
	NoBody        bool                `json:"noBody"`
	TypedSettings []entryTypedSetting `json:"typedSettings,omitempty"`
}

type entryTypedSetting struct {
	Key   string `json:"key"`
	Until bool   `json:"until,omitempty"`
}

type entryEnumeratedRow struct {
	Answer  AnswerID `json:"answer"`
	KeyPath string   `json:"keyPath"`
	Values  []string `json:"values"`
	Open    bool     `json:"open,omitempty"`
}

const (
	changeAdd    = "add"
	changeRemove = "remove"
)

type contractRecords struct {
	Contract         int               `json:"contract"`
	Records          []contractShape   `json:"records"`
	Requests         []requestShape    `json:"requests"`
	Answers          []Answer          `json:"answers"`
	EnumeratedFields []EnumeratedField `json:"enumeratedFields"`
}

type numberedFixture struct {
	name    string
	number  int
	fixture entryFixture
}

type answerRecord struct {
	noBody   bool
	keyPaths map[string]bool
	domains  map[string]map[string]bool
}

func composeEntries(base contractRecords, entries []numberedFixture) ([]contractRecords, error) {
	answers := make(map[AnswerID]answerRecord, len(base.Records))
	for _, record := range base.Records {
		domains := make(map[string]map[string]bool, len(record.Domains))
		for path, values := range record.Domains {
			domains[path] = setOf(values)
		}
		answers[record.Answer] = answerRecord{noBody: record.NoBody, keyPaths: setOf(record.KeyPaths), domains: domains}
	}
	routes := make(map[string]map[string]bool, len(base.Requests))
	for _, request := range base.Requests {
		routes[request.Route] = setOf(request.FieldPaths)
	}
	answerRows := cloneAnswers(base.Answers)
	enumeratedRows := cloneEnumeratedFields(base.EnumeratedFields)
	composed := make([]contractRecords, 0, len(entries))
	for _, entry := range entries {
		refused := func(format string, args ...any) error {
			return fmt.Errorf("entry %s (contract %d) %s. A fixture applies over the entries before it in the build's order, stamped or by id: an entry that changes what another added comes after it in both orders, so give it a later id (scripts/daemon-contract-entry.sh) and write its fixture again (go test ./internal/api -update-entry=<id>)",
				entry.name, entry.number, fmt.Sprintf(format, args...))
		}
		if err := applyAnswerChanges(closeWaitAnswerChanges(entry, answers), answers, refused); err != nil {
			return nil, err
		}
		if err := applyRouteChanges(entry.fixture.Routes, routes, refused); err != nil {
			return nil, err
		}
		var err error
		if answerRows, err = withAnswerRows(entry, answerRows, refused); err != nil {
			return nil, err
		}
		if enumeratedRows, err = withEnumeratedRows(entry, enumeratedRows, refused); err != nil {
			return nil, err
		}
		at := contractRecords{
			Contract:         entry.number,
			Records:          make([]contractShape, 0, len(answers)),
			Requests:         make([]requestShape, 0, len(routes)),
			Answers:          cloneAnswers(answerRows),
			EnumeratedFields: cloneEnumeratedFields(enumeratedRows),
		}
		for _, answer := range slices.Sorted(maps.Keys(answers)) {
			record := answers[answer]
			domains := make(map[string][]string, len(record.domains))
			for path, values := range record.domains {
				domains[path] = slices.Sorted(maps.Keys(values))
			}
			at.Records = append(at.Records, contractShape{Contract: entry.number, Answer: answer, NoBody: record.noBody,
				KeyPaths: slices.Sorted(maps.Keys(record.keyPaths)), Domains: domains})
		}
		for _, route := range slices.Sorted(maps.Keys(routes)) {
			at.Requests = append(at.Requests, requestShape{Contract: entry.number, Route: route,
				FieldPaths: slices.Sorted(maps.Keys(routes[route]))})
		}
		composed = append(composed, at)
	}
	return composed, nil
}

const closeWaitInFlightEntry = "20261227122158_close-wait-in-flight-heads"
const closeWaitLegacyRemovalEntry = "20261225164057_state-pull-request-fields-removed"

func closeWaitPath(answer AnswerID) string {
	switch answer {
	case AnswerIssueRecord:
		return "closeWait"
	case AnswerState:
		return "issues.*.closeWait"
	default:
		return ""
	}
}

func closeWaitAnswerChanges(entry numberedFixture, answers map[AnswerID]answerRecord) []answerChange {
	changes := entry.fixture.Answers
	if entry.name != closeWaitInFlightEntry && entry.name != closeWaitLegacyRemovalEntry {
		return changes
	}
	changes = slices.Clone(changes)
	for i := range changes {
		change := &changes[i]
		path := closeWaitPath(change.Answer)
		if path == "" {
			continue
		}
		keys := answers[change.Answer].keyPaths
		isContainer := func(key string) bool { return key == path }
		switch {
		case entry.name == closeWaitInFlightEntry && keys[path]:
			change.AddKeyPaths = slices.DeleteFunc(slices.Clone(change.AddKeyPaths), isContainer)
		case entry.name == closeWaitLegacyRemovalEntry && keys[path+".inFlight"]:
			change.RemoveKeyPaths = slices.DeleteFunc(slices.Clone(change.RemoveKeyPaths), isContainer)
		}
	}
	return changes
}

func setOf(list []string) map[string]bool {
	set := make(map[string]bool, len(list))
	for _, item := range list {
		set[item] = true
	}
	return set
}

func repeatedIn(list []string) (string, bool) {
	seen := make(map[string]bool, len(list))
	for _, item := range list {
		if seen[item] {
			return item, true
		}
		seen[item] = true
	}
	return "", false
}

func applyAnswerChanges(changes []answerChange, answers map[AnswerID]answerRecord, refused func(string, ...any) error) error {
	named := make([]string, len(changes))
	for i, change := range changes {
		named[i] = string(change.Answer)
	}
	if answer, twice := repeatedIn(named); twice {
		return refused("names the %s answer twice", answer)
	}
	for _, change := range changes {
		before, held := answers[change.Answer]
		if path, twice := repeatedIn(slices.Concat(change.AddKeyPaths, change.RemoveKeyPaths)); twice {
			return refused("names `%s` of the %s answer twice", path, change.Answer)
		}
		var record answerRecord
		switch change.Change {
		case changeRemove:
			if !held {
				return refused("removes the %s answer, and the record before it holds no such answer", change.Answer)
			}
			if change.NoBody != nil || len(change.AddKeyPaths)+len(change.RemoveKeyPaths)+len(change.AddValues)+len(change.RemoveValues) > 0 {
				return refused("removes the %s answer and changes it too", change.Answer)
			}
			delete(answers, change.Answer)
			continue
		case changeAdd:
			if held {
				return refused("adds the %s answer, and the record before it holds that answer already", change.Answer)
			}
			if change.NoBody == nil {
				return refused("adds the %s answer and names no noBody for it", change.Answer)
			}
			if len(change.RemoveKeyPaths)+len(change.RemoveValues) > 0 {
				return refused("adds the %s answer and removes from it too", change.Answer)
			}
			record = answerRecord{noBody: *change.NoBody, keyPaths: map[string]bool{}, domains: map[string]map[string]bool{}}
		case "":
			if !held {
				return refused("changes the %s answer, and the record before it holds no such answer", change.Answer)
			}
			if change.NoBody != nil && *change.NoBody == before.noBody {
				return refused("sets noBody of the %s answer to %t, and the record before it holds %t already", change.Answer, *change.NoBody, before.noBody)
			}
			record = answerRecord{noBody: before.noBody, keyPaths: maps.Clone(before.keyPaths), domains: make(map[string]map[string]bool, len(before.domains))}
			if change.NoBody != nil {
				record.noBody = *change.NoBody
			}
			for path, values := range before.domains {
				record.domains[path] = maps.Clone(values)
			}
		default:
			return refused("names the change %q of the %s answer, which is neither %q nor %q", change.Change, change.Answer, changeAdd, changeRemove)
		}
		for _, path := range change.AddKeyPaths {
			if before.keyPaths[path] {
				return refused("adds `%s` to the %s answer, and the record before it holds that key path already", path, change.Answer)
			}
			record.keyPaths[path] = true
		}
		for _, path := range change.RemoveKeyPaths {
			if !before.keyPaths[path] {
				return refused("removes `%s` from the %s answer, and the record before it holds no such key path", path, change.Answer)
			}
			delete(record.keyPaths, path)
		}
		for _, path := range slices.Sorted(maps.Keys(change.AddValues)) {
			values := change.AddValues[path]
			if value, twice := repeatedIn(values); twice {
				return refused("names `%s` at `%s` of the %s answer twice", value, path, change.Answer)
			}
			held := record.domains[path]
			if held == nil {
				held = map[string]bool{}
			}
			for _, value := range values {
				if before.domains[path][value] {
					return refused("adds `%s` at `%s` of the %s answer, and the record before it admits that value already", value, path, change.Answer)
				}
				held[value] = true
			}
			record.domains[path] = held
		}
		for _, path := range slices.Sorted(maps.Keys(change.RemoveValues)) {
			for _, value := range change.RemoveValues[path] {
				if !before.domains[path][value] {
					return refused("removes `%s` at `%s` of the %s answer, and the record before it admits no such value", value, path, change.Answer)
				}
				delete(record.domains[path], value)
			}
			if len(record.domains[path]) == 0 {
				delete(record.domains, path)
			}
		}
		answers[change.Answer] = record
	}
	return nil
}

func applyRouteChanges(changes []routeChange, routes map[string]map[string]bool, refused func(string, ...any) error) error {
	named := make([]string, len(changes))
	for i, change := range changes {
		named[i] = change.Route
	}
	if route, twice := repeatedIn(named); twice {
		return refused("names %s twice", route)
	}
	for _, change := range changes {
		before, held := routes[change.Route]
		if path, twice := repeatedIn(slices.Concat(change.AddFieldPaths, change.RemoveFieldPaths)); twice {
			return refused("names `%s` of %s twice", path, change.Route)
		}
		switch change.Change {
		case changeRemove:
			if !held {
				return refused("removes %s, and the record before it holds no such route", change.Route)
			}
			if len(change.AddFieldPaths)+len(change.RemoveFieldPaths) > 0 {
				return refused("removes %s and changes it too", change.Route)
			}
			delete(routes, change.Route)
			continue
		case changeAdd:
			if held {
				return refused("adds %s, and the record before it holds that route already", change.Route)
			}
			if len(change.RemoveFieldPaths) > 0 {
				return refused("adds %s and removes from it too", change.Route)
			}
		case "":
			if !held {
				return refused("changes %s, and the record before it holds no such route", change.Route)
			}
		default:
			return refused("names the change %q of %s, which is neither %q nor %q", change.Change, change.Route, changeAdd, changeRemove)
		}
		fieldPaths := maps.Clone(before)
		if fieldPaths == nil {
			fieldPaths = map[string]bool{}
		}
		for _, path := range change.AddFieldPaths {
			if before[path] {
				return refused("adds `%s` to %s, and the record before it holds that field path already", path, change.Route)
			}
			fieldPaths[path] = true
		}
		for _, path := range change.RemoveFieldPaths {
			if !before[path] {
				return refused("removes `%s` from %s, and the record before it holds no such field path", path, change.Route)
			}
			delete(fieldPaths, path)
		}
		routes[change.Route] = fieldPaths
	}
	return nil
}

func withAnswerRows(entry numberedFixture, rows []Answer, refused func(string, ...any) error) ([]Answer, error) {
	after := cloneAnswers(rows)
	named := make([]string, len(entry.fixture.AnswerRows))
	for i, row := range entry.fixture.AnswerRows {
		named[i] = string(row.ID)
	}
	if id, twice := repeatedIn(named); twice {
		return nil, refused("adds two rows of the %s answer to answers.json", id)
	}
	for _, added := range entry.fixture.AnswerRows {
		var typed []TypedSetting
		var ended []string
		for _, setting := range added.TypedSettings {
			if setting.Until {
				ended = append(ended, setting.Key)
				continue
			}
			typed = append(typed, TypedSetting{Key: setting.Key, Since: entry.number})
		}
		at := slices.IndexFunc(after, func(row Answer) bool { return row.ID == added.ID })
		if at < 0 {
			if len(ended) > 0 {
				return nil, refused("ends `settings.%s` on the %s row of answers.json, and no row before it names that answer", ended[0], added.ID)
			}
			row := Answer{ID: added.ID, Routes: slices.Clone(added.Routes), Since: entry.number, NoBody: added.NoBody}
			if len(typed) > 0 {
				row.TypedSettings = typed
			}
			after = append(after, row)
			continue
		}
		before := after[at]
		if added.NoBody != before.NoBody {
			return nil, refused("adds to the %s row of answers.json with noBody %t, and that row holds %t", added.ID, added.NoBody, before.NoBody)
		}
		for _, route := range added.Routes {
			if slices.Contains(before.Routes, route) {
				return nil, refused("adds %s to the %s row of answers.json, and that row holds it already", route, added.ID)
			}
		}
		for _, setting := range typed {
			if slices.ContainsFunc(before.TypedSettings, func(held TypedSetting) bool { return held.Key == setting.Key && held.Until == 0 }) {
				return nil, refused("types `settings.%s` on the %s row of answers.json, and that row types it already", setting.Key, added.ID)
			}
		}
		settings := before.TypedSettings
		for _, key := range ended {
			held := slices.IndexFunc(settings, func(setting TypedSetting) bool { return setting.Key == key && setting.Until == 0 })
			if held < 0 {
				return nil, refused("ends `settings.%s` on the %s row of answers.json, and that row holds no typing of it with no end", key, added.ID)
			}
			settings[held].Until = entry.number - 1
		}
		after[at].Routes = append(before.Routes, added.Routes...)
		after[at].TypedSettings = append(settings, typed...)
	}
	return after, nil
}

func withEnumeratedRows(entry numberedFixture, rows []EnumeratedField, refused func(string, ...any) error) ([]EnumeratedField, error) {
	after := cloneEnumeratedFields(rows)
	named := make([]string, len(entry.fixture.EnumeratedRows))
	for i, row := range entry.fixture.EnumeratedRows {
		named[i] = string(row.Answer) + " " + row.KeyPath
	}
	if field, twice := repeatedIn(named); twice {
		return nil, refused("adds two rows of %s to enumerated-fields.json", field)
	}
	for _, added := range entry.fixture.EnumeratedRows {
		at := slices.IndexFunc(after, func(row EnumeratedField) bool { return row.Answer == added.Answer && row.KeyPath == added.KeyPath })
		row := EnumeratedField{Answer: added.Answer, KeyPath: added.KeyPath}
		if at >= 0 {
			row = after[at]
		}
		if added.Open {
			if at < 0 {
				return nil, refused("opens `%s` of the %s answer in enumerated-fields.json, "+
					"and the rows before it hold no such row", added.KeyPath, added.Answer)
			}
			if row.OpenFrom != 0 {
				return nil, refused("opens `%s` of the %s answer in enumerated-fields.json, "+
					"and that row is open from %d already", added.KeyPath, added.Answer, row.OpenFrom)
			}
			row.OpenFrom = entry.number
		}
		for _, value := range added.Values {
			if slices.ContainsFunc(row.Values, func(held EnumeratedValue) bool { return held.Value == value }) {
				return nil, refused("adds `%s` to `%s` of the %s answer in enumerated-fields.json, and that row holds it already", value, added.KeyPath, added.Answer)
			}
			row.Values = append(row.Values, EnumeratedValue{Value: value, Since: entry.number})
		}
		slices.SortFunc(row.Values, func(a, b EnumeratedValue) int { return strings.Compare(a.Value, b.Value) })
		if at >= 0 {
			after[at] = row
		} else {
			after = append(after, row)
		}
	}
	return after, nil
}

func cloneAnswers(answers []Answer) []Answer {
	cloned := make([]Answer, len(answers))
	for i, answer := range answers {
		answer.Routes = slices.Clone(answer.Routes)
		answer.TypedSettings = slices.Clone(answer.TypedSettings)
		cloned[i] = answer
	}
	return cloned
}

func cloneEnumeratedFields(fields []EnumeratedField) []EnumeratedField {
	cloned := make([]EnumeratedField, len(fields))
	for i, field := range fields {
		field.Values = slices.Clone(field.Values)
		cloned[i] = field
	}
	return cloned
}

func entryFixtureOf(before, at contractRecords) (entryFixture, error) {
	fixture := entryFixture{Answers: []answerChange{}, Routes: []routeChange{}, AnswerRows: []entryAnswerRow{}, EnumeratedRows: []entryEnumeratedRow{}}
	beforeAnswers, atAnswers := map[AnswerID]contractShape{}, map[AnswerID]contractShape{}
	for _, record := range before.Records {
		beforeAnswers[record.Answer] = record
	}
	for _, record := range at.Records {
		atAnswers[record.Answer] = record
	}
	for _, answer := range keysOfEither(beforeAnswers, atAnswers) {
		was, held := beforeAnswers[answer]
		is, served := atAnswers[answer]
		change := answerChange{Answer: answer}
		switch {
		case !served:
			change.Change = changeRemove
			fixture.Answers = append(fixture.Answers, change)
			continue
		case !held:
			change.Change = changeAdd
			change.NoBody = &is.NoBody
		case was.NoBody != is.NoBody:
			change.NoBody = &is.NoBody
		}
		change.AddKeyPaths, change.RemoveKeyPaths = setDifferences(was.KeyPaths, is.KeyPaths)
		for _, path := range keysOfEither(was.Domains, is.Domains) {
			added, removed := setDifferences(was.Domains[path], is.Domains[path])
			if len(added) > 0 {
				if change.AddValues == nil {
					change.AddValues = map[string][]string{}
				}
				change.AddValues[path] = added
			}
			if len(removed) > 0 {
				if change.RemoveValues == nil {
					change.RemoveValues = map[string][]string{}
				}
				change.RemoveValues[path] = removed
			}
		}
		if change.Change != "" || change.NoBody != nil || change.AddKeyPaths != nil || change.RemoveKeyPaths != nil ||
			change.AddValues != nil || change.RemoveValues != nil {
			fixture.Answers = append(fixture.Answers, change)
		}
	}
	beforeRoutes, atRoutes := map[string][]string{}, map[string][]string{}
	for _, request := range before.Requests {
		beforeRoutes[request.Route] = request.FieldPaths
	}
	for _, request := range at.Requests {
		atRoutes[request.Route] = request.FieldPaths
	}
	for _, route := range keysOfEither(beforeRoutes, atRoutes) {
		was, held := beforeRoutes[route]
		is, served := atRoutes[route]
		change := routeChange{Route: route}
		switch {
		case !served:
			change.Change = changeRemove
			fixture.Routes = append(fixture.Routes, change)
			continue
		case !held:
			change.Change = changeAdd
		}
		change.AddFieldPaths, change.RemoveFieldPaths = setDifferences(was, is)
		if change.Change != "" || change.AddFieldPaths != nil || change.RemoveFieldPaths != nil {
			fixture.Routes = append(fixture.Routes, change)
		}
	}
	rows, err := answerRowsOf(before.Answers, at.Answers, at.Contract)
	if err != nil {
		return entryFixture{}, err
	}
	fixture.AnswerRows = rows
	fields, err := enumeratedRowsOf(before.EnumeratedFields, at.EnumeratedFields, at.Contract)
	if err != nil {
		return entryFixture{}, err
	}
	fixture.EnumeratedRows = fields
	return fixture, nil
}

func keysOfEither[K cmp.Ordered, V any](a, b map[K]V) []K {
	keys := slices.Collect(maps.Keys(a))
	for key := range b {
		if _, held := a[key]; !held {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func setDifferences(was, is []string) (added, removed []string) {
	for _, item := range is {
		if !slices.Contains(was, item) {
			added = append(added, item)
		}
	}
	for _, item := range was {
		if !slices.Contains(is, item) {
			removed = append(removed, item)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

func answerRowsOf(before, at []Answer, number int) ([]entryAnswerRow, error) {
	rows := []entryAnswerRow{}
	for _, was := range before {
		if !slices.ContainsFunc(at, func(row Answer) bool { return row.ID == was.ID }) {
			return nil, fmt.Errorf("the entry at %d removes the %s row of answers.json, which an entry fixture cannot write: an entry adds rows", number, was.ID)
		}
	}
	for _, is := range at {
		position := slices.IndexFunc(before, func(row Answer) bool { return row.ID == is.ID })
		var was Answer
		if position < 0 {
			if is.Since != number {
				return nil, fmt.Errorf("the %s row of answers.json arrives at %d and the entry that adds it is %d: a row an entry adds arrives at the entry", is.ID, is.Since, number)
			}
			was = Answer{ID: is.ID, NoBody: is.NoBody}
		} else {
			was = before[position]
		}
		if was.Since != 0 && (was.Since != is.Since || was.NoBody != is.NoBody || !slices.Equal(was.Routes, is.Routes[:min(len(was.Routes), len(is.Routes))])) {
			return nil, fmt.Errorf("the entry at %d edits the %s row of answers.json, which an entry fixture cannot write: an entry adds routes and typed settings to a row and edits none it holds", number, is.ID)
		}
		row := entryAnswerRow{ID: is.ID, Routes: slices.Clone(is.Routes[len(was.Routes):]), NoBody: is.NoBody}
		if len(is.TypedSettings) < len(was.TypedSettings) {
			return nil, fmt.Errorf("the entry at %d removes a typed setting of the %s row of answers.json, which an entry fixture cannot write: an entry adds or ends a typed setting and removes none", number, is.ID)
		}
		for place, held := range was.TypedSettings {
			now := is.TypedSettings[place]
			if now == held {
				continue
			}
			ended := held
			ended.Until = number - 1
			if held.Until != 0 || now != ended {
				return nil, fmt.Errorf("the entry at %d edits the typing of `settings.%s` on the %s row of answers.json, which an entry fixture cannot write: an entry ends a typed setting with no end below its own number and edits none otherwise", number, held.Key, is.ID)
			}
			row.TypedSettings = append(row.TypedSettings, entryTypedSetting{Key: held.Key, Until: true})
		}
		for _, setting := range is.TypedSettings[len(was.TypedSettings):] {
			if setting.Since != number || setting.Until != 0 {
				return nil, fmt.Errorf("the entry at %d types `settings.%s` on the %s row of answers.json from %d to %d, which an entry fixture cannot write: a typed setting an entry adds is typed from the entry on",
					number, setting.Key, is.ID, setting.Since, setting.Until)
			}
			row.TypedSettings = append(row.TypedSettings, entryTypedSetting{Key: setting.Key})
		}
		if was.Since == 0 || len(row.Routes) > 0 || len(row.TypedSettings) > 0 {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func enumeratedRowsOf(before, at []EnumeratedField, number int) ([]entryEnumeratedRow, error) {
	rows := []entryEnumeratedRow{}
	for _, was := range before {
		if !slices.ContainsFunc(at, func(row EnumeratedField) bool { return row.Answer == was.Answer && row.KeyPath == was.KeyPath }) {
			return nil, fmt.Errorf("the entry at %d removes the row of `%s` of the %s answer from enumerated-fields.json, which an entry fixture cannot write: an entry adds rows", number, was.KeyPath, was.Answer)
		}
	}
	for _, is := range at {
		var was EnumeratedField
		if position := slices.IndexFunc(before, func(row EnumeratedField) bool { return row.Answer == is.Answer && row.KeyPath == is.KeyPath }); position >= 0 {
			was = before[position]
		}
		row := entryEnumeratedRow{Answer: is.Answer, KeyPath: is.KeyPath, Values: []string{}}
		for _, value := range was.Values {
			if !slices.Contains(is.Values, value) {
				return nil, fmt.Errorf("the entry at %d removes or moves `%s` of `%s` of the %s answer in enumerated-fields.json, which an entry fixture cannot write: an entry adds values", number, value.Value, is.KeyPath, is.Answer)
			}
		}
		for _, value := range is.Values {
			if slices.Contains(was.Values, value) {
				continue
			}
			if value.Since != number {
				return nil, fmt.Errorf("`%s` of `%s` of the %s answer arrives at %d and the entry that adds it is %d: a value an entry adds arrives at the entry", value.Value, is.KeyPath, is.Answer, value.Since, number)
			}
			row.Values = append(row.Values, value.Value)
		}
		switch {
		case is.OpenFrom == was.OpenFrom:
		case was.OpenFrom == 0 && is.OpenFrom == number && was.KeyPath != "":
			row.Open = true
		default:
			return nil, fmt.Errorf("`%s` of the %s answer is open from %d before the entry at %d "+
				"and from %d at it, which an entry fixture cannot write: an entry opens a row a row "+
				"before it declares, at its own number", is.KeyPath, is.Answer, was.OpenFrom, number,
				is.OpenFrom)
		}
		if len(row.Values) > 0 || row.Open {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

var packageEntryFixtures = apifixture.Path("contracts")

func entryFixturePath(dir string, entry NumberedEntry) string {
	return filepath.Join(dir, fmt.Sprintf("%d_%s.json", entry.ID, entry.Slug))
}

func readEntryFixture(t *testing.T, path string) (entryFixture, []byte, bool) {
	t.Helper()
	encoded, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return entryFixture{}, nil, false
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var fixture entryFixture
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("%s is no entry fixture: %v", path, err)
	}
	return fixture, encoded, true
}

func encodedEntryFixture(t *testing.T, fixture entryFixture) []byte {
	t.Helper()
	encoded, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatalf("marshal an entry fixture: %v", err)
	}
	return append(encoded, '\n')
}

func lastNumberedRecords(t *testing.T) contractRecords {
	t.Helper()
	shapes, written := readContractShapes(t)
	if !written {
		t.Fatal(frozenRecordsMissing())
	}
	requests, written := readRequestShapes(t)
	if !written {
		t.Fatalf("%s is not written", requestShapesFixture)
	}
	base := contractRecords{Contract: LastNumberedContract, Answers: cloneAnswers(frozenAnswers), EnumeratedFields: cloneEnumeratedFields(enumeratedFields())}
	for _, record := range shapes {
		if record.Contract == LastNumberedContract {
			base.Records = append(base.Records, record)
		}
	}
	for _, record := range requests {
		if record.Contract == LastNumberedContract {
			base.Requests = append(base.Requests, record)
		}
	}
	if len(base.Records) == 0 || len(base.Requests) == 0 {
		t.Fatalf("%s or %s holds no record of L (%d), which every entry's record is composed over", contractShapesFixture, requestShapesFixture, LastNumberedContract)
	}
	return base
}

func composedBuild(t *testing.T, dir string) ([]contractRecords, error) {
	t.Helper()
	entries := NumberedEntries()
	numbered := make([]numberedFixture, len(entries))
	for i, entry := range entries {
		path := entryFixturePath(dir, entry)
		fixture, _, present := readEntryFixture(t, path)
		if !present {
			return nil, fmt.Errorf("entry %d_%s has no fixture %s: run `go test ./internal/api -update`, which writes it", entry.ID, entry.Slug, path)
		}
		numbered[i] = numberedFixture{name: fmt.Sprintf("%d_%s", entry.ID, entry.Slug), number: entry.Number, fixture: fixture}
	}
	return composeEntries(lastNumberedRecords(t), numbered)
}

func buildRecords(t *testing.T) []contractRecords {
	t.Helper()
	composed, err := composedBuild(t, packageEntryFixtures)
	if err != nil {
		t.Fatal(err)
	}
	return composed
}

func shapeRecordsOfBuild(t *testing.T) []contractShape {
	t.Helper()
	frozen, written := readContractShapes(t)
	if !written {
		t.Fatal(frozenRecordsMissing())
	}
	records := slices.Clone(frozen)
	for _, contract := range buildRecords(t) {
		records = append(records, contract.Records...)
	}
	return records
}

func requestRecordsOfBuild(t *testing.T) []requestShape {
	t.Helper()
	frozen, written := readRequestShapes(t)
	if !written {
		t.Fatalf("%s is missing: it holds the frozen records of the numbered entries, which no flag writes", requestShapesFixture)
	}
	records := slices.Clone(frozen)
	for _, contract := range buildRecords(t) {
		records = append(records, contract.Requests...)
	}
	return records
}

func servedRecordsAt(contract int, served map[shapeKey]answerShape, walked map[string][]string, answers []Answer, fields []EnumeratedField) contractRecords {
	at := contractRecords{Contract: contract, Records: []contractShape{}, Answers: answers, EnumeratedFields: fields,
		Requests: requestShapesAt(walked, AcceptedByName(), contract)}
	for _, record := range shapeRecords(served, EnumeratedFields()) {
		if record.Contract == contract {
			at.Records = append(at.Records, record)
		}
	}
	return at
}

//nolint:paralleltest // -update and -update-entry write fixtures that other tests read.
func TestEntryFixtures(t *testing.T) {
	entries := NumberedEntries()
	if !rewritingFixtures() {
		composed := buildRecords(t)
		for _, entry := range entries {
			path := entryFixturePath(packageEntryFixtures, entry)
			fixture, encoded, _ := readEntryFixture(t, path)
			if want := encodedEntryFixture(t, fixture); !bytes.Equal(encoded, want) {
				t.Errorf("%s is not in the form `-update` writes it (sorted, indented by two spaces):\n got: %s\nwant: %s", path, encoded, want)
			}
		}
		if len(composed) == 0 {
			return
		}
		newest := composed[len(composed)-1]
		if got, want := jsonOf(t, newest.Answers), jsonOf(t, Answers()); got != want {
			t.Errorf("answers.json and the entry fixtures' answerRows compose\n%s\nand this build's Answers() is\n%s\nrun `go test ./internal/api -update-entry=<id>` for the entry whose rows moved", got, want)
		}
		if got, want := jsonOf(t, sortedFields(newest.EnumeratedFields)), jsonOf(t, sortedFields(EnumeratedFields())); got != want {
			t.Errorf("enumerated-fields.json and the entry fixtures' enumeratedRows compose\n%s\nand this build's EnumeratedFields() is\n%s\nrun `go test ./internal/api -update-entry=<id>` for the entry whose rows moved", got, want)
		}
		return
	}
	writes := entryFixtureWrites(*updateGolden, *updateEntry)
	if *updateEntry != "" && !slices.ContainsFunc(entries, func(entry NumberedEntry) bool { return strconv.Itoa(entry.ID) == *updateEntry }) {
		t.Fatalf("-update-entry=%s names no entry this package registers", *updateEntry)
	}
	if !slices.ContainsFunc(entries, func(entry NumberedEntry) bool {
		_, _, present := readEntryFixture(t, entryFixturePath(packageEntryFixtures, entry))
		return writes(entry, present)
	}) {
		return
	}
	served := servedShapes(t)
	walked := walkedRequests(t)
	requests := requestsOfEntries(t, entries)
	if err := writeEntryFixtures(t, packageEntryFixtures, packageEntryFixtures, entries, registeredEntries, lastNumberedRecords(t), served, walked, requests, writes); err != nil {
		t.Fatal(err)
	}
}

func entryFixtureWrites(all bool, id string) func(NumberedEntry, bool) bool {
	return func(entry NumberedEntry, present bool) bool {
		return (all && !present) || strconv.Itoa(entry.ID) == id
	}
}

func historicalCloseWaitChanges(name string, changes []answerChange, later []entryFixture) []answerChange {
	retired := map[AnswerID]bool{}
	removed := map[answerKeyPath]bool{}
	for _, fixture := range later {
		for _, change := range fixture.Answers {
			if change.Change == changeRemove {
				retired[change.Answer] = true
			}
			for _, path := range change.RemoveKeyPaths {
				removed[answerKeyPath{answer: change.Answer, path: path}] = true
			}
		}
	}
	kept := changes[:0]
	for _, change := range changes {
		if change.Change == changeRemove && retired[change.Answer] {
			continue
		}
		change.RemoveKeyPaths = slices.DeleteFunc(change.RemoveKeyPaths, func(path string) bool {
			return removed[answerKeyPath{answer: change.Answer, path: path}]
		})
		if path := closeWaitPath(change.Answer); path != "" {
			if name == closeWaitInFlightEntry {
				change.AddKeyPaths = sortedWithPath(change.AddKeyPaths, path)
			} else {
				change.RemoveKeyPaths = sortedWithPath(change.RemoveKeyPaths, path)
			}
		}
		if change.Change != "" || change.NoBody != nil || len(change.AddKeyPaths) != 0 || len(change.RemoveKeyPaths) != 0 ||
			len(change.AddValues) != 0 || len(change.RemoveValues) != 0 {
			kept = append(kept, change)
		}
	}
	return kept
}

func sortedWithPath(paths []string, path string) []string {
	if !slices.Contains(paths, path) {
		paths = append(paths, path)
		slices.Sort(paths)
	}
	return paths
}

func writeEntryFixtures(t *testing.T, from, into string, entries []NumberedEntry, registered []contractEntry, base contractRecords,
	served map[shapeKey]answerShape, walked map[string][]string, requests map[int][]routeChange, writes func(NumberedEntry, bool) bool) error {
	t.Helper()
	byID := map[int]contractEntry{}
	for _, entry := range registered {
		byID[entry.id] = entry
	}
	before := base
	var ahead []contractEntry
	var ids []int
	var pending []struct {
		path string
		data []byte
	}
	fixtures, committed := make([]entryFixture, len(entries)), make([]bool, len(entries))
	for i, entry := range entries {
		path := entryFixturePath(from, entry)
		fixtures[i], _, committed[i] = readEntryFixture(t, path)
		if !committed[i] && !writes(entry, false) {
			return fmt.Errorf("entry %d_%s has no fixture %s, and -update-entry writes one entry after it: run `go test ./internal/api -update` first", entry.ID, entry.Slug, path)
		}
	}
	for i, entry := range entries {
		name := fmt.Sprintf("%d_%s", entry.ID, entry.Slug)
		path := entryFixturePath(from, entry)
		ahead, ids = append(ahead, byID[entry.ID]), append(ids, entry.ID)
		fixture, present := fixtures[i], committed[i]
		if writes(entry, present) {
			upTo, err := buildContractRegistry(ahead, stampOf(ids...))
			if err != nil {
				return fmt.Errorf("build the registry of the entries up to %s: %v", name, err)
			}
			missing, kept := slices.Index(committed[i+1:], false), slices.Index(committed[i+1:], true)
			switch {
			case missing >= 0 && present:
				return fmt.Errorf("entry %s has a committed fixture, and %s after it has none, so what that entry removes would be written into %s: write the missing fixtures first with `go test ./internal/api -update`, then write this entry again with -update-entry=%d",
					name, entryFixturePath(from, entries[i+1+missing]), name, entry.ID)
			case missing >= 0 && kept >= 0:
				return fmt.Errorf("entry %s comes before %s, which has no fixture, and %s, which has one. An entry is written from the committed fixtures after it when every entry after it has one, and from what this build serves when none has: this build cannot tell what an entry without a fixture removes from what the entries before it remove. Restore the committed fixture of every entry that had one, or give each new entry an id after every entry with a fixture (scripts/daemon-contract-entry.sh)",
					name, entryFixturePath(from, entries[i+1+missing]), entryFixturePath(from, entries[i+1+kept]))
			}
			at := servedRecordsAt(entry.Number, served, walked, upTo.answers, upTo.enumeratedFields)
			at.Records, err = heldUntilRemovedAhead(before.Records, at.Records,
				numberedFixture{name: name, number: entry.Number, fixture: fixture}, present, fixtures[i+1:])
			if err != nil {
				return err
			}
			changes, given := requests[entry.ID]
			switch {
			case given:
				at.Requests = requestsWith(before.Requests, changes, entry.Number)
			case i == len(entries)-1:
			case present:
				at.Requests = requestsWith(before.Requests, fixture.Routes, entry.Number)
			default:
				return fmt.Errorf("entry %s is not last in the build's order, and the request types read the fields of every entry after it too, so they do not give its requests: "+
					"give its routes with `-entry-requests=<file>` (an object of each entry's routes by its id, in the form of a fixture's `routes`), or restore its committed fixture %s, whose routes are kept", name, path)
			}
			fixture, err = entryFixtureOf(before, at)
			if err != nil {
				return fmt.Errorf("entry %s: %v", name, err)
			}
			if name == closeWaitInFlightEntry || name == closeWaitLegacyRemovalEntry {
				fixture.Answers = historicalCloseWaitChanges(name, fixture.Answers, fixtures[i+1:])
			}
			pending = append(pending, struct {
				path string
				data []byte
			}{entryFixturePath(into, entry), encodedEntryFixture(t, fixture)})
		}
		composed, err := composeEntries(before, []numberedFixture{{name: name, number: entry.Number, fixture: fixture}})
		if err != nil {
			return err
		}
		before = composed[0]
	}
	for _, file := range pending {
		if err := os.MkdirAll(filepath.Dir(file.path), 0o755); err != nil {
			t.Fatalf("create the directory of entry fixtures: %v", err)
		}
		if err := os.WriteFile(file.path, file.data, 0o644); err != nil {
			t.Fatalf("write %s: %v", file.path, err)
		}
	}
	return nil
}

func heldUntilRemovedAhead(before, served []contractShape, entry numberedFixture, committed bool, ahead []entryFixture) ([]contractShape, error) {
	if len(ahead) == 0 {
		return served, nil
	}
	firstAnswerChange := map[AnswerID]string{}
	removedFirst := map[AnswerID][]string{}
	noBodyBefore := map[AnswerID]bool{}
	removedValues := map[AnswerID]map[string][]string{}
	seenPaths := map[answerKeyPath]bool{}
	type answerValue struct {
		answerKeyPath
		value string
	}
	seenValues := map[answerValue]bool{}
	for _, later := range ahead {
		for _, change := range later.Answers {
			switch {
			case firstAnswerChange[change.Answer] != "":
			case change.Change != "":
				firstAnswerChange[change.Answer] = change.Change
			default:
				if _, known := noBodyBefore[change.Answer]; !known && change.NoBody != nil {
					noBodyBefore[change.Answer] = !*change.NoBody
				}
				for _, path := range change.RemoveKeyPaths {
					if key := (answerKeyPath{answer: change.Answer, path: path}); !seenPaths[key] {
						seenPaths[key] = true
						removedFirst[change.Answer] = append(removedFirst[change.Answer], path)
					}
				}
				for _, path := range change.AddKeyPaths {
					seenPaths[answerKeyPath{answer: change.Answer, path: path}] = true
				}
				for path, values := range change.RemoveValues {
					for _, value := range values {
						key := answerValue{answerKeyPath{answer: change.Answer, path: path}, value}
						if seenValues[key] {
							continue
						}
						seenValues[key] = true
						if removedValues[change.Answer] == nil {
							removedValues[change.Answer] = map[string][]string{}
						}
						removedValues[change.Answer][path] = append(removedValues[change.Answer][path], value)
					}
				}
				for path, values := range change.AddValues {
					for _, value := range values {
						seenValues[answerValue{answerKeyPath{answer: change.Answer, path: path}, value}] = true
					}
				}
			}
		}
	}
	if !committed {
		for _, answer := range slices.Sorted(maps.Keys(firstAnswerChange)) {
			held := func(record contractShape) bool { return record.Answer == answer }
			if firstAnswerChange[answer] == changeRemove && (slices.ContainsFunc(before, held) || slices.ContainsFunc(served, held)) {
				return nil, fmt.Errorf("entry %s has no committed fixture, so what it changed of the %s answer, which a later entry retires, is not known: restore its committed fixture and write it again with -update-entry=<id>",
					entry.name, answer)
			}
		}
	}
	records := slices.DeleteFunc(slices.Clone(served), func(record contractShape) bool {
		return firstAnswerChange[record.Answer] == changeAdd
	})
	var retired contractRecords
	for _, record := range before {
		if firstAnswerChange[record.Answer] == changeRemove {
			retired.Records = append(retired.Records, record)
		}
	}
	var changes []answerChange
	for _, change := range entry.fixture.Answers {
		if firstAnswerChange[change.Answer] == changeRemove {
			changes = append(changes, change)
		}
	}
	if len(retired.Records) > 0 || len(changes) > 0 {
		entry.fixture = entryFixture{Answers: changes}
		composed, err := composeEntries(retired, []numberedFixture{entry})
		if err != nil {
			return nil, err
		}
		for _, record := range composed[0].Records {
			at := slices.IndexFunc(records, func(held contractShape) bool { return held.Answer == record.Answer })
			if at >= 0 {
				records[at] = record
			} else {
				records = append(records, record)
			}
		}
	}
	for at, record := range records {
		if noBody, known := noBodyBefore[record.Answer]; known {
			records[at].NoBody = noBody
		}
		restored := slices.DeleteFunc(slices.Clone(removedFirst[record.Answer]), func(path string) bool {
			return slices.Contains(record.KeyPaths, path)
		})
		if len(restored) > 0 {
			paths := slices.Concat(record.KeyPaths, restored)
			slices.Sort(paths)
			records[at].KeyPaths = paths
		}
		if values := removedValues[record.Answer]; len(values) > 0 {
			domains := make(map[string][]string, len(record.Domains)+len(values))
			maps.Copy(domains, record.Domains)
			for path, removed := range values {
				admitted := slices.Concat(domains[path], removed)
				slices.Sort(admitted)
				domains[path] = slices.Compact(admitted)
			}
			records[at].Domains = domains
		}
	}
	return records, nil
}

func requestsOfEntries(t *testing.T, entries []NumberedEntry) map[int][]routeChange {
	t.Helper()
	if *entryRequests == "" {
		return nil
	}
	encoded, err := os.ReadFile(*entryRequests)
	if err != nil {
		t.Fatalf("read -entry-requests: %v", err)
	}
	var requests map[int][]routeChange
	if err := json.Unmarshal(encoded, &requests); err != nil {
		t.Fatalf("-entry-requests=%s is no object of each entry's routes by its id: %v", *entryRequests, err)
	}
	for _, id := range slices.Sorted(maps.Keys(requests)) {
		if !slices.ContainsFunc(entries, func(entry NumberedEntry) bool { return entry.ID == id }) {
			t.Fatalf("-entry-requests=%s names entry %d, which this package does not register", *entryRequests, id)
		}
	}
	return requests
}

func requestsWith(before []requestShape, changes []routeChange, contract int) []requestShape {
	routes := make(map[string]map[string]bool, len(before))
	for _, request := range before {
		routes[request.Route] = setOf(request.FieldPaths)
	}
	for _, change := range changes {
		if change.Change == changeRemove {
			delete(routes, change.Route)
			continue
		}
		paths, held := routes[change.Route]
		if !held {
			paths = map[string]bool{}
			routes[change.Route] = paths
		}
		for _, path := range change.RemoveFieldPaths {
			delete(paths, path)
		}
		for _, path := range change.AddFieldPaths {
			paths[path] = true
		}
	}
	requests := make([]requestShape, 0, len(routes))
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		requests = append(requests, requestShape{Contract: contract, Route: route, FieldPaths: slices.Sorted(maps.Keys(routes[route]))})
	}
	return requests
}

func jsonOf(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal %T: %v", value, err)
	}
	return string(encoded)
}

func sortedFields(fields []EnumeratedField) []EnumeratedField {
	sorted := slices.Clone(fields)
	slices.SortFunc(sorted, func(a, b EnumeratedField) int {
		if a.Answer != b.Answer {
			return strings.Compare(string(a.Answer), string(b.Answer))
		}
		return strings.Compare(a.KeyPath, b.KeyPath)
	})
	return sorted
}

type entryTestRows struct {
	entry      int
	requests   map[string]reflect.Type
	answers    func(t *testing.T) map[AnswerID]answerFixture
	states     func(t *testing.T) []State
	carry      func(State) State
	exclusions map[answerField]string
}

var testRowsByEntry = map[int]entryTestRows{}

func registerEntryTestRows(rows entryTestRows) {
	if _, twice := testRowsByEntry[rows.entry]; twice {
		panic(fmt.Sprintf("the test rows of entry %d are registered twice", rows.entry))
	}
	testRowsByEntry[rows.entry] = rows
}

func entriesTestRows() []entryTestRows {
	var rows []entryTestRows
	for _, entry := range NumberedEntries() {
		if registered, held := testRowsByEntry[entry.ID]; held {
			rows = append(rows, registered)
		}
	}
	return rows
}
