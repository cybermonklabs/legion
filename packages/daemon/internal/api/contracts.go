package api

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// LastNumberedContract is L, the last contract numbered by hand: the greatest numbered entry of
// version.go, and the greatest number of
// `packages/contracts/fixtures/daemon-api/released-contracts.json` (TestReleasedContractsGolden).
// It never moves. Each number at or below it names the numbered entry version.go gives it, or no
// entry, for good; each number above it is a new entry's, which every build gives it again.
const LastNumberedContract = 275

var contractOrder string

const contractOrderForm = "v1:"

type contractEntry struct {
	id               int
	slug             string
	bands            []stateNarrowing
	valueStrips      []valueStrip
	standIns         []standIn
	answers          []Answer
	answerRoutes     []answerRoutes
	identityAnswers  []AnswerID
	enumeratedFields []EnumeratedField
	enumeratedValues []enumeratedValues
	openedFields     []openedField
	typedSettings    []TypedSetting
	removedRoutes    map[string]int
	acceptedByName   []AcceptedField
	endedSettings    []string
}

type answerRoutes struct {
	answer AnswerID
	routes []string
}

type enumeratedValues struct {
	answer  AnswerID
	keyPath string
	values  []EnumeratedValue
}

type openedField struct {
	answer  AnswerID
	keyPath string
}

func (e contractEntry) fileName() string {
	return fmt.Sprintf("contract_%d_%s.go", e.id, e.slug)
}

var (
	entryIDForm   = regexp.MustCompile(`^\d{14}$`)
	entrySlugForm = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

var registeredEntries []contractEntry

var registryBuilt bool

func registerEntry(entry contractEntry) {
	if registryBuilt {
		panic(fmt.Sprintf("api: %s registered its entry after the contract registry was built: an entry registers from its file's init() alone, and no package-level initializer reads a value the registry derives", entry.fileName()))
	}
	registeredEntries = append(registeredEntries, entry)
}

type contractRegistry struct {
	stamped          bool
	entries          []NumberedEntry
	numbers          map[int]int
	version          int
	supported        []int
	stateNarrowings  []stateNarrowing
	valueStrips      []valueStrip
	standIns         []standIn
	answers          []Answer
	identityAnswers  map[AnswerID]bool
	enumeratedFields []EnumeratedField
	arrivals         map[string]fieldArrivals
	typedSettings    []TypedSetting
	removedRoutes    map[string]int
	acceptedByName   []AcceptedField
}

// NumberedEntry is one entry as this build numbers it: its id, its number and its slug, one line
// of `legion version --contracts`.
type NumberedEntry struct {
	ID     int
	Number int
	Slug   string
}

func buildContractRegistry(entries []contractEntry, stamp string) (*contractRegistry, error) {
	byID := make(map[int]contractEntry, len(entries))
	for _, entry := range entries {
		if !entryIDForm.MatchString(strconv.Itoa(entry.id)) || !entrySlugForm.MatchString(entry.slug) {
			return nil, fmt.Errorf("%s is no entry's name: an entry's id is the 14 digits of the UTC second it was made and its slug lowercase words joined by hyphens, as scripts/daemon-contract-entry.sh writes them",
				entry.fileName())
		}
		if other, taken := byID[entry.id]; taken {
			return nil, fmt.Errorf("two contract entries share the id %d, %s and %s: make the later of them again with scripts/daemon-contract-entry.sh",
				entry.id, other.fileName(), entry.fileName())
		}
		byID[entry.id] = entry
	}
	order, stamped, err := entryOrder(byID, stamp)
	if err != nil {
		return nil, err
	}
	built := &contractRegistry{
		stamped:   stamped,
		entries:   make([]NumberedEntry, 0, len(order)),
		numbers:   make(map[int]int, len(order)),
		version:   LastNumberedContract + len(order),
		supported: slices.Clone(frozenContracts),
	}
	ordered := make([]contractEntry, 0, len(order))
	for rank, id := range order {
		number := LastNumberedContract + rank + 1
		built.numbers[id] = number
		built.entries = append(built.entries, NumberedEntry{ID: id, Number: number, Slug: byID[id].slug})
		built.supported = append(built.supported, number)
		ordered = append(ordered, byID[id])
	}
	if err := built.deriveTables(ordered); err != nil {
		return nil, err
	}
	return built, nil
}

func entryOrder(entries map[int]contractEntry, stamp string) ([]int, bool, error) {
	if stamp == "" {
		return slices.Sorted(maps.Keys(entries)), false, nil
	}
	listed, ofTheForm := strings.CutPrefix(stamp, contractOrderForm)
	if !ofTheForm {
		return nil, true, fmt.Errorf("the contract order stamp %q does not start %q, the one form this build reads", stamp, contractOrderForm)
	}
	var order []int
	var unregistered, twice []string
	named := map[int]bool{}
	if listed != "" {
		for _, word := range strings.Split(listed, ",") {
			if !entryIDForm.MatchString(word) {
				return nil, true, fmt.Errorf("the contract order stamp %q names %q, which is no entry id (14 digits)", stamp, word)
			}
			id, _ := strconv.Atoi(word)
			if named[id] {
				twice = append(twice, word)
				continue
			}
			named[id] = true
			if _, registered := entries[id]; !registered {
				unregistered = append(unregistered, word)
				continue
			}
			order = append(order, id)
		}
	}
	var missing []string
	for _, id := range slices.Sorted(maps.Keys(entries)) {
		if !named[id] {
			missing = append(missing, entries[id].fileName())
		}
	}
	var differences []string
	if len(unregistered) > 0 {
		differences = append(differences, "it names "+strings.Join(unregistered, ", ")+", which this build registers no entry for")
	}
	if len(twice) > 0 {
		differences = append(differences, "it names "+strings.Join(twice, ", ")+" twice")
	}
	if len(missing) > 0 {
		differences = append(differences, "it leaves out "+strings.Join(missing, ", ")+", which this build registers")
	}
	if len(differences) > 0 {
		return nil, true, fmt.Errorf("the contract order stamp does not name exactly this build's entries: %s; stamp the build with what `scripts/daemon-contract-order.sh --stamp` prints for the commit it builds",
			strings.Join(differences, "; "))
	}
	return order, true, nil
}

func (r *contractRegistry) deriveTables(ordered []contractEntry) error {
	r.stateNarrowings = slices.Clone(frozenStateNarrowings)
	r.valueStrips = frozenValueStrips()
	r.standIns = slices.Clone(frozenStandIns)
	r.answers = slices.Clone(frozenAnswers)
	r.identityAnswers = make(map[AnswerID]bool, len(frozenIdentityAnswers))
	for _, id := range frozenIdentityAnswers {
		r.identityAnswers[id] = true
	}
	fields := enumeratedFields()
	r.typedSettings = slices.Clone(frozenTypedSettings)
	r.removedRoutes = maps.Clone(frozenRemovedRoutes)
	r.acceptedByName = slices.Clone(frozenAcceptedByName)
	for _, entry := range ordered {
		r.stateNarrowings = append(r.stateNarrowings, entry.bands...)
		r.valueStrips = append(r.valueStrips, entry.valueStrips...)
		r.standIns = append(r.standIns, entry.standIns...)
		r.answers = append(r.answers, entry.answers...)
		for _, id := range entry.identityAnswers {
			r.identityAnswers[id] = true
		}
		fields = append(fields, withIssueRecordRows(entry.enumeratedFields)...)
		r.typedSettings = append(r.typedSettings, entry.typedSettings...)
		maps.Copy(r.removedRoutes, entry.removedRoutes)
		r.acceptedByName = append(r.acceptedByName, entry.acceptedByName...)
	}
	for _, entry := range ordered {
		for _, added := range entry.answerRoutes {
			at := slices.IndexFunc(r.answers, func(answer Answer) bool { return answer.ID == added.answer })
			if at < 0 {
				return fmt.Errorf("%s adds routes to the %s answer, which Answers has no row for", entry.fileName(), added.answer)
			}
			r.answers[at].Routes = append(slices.Clip(r.answers[at].Routes), added.routes...)
		}
		for _, added := range entry.enumeratedValues {
			if !withValuesAdded(fields, added) {
				return fmt.Errorf("%s adds values to `%s` of the %s answer, which EnumeratedFields has no row for", entry.fileName(), added.keyPath, added.answer)
			}
		}
		for _, opened := range entry.openedFields {
			if !eachRowAt(fields, opened.answer, opened.keyPath, func(row *EnumeratedField) { row.OpenFrom = entry.id }) {
				return fmt.Errorf("%s opens `%s` of the %s answer, which EnumeratedFields has no row for",
					entry.fileName(), opened.keyPath, opened.answer)
			}
		}
	}

	resolved := func(contract int) int {
		if number, ofAnEntry := r.numbers[contract]; ofAnEntry {
			return number
		}
		return contract
	}
	for place := range r.stateNarrowings {
		r.stateNarrowings[place].contract = resolved(r.stateNarrowings[place].contract)
	}
	for place := range r.standIns {
		r.standIns[place].contract = resolved(r.standIns[place].contract)
	}
	for place := range fields {
		values := slices.Clone(fields[place].Values)
		for at := range values {
			values[at].Since = resolved(values[at].Since)
		}
		fields[place].Values = values
		fields[place].OpenFrom = resolved(fields[place].OpenFrom)
	}
	for place := range r.typedSettings {
		r.typedSettings[place].Since = resolved(r.typedSettings[place].Since)
		r.typedSettings[place].Until = resolved(r.typedSettings[place].Until)
	}
	for _, entry := range ordered {
		for _, key := range entry.endedSettings {
			at := slices.IndexFunc(r.typedSettings, func(row TypedSetting) bool { return row.Key == key && row.Until == 0 })
			if at < 0 {
				return fmt.Errorf("%s ends the typed setting `%s`, which no row of typedSettings types with no end", entry.fileName(), key)
			}
			r.typedSettings[at].Until = r.numbers[entry.id] - 1
		}
	}
	for route, contract := range r.removedRoutes {
		r.removedRoutes[route] = resolved(contract)
	}
	for place := range r.acceptedByName {
		r.acceptedByName[place].LeftAt = resolved(r.acceptedByName[place].LeftAt)
	}
	for place := range r.answers {
		r.answers[place].Since = resolved(r.answers[place].Since)
		if r.answers[place].ID == AnswerState {
			r.answers[place].TypedSettings = r.typedSettings
		}
	}

	r.enumeratedFields = fields
	r.arrivals = map[string]fieldArrivals{}
	for _, field := range fields {
		if field.Answer == AnswerState {
			r.arrivals[field.KeyPath] = arrivalsOf(field.Values)
		}
	}
	return nil
}

func withValuesAdded(fields []EnumeratedField, added enumeratedValues) bool {
	return eachRowAt(fields, added.answer, added.keyPath, func(row *EnumeratedField) {
		values := append(slices.Clone(row.Values), added.values...)
		slices.SortFunc(values, func(a, b EnumeratedValue) int { return strings.Compare(a.Value, b.Value) })
		row.Values = values
	})
}

func eachRowAt(fields []EnumeratedField, answer AnswerID, keyPath string, change func(*EnumeratedField)) bool {
	recordPath, ofAnIssue := strings.CutPrefix(keyPath, issueKeyPath)
	ofAnIssue = ofAnIssue && answer == AnswerState
	held := false
	for place := range fields {
		atTheRow := fields[place].Answer == answer && fields[place].KeyPath == keyPath
		atTheRecord := ofAnIssue && fields[place].Answer == AnswerIssueRecord && fields[place].KeyPath == recordPath
		if !atTheRow && !atTheRecord {
			continue
		}
		held = held || atTheRow
		change(&fields[place])
	}
	return held
}

var (
	registryOnce    sync.Once
	registryError   error
	currentRegistry atomic.Pointer[contractRegistry]
)

func buildRegistry() {
	registryOnce.Do(func() {
		registryBuilt = true
		built, err := buildContractRegistry(registeredEntries, contractOrder)
		if err != nil {
			registryError = err
			return
		}
		currentRegistry.Store(built)
	})
}

func registry() *contractRegistry {
	buildRegistry()
	built := currentRegistry.Load()
	if built == nil {
		panic("api: " + registryError.Error())
	}
	return built
}

// ContractRegistryError is why this build's registry cannot be built, and nil where it can: a
// stamp that does not name exactly the entries this build registers, naming each difference, or
// two entries of one id, naming both. `legion` reads it before it runs any command, and refuses
// to run a build it is set for.
func ContractRegistryError() error {
	buildRegistry()
	return registryError
}

// DaemonAPIVersion is the contract this daemon speaks with the Legion plugin, over the surfaces
// version.go's header names: L plus the number of entries this build registers. The installed
// plugin declares the number it was built against as `legion.daemonApiVersion` in its packed
// `package.json`, and the boot gate (`internal/daemon/bootgate.go`) refuses to start unless the
// two are equal.
func DaemonAPIVersion() int { return registry().version }

func entryNumber(id int) int {
	built := registry()
	if number, ofAnEntry := built.numbers[id]; ofAnEntry {
		return number
	}
	return built.version + 1
}

// NumberedEntries is each entry of this build in the build's order, with its number.
func NumberedEntries() []NumberedEntry { return slices.Clone(registry().entries) }

// ContractOrderStamped says whether this build carries a stamp (contractOrder), which numbers its
// entries in main's merge order, rather than ranking them by id.
func ContractOrderStamped() bool { return registry().stamped }
