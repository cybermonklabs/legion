//go:build !race

// Static source guard: reading the module's source needs no race detector, and excluding -race
// keeps the race job from building every dependency's export data a second time.

package api

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	identifierGuardPkg = "api"

	identifierWarning = "api.warnOfALoneCR"
	unboundBodyActor  = "api.bearerSessionActor"
	actSessionQuery   = "api.server.actingPerson"
	actSessionBody    = "api.actSessionFromBody"
	actSessionWarning = "api.warnLoneCRActSession"
)

var loneCRRefusalHelperPattern = regexp.MustCompile(`^api\.loneCR[A-Z][A-Za-z0-9]*Refusal$`)

// loneCRRefusalHelpers is the refusal helper of each inventory row's field. The guard finds a
// field's refusal on a write path by this name, so the runtime declares each helper under it.
var loneCRRefusalHelpers = map[int]string{
	1:  "api.loneCRActorIDRefusal",
	2:  "api.loneCRActSessionRefusal",
	3:  "api.loneCRFollowerRefusal",
	4:  "api.loneCRLabelsRefusal",
	5:  "api.loneCRLabelsRefusal",
	7:  "api.loneCRExternalLinkRefusal",
	8:  "api.loneCRFixCheckRefusal",
	9:  "api.loneCRArtifactNameRefusal",
	10: "api.loneCRArtifactNameRefusal",
	11: "api.loneCRSessionGroupNameRefusal",
	12: "api.loneCRSessionGroupSessionsRefusal",
	13: "api.loneCRDeployRefusal",
	14: "api.loneCRDeliverySettingsRefusal",
	15: "api.loneCRBroadcastSessionsRefusal",
	16: "api.loneCRDismissedRefusal",
	17: "api.loneCRPinnedItemsRefusal",
	18: "api.loneCRInterruptTurnIDRefusal",
	19: "api.loneCRDesignGateArtifactRefusal",
	20: "api.loneCRProjectControllerSessionRefusal",
	21: "api.loneCRResultScreenshotsRefusal",
}

// bodyActorEntrySymbols are the shared entry points into bearerSessionActor's unbound branch.
var bodyActorEntrySymbols = map[string]bool{
	"api.server.requireActor":        true,
	"api.server.actorFrom":           true,
	"api.recordedActor":              true,
	"api.server.requestWriter":       true,
	"api.server.requireIssueDaemon":  true,
	"api.server.correctionActor":     true,
	"api.server.subscriptionRemover": true,
	"api.server.askFollowerActor":    true,
	unboundBodyActor:                 true,
}

var identifierBoundaryFunctions = map[string]bool{
	unboundBodyActor:  true,
	actSessionQuery:   true,
	actSessionBody:    true,
	actSessionWarning: true,
}

var identifierHTTPMethods = map[string]bool{
	http.MethodGet:    true,
	http.MethodHead:   true,
	http.MethodPost:   true,
	http.MethodPut:    true,
	http.MethodPatch:  true,
	http.MethodDelete: true,
}

// TestEveryRouteThatReadsAnIdentifierIsInTheInventory holds testdata/identifier-inventory.json to
// the server's mounted routes (with test hooks on, both versions) through an independent call-graph
// walk over package api. It names (a) each reached route, field or union arm missing from the
// inventory, (b) each declared entry whose route or boundary is not reached in source, and (c) each
// refuses entry whose write path does not reach its field's loneCR<Field>Refusal helper.
func TestEveryRouteThatReadsAnIdentifierIsInTheInventory(t *testing.T) {
	t.Parallel()

	inventory := readIdentifierInventory(t)
	graph := copyLockGraph(t)
	for _, symbol := range []string{unboundBodyActor, actSessionQuery, actSessionBody} {
		if graph.named[symbol] == nil {
			t.Fatalf("%s, a shared identifier boundary this guard walks to, is gone: point the guard at its replacement", symbol)
		}
	}

	mounted := identifierMountedRoutes()
	handlers := routeTableHandlers(t, graph, func(string) bool { return true })
	for name := range mounted {
		if len(handlers[name]) == 0 {
			t.Errorf("the guard cannot resolve a handler for mounted route %s", name)
		}
	}

	walk := newIdentifierWalk(graph)
	reaches := make(map[string]identifierReach, len(mounted))
	for name := range mounted {
		reaches[name] = walk.reach(handlers[name])
	}

	var sawBodyActor, sawActQuery, sawActBody, sawLabel, sawFieldSite bool
	for _, reach := range reaches {
		sawBodyActor = sawBodyActor || reach.functions[unboundBodyActor]
		sawActQuery = sawActQuery || reach.functions[actSessionQuery]
		sawActBody = sawActBody || reach.functions[actSessionBody]
		sawLabel = sawLabel || reach.readsLabel
		sawFieldSite = sawFieldSite || len(reach.sites) > 0
	}
	if !sawBodyActor || !sawActQuery || !sawActBody || !sawLabel || !sawFieldSite {
		t.Fatalf("the walk went blind (bodyActor=%t actQuery=%t actBody=%t label=%t fieldSite=%t)",
			sawBodyActor, sawActQuery, sawActBody, sawLabel, sawFieldSite)
	}

	missing := identifierMissing(inventory, mounted, reaches)
	unreached := identifierUnreached(inventory, mounted, reaches)
	unrefused := identifierUnrefused(inventory, graph, reaches)

	if len(missing) > 0 {
		t.Errorf("reached identifier route/field/branch missing from %s (%d):\n\t%s",
			identifierInventoryPath, len(missing), strings.Join(missing, "\n\t"))
	}
	if len(unreached) > 0 {
		t.Errorf("inventory entry or side list disagrees with mounted source (%d):\n\t%s",
			len(unreached), strings.Join(unreached, "\n\t"))
	}
	if len(unrefused) > 0 {
		t.Errorf("refuses entries whose write path does not reach their loneCR<Field>Refusal helper (%d):\n\t%s",
			len(unrefused), strings.Join(unrefused, "\n\t"))
	}

	t.Run("deleting a field entry fails the missing check", func(t *testing.T) {
		const targetRoute = "POST /api/v1/agents/{session_id}/interrupts"
		trimmed := inventory
		trimmed.Entries = slices.DeleteFunc(slices.Clone(inventory.Entries), func(e identifierEntry) bool {
			return e.ID == "r18-post-api-v1-agents-session-id-interrupts-turn-id"
		})
		got := identifierMissing(trimmed, mounted, reaches)
		if !slices.ContainsFunc(got, func(msg string) bool {
			return strings.Contains(msg, targetRoute) && strings.Contains(msg, "api.loneCRInterruptTurnIDRefusal")
		}) {
			t.Fatalf("expected missing failure for %s and api.loneCRInterruptTurnIDRefusal, got %v", targetRoute, got)
		}
	})

	t.Run("dropping a helper from a route fails the unrefused check", func(t *testing.T) {
		const targetRoute = "POST /api/v1/agents/{session_id}/interrupts"
		dropped := maps.Clone(reaches)
		r := dropped[targetRoute]
		r.helpers = maps.Clone(r.helpers)
		delete(r.helpers, "api.loneCRInterruptTurnIDRefusal")
		dropped[targetRoute] = r
		got := identifierUnrefused(inventory, graph, dropped)
		if !slices.ContainsFunc(got, func(msg string) bool {
			return strings.Contains(msg, "r18-post-api-v1-agents-session-id-interrupts-turn-id")
		}) {
			t.Fatalf("expected unrefused failure for r18-post-api-v1-agents-session-id-interrupts-turn-id, got %v", got)
		}
	})

	t.Run("an unmapped refusal helper fails the missing check", func(t *testing.T) {
		const targetRoute = "POST /api/v1/agents/{session_id}/interrupts"
		extra := maps.Clone(reaches)
		r := extra[targetRoute]
		r.sites = append(slices.Clone(r.sites), identifierSite{helper: "api.loneCRUnmappedRefusal", where: "test:1"})
		extra[targetRoute] = r
		got := identifierMissing(inventory, mounted, extra)
		if !slices.ContainsFunc(got, func(msg string) bool {
			return strings.Contains(msg, targetRoute) && strings.Contains(msg, "api.loneCRUnmappedRefusal")
		}) {
			t.Fatalf("expected missing failure for unmapped helper, got %v", got)
		}
	})
}

type identifierRouteFacts struct {
	route     apiRoute
	testHook  bool
	keyed     bool
	actorArms []string
	unionKind bodyKind
}

func identifierMountedRoutes() map[string]identifierRouteFacts {
	withoutHooks := map[string]bool{}
	for _, route := range (&server{}).routes() {
		withoutHooks[route.Method+" "+route.Pattern] = true
	}
	mounted := map[string]identifierRouteFacts{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		name := route.Method + " " + route.Pattern
		mounted[name] = identifierRouteFacts{
			route:     route,
			testHook:  !withoutHooks[name],
			keyed:     keyedMethod(route),
			actorArms: unionArmsCarryingActor(route),
			unionKind: route.Body.Kind,
		}
	}
	return mounted
}

func unionArmsCarryingActor(route apiRoute) []string {
	if route.Body.Kind != bodyStateUnion && route.Body.Kind != bodyKindUnion {
		return nil
	}
	var arms []string
	for _, arm := range slices.Sorted(maps.Keys(route.Body.Arms)) {
		if carriesActor(reflect.TypeOf(route.Body.Arms[arm])) {
			arms = append(arms, arm)
		}
	}
	return arms
}

var modelActorType = reflect.TypeOf(model.Actor{})

func carriesActor(request reflect.Type) bool {
	for request != nil && request.Kind() == reflect.Pointer {
		request = request.Elem()
	}
	if request == nil || request.Kind() != reflect.Struct {
		return false
	}
	for index := range request.NumField() {
		field := request.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous && name == "" {
			if carriesActor(field.Type) {
				return true
			}
			continue
		}
		if name != "actor" {
			continue
		}
		member := field.Type
		for member.Kind() == reflect.Pointer {
			member = member.Elem()
		}
		if member == modelActorType {
			return true
		}
	}
	return false
}

func identifierHelperRows() map[string][]int {
	rows := map[string][]int{}
	for row, helper := range loneCRRefusalHelpers {
		rows[helper] = append(rows[helper], row)
	}
	for helper := range rows {
		slices.Sort(rows[helper])
	}
	return rows
}

func identifierMissing(
	inventory identifierInventory,
	mounted map[string]identifierRouteFacts,
	reaches map[string]identifierReach,
) []string {
	byRoute := map[string][]identifierEntry{}
	for _, entry := range inventory.Entries {
		name := entry.Method + " " + entry.Pattern
		byRoute[name] = append(byRoute[name], entry)
	}
	notInventoriedNilActor := map[string]bool{}
	for _, item := range inventory.NotInventoried {
		if item.Field == "" {
			notInventoriedNilActor[item.Method+" "+item.Pattern] = true
		}
	}
	helperRows := identifierHelperRows()

	var missing []string
	for _, name := range slices.Sorted(maps.Keys(mounted)) {
		facts := mounted[name]
		reach := reaches[name]
		routeEntries := byRoute[name]

		if reach.functions[unboundBodyActor] && !hasRow(routeEntries, 1) {
			if !(notInventoriedNilActor[name] && reach.allOuterActorsNil()) {
				missing = append(missing, fmt.Sprintf("%s: reaches %s (body actor.id) with no row-1 inventory entry", name, unboundBodyActor))
			}
		}

		if reach.functions[actSessionQuery] {
			if facts.route.Method == http.MethodGet {
				if !hasRowField(routeEntries, 2, "?session") {
					missing = append(missing, fmt.Sprintf("%s: reaches %s (?session) with no row-2 GET entry", name, actSessionQuery))
				}
				headName := http.MethodHead + " " + facts.route.Pattern
				if !hasRowField(byRoute[headName], 2, "?session") {
					missing = append(missing, fmt.Sprintf("%s: GET mount reaches %s (?session) with no row-2 HEAD entry", headName, actSessionQuery))
				}
			} else if !hasRowField(routeEntries, 2, "?session") {
				missing = append(missing, fmt.Sprintf("%s: reaches %s (?session) with no row-2 entry", name, actSessionQuery))
			}
		}

		if reach.functions[actSessionBody] && !hasBodyActEntry(routeEntries) {
			missing = append(missing, fmt.Sprintf("%s: reaches %s (body act actor.id) with no row-2 body-actor entry", name, actSessionBody))
		}

		if reach.readsLabel {
			if !hasRow(routeEntries, 6) {
				missing = append(missing, fmt.Sprintf("%s: reads label filter with no row-6 entry", name))
			}
			if facts.route.Method == http.MethodGet {
				headName := http.MethodHead + " " + facts.route.Pattern
				if !hasRow(byRoute[headName], 6) {
					missing = append(missing, fmt.Sprintf("%s: GET mount reads label filter with no row-6 HEAD entry", headName))
				}
			}
		}

		for _, site := range reach.sortedSites() {
			if !siteCovered(site, routeEntries, helperRows) {
				missing = append(missing, fmt.Sprintf("%s: reaches %s at %s with no matching inventory entry", name, site.describe(), site.where))
			}
		}

		if len(facts.actorArms) > 0 && (reach.functions[unboundBodyActor] || reach.functions[actSessionBody]) {
			prefix := "state:"
			if facts.unionKind == bodyKindUnion {
				prefix = "kind:"
			}
			for _, arm := range facts.actorArms {
				if !hasActorArmEntry(routeEntries, prefix+arm) {
					missing = append(missing, fmt.Sprintf("%s: union arm %s%s carries an actor with no row-1 or row-2 actor entry", name, prefix, arm))
				}
			}
		}
	}
	return missing
}

func identifierUnreached(
	inventory identifierInventory,
	mounted map[string]identifierRouteFacts,
	reaches map[string]identifierReach,
) []string {
	helperRows := identifierHelperRows()
	getEntries := map[string]bool{}
	headEntries := map[string]bool{}
	seenIDs := map[string]bool{}
	seenKeys := map[string]bool{}

	var issues []string
	for _, entry := range inventory.Entries {
		if seenIDs[entry.ID] {
			issues = append(issues, fmt.Sprintf("duplicate inventory id %s", entry.ID))
		}
		seenIDs[entry.ID] = true
		key := entry.Method + " " + entry.Pattern + "|" + entry.Field + "|" + entry.Branch
		if seenKeys[key] {
			issues = append(issues, fmt.Sprintf("duplicate inventory key %s (%s)", key, entry.ID))
		}
		seenKeys[key] = true

		mountName := entry.Method + " " + entry.Pattern
		if entry.Method == http.MethodHead {
			mountName = http.MethodGet + " " + entry.Pattern
			headEntries[entry.Pattern+"|"+entry.Field+"|"+entry.Branch+"|"+strconv.Itoa(entry.Row)] = true
		} else if entry.Method == http.MethodGet {
			getEntries[entry.Pattern+"|"+entry.Field+"|"+entry.Branch+"|"+strconv.Itoa(entry.Row)] = true
		}

		facts, served := mounted[mountName]
		if !served {
			issues = append(issues, fmt.Sprintf("%s (%s %s): route is not mounted", entry.ID, entry.Method, entry.Pattern))
			continue
		}
		wantVersion := 1
		if facts.route.Version == apiV2 {
			wantVersion = 2
		}
		if entry.Version != wantVersion {
			issues = append(issues, fmt.Sprintf("%s: version=%d, mounted version is %d", entry.ID, entry.Version, wantVersion))
		}
		wantKeyed := entry.Method != http.MethodHead && facts.keyed
		if entry.Keyed != wantKeyed {
			issues = append(issues, fmt.Sprintf("%s: keyed=%t, keyedMethod=%t", entry.ID, entry.Keyed, wantKeyed))
		}
		if entry.TestHook != facts.testHook {
			issues = append(issues, fmt.Sprintf("%s: testHook=%t, mounted testHook=%t", entry.ID, entry.TestHook, facts.testHook))
		}
		if (entry.Method == http.MethodGet || entry.Method == http.MethodHead) && entry.Class != "reads" {
			issues = append(issues, fmt.Sprintf("%s: %s entry has class %q, want reads", entry.ID, entry.Method, entry.Class))
		}
		if entry.Method != http.MethodGet && entry.Method != http.MethodHead && entry.Class == "reads" {
			issues = append(issues, fmt.Sprintf("%s: %s entry has class reads", entry.ID, entry.Method))
		}

		reach := reaches[mountName]
		if !entryReachedInSource(entry, reach, helperRows) {
			issues = append(issues, fmt.Sprintf("%s (%s %s field=%s row=%d): handler does not reach this boundary in source",
				entry.ID, entry.Method, entry.Pattern, entry.Field, entry.Row))
		}
	}

	for key := range getEntries {
		if !headEntries[key] {
			issues = append(issues, fmt.Sprintf("GET entry %s has no matching HEAD entry", key))
		}
	}
	for key := range headEntries {
		if !getEntries[key] {
			issues = append(issues, fmt.Sprintf("HEAD entry %s has no matching GET entry", key))
		}
	}

	for _, reader := range inventory.UnchangedReaders {
		if !identifierHTTPMethods[reader.Method] {
			continue
		}
		mountName := reader.Method + " " + reader.Pattern
		if reader.Method == http.MethodHead {
			mountName = http.MethodGet + " " + reader.Pattern
		}
		if _, served := mounted[mountName]; !served {
			issues = append(issues, fmt.Sprintf("unchangedReaders: %s %s is not mounted", reader.Method, reader.Pattern))
			continue
		}
		reach := reaches[mountName]
		if reader.Kind == "boundary-removed" &&
			(reach.functions[actSessionQuery] || reach.functions[actSessionBody] || reach.functions[unboundBodyActor]) {
			issues = append(issues, fmt.Sprintf("unchangedReaders: %s %s is listed as boundary-removed but still reaches an actor/act-session boundary", reader.Method, reader.Pattern))
		}
	}

	for _, item := range inventory.UnconsumedInputs {
		if !identifierHTTPMethods[item.Method] {
			continue
		}
		if _, served := mounted[item.Method+" "+item.Pattern]; !served {
			issues = append(issues, fmt.Sprintf("unconsumedInputs: %s %s (%s) is not mounted", item.Method, item.Pattern, item.Branch))
		}
	}

	for _, item := range inventory.NotInventoried {
		if !identifierHTTPMethods[item.Method] {
			continue
		}
		name := item.Method + " " + item.Pattern
		if _, served := mounted[name]; !served {
			issues = append(issues, fmt.Sprintf("notInventoried: %s is not mounted", name))
			continue
		}
		if item.Field == "" && reaches[name].functions[unboundBodyActor] && !reaches[name].allOuterActorsNil() {
			issues = append(issues, fmt.Sprintf("notInventoried: %s reaches %s with a non-nil supplied actor", name, unboundBodyActor))
		}
	}

	return issues
}

func identifierUnrefused(
	inventory identifierInventory,
	graph *lockGraph,
	reaches map[string]identifierReach,
) []string {
	var unrefused []string
	for _, entry := range inventory.Entries {
		if entry.Class != "refuses" {
			continue
		}
		helper, known := loneCRRefusalHelpers[entry.Row]
		if !known {
			unrefused = append(unrefused, fmt.Sprintf("%s (%s %s row=%d): no refusal helper mapped for row", entry.ID, entry.Method, entry.Pattern, entry.Row))
			continue
		}
		mountName := entry.Method + " " + entry.Pattern
		if !reaches[mountName].helpers[helper] {
			reason := "write path does not call " + helper
			if graph.named[helper] == nil {
				reason = helper + " is not declared yet"
			}
			unrefused = append(unrefused, fmt.Sprintf("%s (%s %s field=%s branch=%s): %s",
				entry.ID, entry.Method, entry.Pattern, entry.Field, entry.Branch, reason))
		}
	}
	return unrefused
}

func entryReachedInSource(entry identifierEntry, reach identifierReach, helperRows map[string][]int) bool {
	switch entry.Row {
	case 1:
		return reach.functions[unboundBodyActor]
	case 2:
		if strings.HasSuffix(entry.Field, "actor.id") {
			return reach.functions[actSessionBody] || reach.functions[actSessionWarning]
		}
		return reach.functions[actSessionQuery]
	case 6:
		return reach.readsLabel
	default:
		for _, site := range reach.sites {
			if siteMatchesEntry(site, entry, helperRows) {
				return true
			}
		}
		return false
	}
}

func hasRow(entries []identifierEntry, row int) bool {
	for _, entry := range entries {
		if entry.Row == row {
			return true
		}
	}
	return false
}

func hasRowField(entries []identifierEntry, row int, field string) bool {
	for _, entry := range entries {
		if entry.Row == row && entry.Field == field {
			return true
		}
	}
	return false
}

func hasBodyActEntry(entries []identifierEntry) bool {
	for _, entry := range entries {
		if entry.Row == 2 && strings.HasSuffix(entry.Field, "actor.id") {
			return true
		}
	}
	return false
}

func hasActorArmEntry(entries []identifierEntry, arm string) bool {
	for _, entry := range entries {
		if (entry.Row == 1 || (entry.Row == 2 && strings.HasSuffix(entry.Field, "actor.id"))) &&
			slices.Contains(strings.Split(entry.Branch, "/"), arm) {
			return true
		}
	}
	return false
}

func normalizeInventoryField(field string) string {
	field = strings.TrimPrefix(field, "?")
	field = strings.TrimPrefix(field, "form:")
	field = strings.TrimPrefix(field, "path:")
	return strings.ReplaceAll(field, "[]", "")
}

func fieldMatches(inventoryField, siteField string) bool {
	norm := normalizeInventoryField(inventoryField)
	return norm == siteField || strings.HasSuffix(norm, "."+siteField)
}

func siteCovered(site identifierSite, entries []identifierEntry, helperRows map[string][]int) bool {
	for _, entry := range entries {
		if siteMatchesEntry(site, entry, helperRows) {
			return true
		}
	}
	return false
}

func siteMatchesEntry(site identifierSite, entry identifierEntry, helperRows map[string][]int) bool {
	if entry.Row <= 2 {
		return false
	}
	if site.helper != "" {
		return slices.Contains(helperRows[site.helper], entry.Row)
	}
	if site.field == "" {
		return true
	}
	return fieldMatches(entry.Field, site.field)
}

type identBoundKind uint8

const (
	identBoundUnknown identBoundKind = iota
	identBoundText
	identBoundLiteral
	identBoundNil
)

type boundValue struct {
	kind    identBoundKind
	text    string
	literal *ast.CompositeLit
}

func (v boundValue) key() string {
	switch v.kind {
	case identBoundText:
		return "s:" + strconv.Quote(v.text)
	case identBoundLiteral:
		return "l:" + strconv.Itoa(int(v.literal.Pos()))
	case identBoundNil:
		return "nil"
	default:
		return ""
	}
}

type identBindings map[*types.Var]boundValue

func (b identBindings) clone() identBindings {
	if len(b) == 0 {
		return nil
	}
	return maps.Clone(b)
}

func (b identBindings) key() string {
	if len(b) == 0 {
		return ""
	}
	parts := make([]string, 0, len(b))
	for variable, value := range b {
		if value.kind == identBoundUnknown {
			continue
		}
		parts = append(parts, strconv.Itoa(int(variable.Pos()))+"="+value.key())
	}
	slices.Sort(parts)
	return strings.Join(parts, ";")
}

type identifierNode struct {
	fn  *lockFunction
	env identBindings
}

type identifierSite struct {
	helper string
	field  string
	where  string
}

func (s identifierSite) describe() string {
	if s.helper != "" {
		return s.helper
	}
	if s.field == "" {
		return identifierWarning + "(<dynamic>)"
	}
	return fmt.Sprintf("%s(%q)", identifierWarning, s.field)
}

type identifierStep struct {
	next          []identifierNode
	sites         []identifierSite
	helpers       []string
	readsLabel    bool
	outerActors   int
	outerNilActor int
}

type identifierReach struct {
	functions     map[string]bool
	helpers       map[string]bool
	sites         []identifierSite
	readsLabel    bool
	outerActors   int
	outerNilActor int
}

func (r identifierReach) allOuterActorsNil() bool {
	return r.outerActors > 0 && r.outerActors == r.outerNilActor
}

func (r identifierReach) sortedSites() []identifierSite {
	seen := map[string]bool{}
	var unique []identifierSite
	for _, site := range r.sites {
		key := site.helper + "|" + site.field + "|" + site.where
		if !seen[key] {
			seen[key] = true
			unique = append(unique, site)
		}
	}
	slices.SortFunc(unique, func(a, b identifierSite) int {
		if a.where != b.where {
			return strings.Compare(a.where, b.where)
		}
		if a.helper != b.helper {
			return strings.Compare(a.helper, b.helper)
		}
		return strings.Compare(a.field, b.field)
	})
	return unique
}

type identifierWalk struct {
	graph    *lockGraph
	objects  map[*lockFunction]*types.Func
	literals map[*lockFunction]*ast.FuncLit
	params   map[*lockFunction][]*types.Var
	relevant map[*lockFunction]map[*types.Var]bool
	steps    map[string]*identifierStep
}

func newIdentifierWalk(graph *lockGraph) *identifierWalk {
	objects := make(map[*lockFunction]*types.Func, len(graph.declared))
	for object, fn := range graph.declared {
		objects[fn] = object
	}
	literals := make(map[*lockFunction]*ast.FuncLit, len(graph.literals))
	for lit, fn := range graph.literals {
		literals[fn] = lit
	}
	return &identifierWalk{
		graph:    graph,
		objects:  objects,
		literals: literals,
		params:   map[*lockFunction][]*types.Var{},
		relevant: map[*lockFunction]map[*types.Var]bool{},
		steps:    map[string]*identifierStep{},
	}
}

func (w *identifierWalk) reach(handlers []*lockFunction) identifierReach {
	reach := identifierReach{
		functions: map[string]bool{},
		helpers:   map[string]bool{},
	}
	visited := map[string]bool{}
	queue := make([]identifierNode, 0, len(handlers))
	for _, handler := range handlers {
		if handler != nil && handler.pkg == identifierGuardPkg {
			queue = append(queue, identifierNode{fn: handler})
		}
	}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current.fn == nil || current.fn.pkg != identifierGuardPkg {
			continue
		}
		key := current.fn.name + "|" + current.env.key()
		if visited[key] {
			continue
		}
		visited[key] = true
		reach.functions[current.fn.name] = true
		if loneCRRefusalHelperPattern.MatchString(current.fn.name) {
			reach.helpers[current.fn.name] = true
		}

		step := w.step(current.fn, current.env)
		reach.sites = append(reach.sites, step.sites...)
		for _, helper := range step.helpers {
			reach.helpers[helper] = true
		}
		reach.readsLabel = reach.readsLabel || step.readsLabel
		reach.outerActors += step.outerActors
		reach.outerNilActor += step.outerNilActor
		for _, next := range step.next {
			if next.fn != nil && next.fn.pkg == identifierGuardPkg {
				queue = append(queue, next)
			}
		}
	}
	return reach
}

func (w *identifierWalk) step(fn *lockFunction, env identBindings) *identifierStep {
	key := fn.name + "|" + env.key()
	if cached, ok := w.steps[key]; ok {
		return cached
	}
	step := &identifierStep{}
	w.steps[key] = step
	walker := &identifierStepWalker{
		walk:        w,
		fn:          fn,
		env:         env.clone(),
		rangeSource: map[*types.Var]*ast.CompositeLit{},
		step:        step,
		seenNext:    map[string]bool{},
	}
	walker.walkStmts(fn.body.List)
	return step
}

type identifierStepWalker struct {
	walk        *identifierWalk
	fn          *lockFunction
	env         identBindings
	rangeSource map[*types.Var]*ast.CompositeLit
	step        *identifierStep
	seenNext    map[string]bool
}

func (s *identifierStepWalker) addNext(fn *lockFunction, env identBindings) {
	if fn == nil || fn.pkg != identifierGuardPkg {
		return
	}
	key := fn.name + "|" + env.key()
	if s.seenNext[key] {
		return
	}
	s.seenNext[key] = true
	s.step.next = append(s.step.next, identifierNode{fn: fn, env: env})
}

func (s *identifierStepWalker) walkStmts(list []ast.Stmt) bool {
	for _, stmt := range list {
		if s.walkStmt(stmt) {
			return true
		}
	}
	return false
}

func (s *identifierStepWalker) walkStmt(stmt ast.Stmt) bool {
	if stmt == nil {
		return false
	}
	switch node := stmt.(type) {
	case *ast.ReturnStmt:
		for _, result := range node.Results {
			s.inspect(result)
		}
		return true
	case *ast.BlockStmt:
		return s.walkStmts(node.List)
	case *ast.IfStmt:
		if node.Init != nil {
			s.walkStmt(node.Init)
		}
		s.inspect(node.Cond)
		if verdict, known := s.truth(node.Cond); known {
			if verdict {
				return s.walkStmts(node.Body.List)
			}
			return s.walkStmt(node.Else)
		}
		// Each arm starts from the bindings before the if, so one arm's writes cannot prune the other.
		saved := s.env.clone()
		thenEnded := s.walkStmts(node.Body.List)
		afterThen := s.env
		s.env = saved.clone()
		elseEnded := s.walkStmt(node.Else)
		afterElse := s.env
		s.env = joinBindings(afterThen, thenEnded, afterElse, elseEnded)
		return thenEnded && elseEnded
	case *ast.RangeStmt:
		s.inspect(node.X)
		s.recordRange(node)
		s.forgetWrittenIn(node.Body)
		s.walkStmts(node.Body.List)
		return false
	case *ast.ForStmt:
		if node.Init != nil {
			s.walkStmt(node.Init)
		}
		s.forgetWrittenIn(node.Body)
		if node.Post != nil {
			s.forgetWrittenIn(node.Post)
		}
		s.inspect(node.Cond)
		s.walkStmts(node.Body.List)
		if node.Post != nil {
			s.walkStmt(node.Post)
		}
		return false
	case *ast.SwitchStmt:
		if node.Init != nil {
			s.walkStmt(node.Init)
		}
		s.inspect(node.Tag)
		s.walkClauses(node.Body)
		return false
	case *ast.TypeSwitchStmt:
		if node.Init != nil {
			s.walkStmt(node.Init)
		}
		s.walkStmt(node.Assign)
		s.walkClauses(node.Body)
		return false
	case *ast.SelectStmt:
		s.walkClauses(node.Body)
		return false
	case *ast.LabeledStmt:
		return s.walkStmt(node.Stmt)
	case *ast.AssignStmt:
		for _, rhs := range node.Rhs {
			s.inspect(rhs)
		}
		for _, lhs := range node.Lhs {
			s.forgetRoot(lhs)
			s.inspect(lhs)
		}
		return false
	case *ast.IncDecStmt:
		s.forgetRoot(node.X)
		s.inspect(node.X)
		return false
	default:
		s.inspect(stmt)
		return false
	}
}

func joinBindings(a identBindings, aEnded bool, b identBindings, bEnded bool) identBindings {
	switch {
	case aEnded && bEnded:
		return nil
	case aEnded:
		return b
	case bEnded:
		return a
	}
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	joined := identBindings{}
	for variable, av := range a {
		if bv, ok := b[variable]; ok && av.key() == bv.key() {
			joined[variable] = av
		}
	}
	return joined
}

func (s *identifierStepWalker) walkClauses(body *ast.BlockStmt) {
	if body == nil {
		return
	}
	saved := s.env.clone()
	for _, stmt := range body.List {
		s.env = saved.clone()
		switch clause := stmt.(type) {
		case *ast.CaseClause:
			for _, expr := range clause.List {
				s.inspect(expr)
			}
			s.walkStmts(clause.Body)
		case *ast.CommClause:
			s.walkStmt(clause.Comm)
			s.walkStmts(clause.Body)
		}
	}
	s.env = saved
	s.forgetWrittenIn(body)
}

func (s *identifierStepWalker) forgetWrittenIn(node ast.Node) {
	if len(s.env) == 0 || node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				s.forgetRoot(lhs)
			}
		case *ast.IncDecStmt:
			s.forgetRoot(x.X)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				s.forgetRoot(x.X)
			}
		case *ast.CallExpr:
			if fun, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
				if selection, ok := s.walk.graph.info.Selections[fun]; ok && selection.Kind() == types.MethodVal {
					s.forgetRoot(fun.X)
				}
			}
		}
		return true
	})
}

func (s *identifierStepWalker) inspect(node ast.Node) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			// Every closure created inside a walked body may run as a callback or stored step.
			if lit := s.walk.graph.literals[x]; lit != nil {
				s.addNext(lit, nil)
			}
			return false
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				s.forgetRoot(x.X)
			}
		case *ast.IndexExpr:
			if s.isLabelQueryIndex(x) {
				s.step.readsLabel = true
			}
		case *ast.SelectorExpr:
			if s.isLabelFilterSelection(x) {
				s.step.readsLabel = true
			}
		case *ast.CallExpr:
			s.onCall(x)
		}
		return true
	})
}

func (s *identifierStepWalker) forgetRoot(expr ast.Expr) {
	if len(s.env) == 0 {
		return
	}
	for {
		expr = ast.Unparen(expr)
		switch x := expr.(type) {
		case *ast.SelectorExpr:
			expr = x.X
		case *ast.IndexExpr:
			expr = x.X
		case *ast.StarExpr:
			expr = x.X
		case *ast.Ident:
			if variable, ok := s.walk.graph.info.Uses[x].(*types.Var); ok {
				delete(s.env, variable)
			}
			return
		default:
			return
		}
	}
}

func (s *identifierStepWalker) onCall(call *ast.CallExpr) {
	graph := s.walk.graph
	callee := calledFunc(graph, call)
	name := functionNameOf(callee)

	if name == identifierWarning && !identifierBoundaryFunctions[s.fn.name] && len(call.Args) >= 2 {
		where := graph.line(s.fn.source, call)
		fields := s.resolvedFields(call.Args[1])
		if len(fields) == 0 {
			s.step.sites = append(s.step.sites, identifierSite{where: where})
		} else {
			for _, field := range fields {
				s.step.sites = append(s.step.sites, identifierSite{field: field, where: where})
			}
		}
	}

	if loneCRRefusalHelperPattern.MatchString(name) {
		s.step.helpers = append(s.step.helpers, name)
		if !identifierBoundaryFunctions[s.fn.name] {
			s.step.sites = append(s.step.sites, identifierSite{helper: name, where: graph.line(s.fn.source, call)})
		}
	}

	if callee != nil && bodyActorEntrySymbols[name] && !bodyActorEntrySymbols[s.fn.name] {
		s.step.outerActors++
		if passesNilActor(graph, callee, call) {
			s.step.outerNilActor++
		}
	}

	if fun, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection, ok := graph.info.Selections[fun]; ok && selection.Kind() == types.MethodVal {
			s.forgetRoot(fun.X)
		}
	}

	// Closures are followed from where they are created (inspect), not from a call through a
	// struct field: a field such as askTransition.Apply holds every route's closure, and following
	// it would hand one route the boundaries of all the others.
	switch {
	case callee != nil:
		for _, target := range graph.funcTargets(callee) {
			s.addNext(target, s.bind(target, callee, call))
		}
	default:
		if lit, ok := ast.Unparen(call.Fun).(*ast.FuncLit); ok {
			if target := graph.literals[lit]; target != nil {
				s.addNext(target, s.bind(target, nil, call))
			}
		} else if variable := packageVariable(graph, call.Fun); variable != nil {
			for _, target := range graph.stored[variable.Origin()] {
				s.addNext(target, nil)
			}
		}
	}
	for _, arg := range call.Args {
		for _, passed := range graph.functionValue(arg) {
			s.addNext(passed, nil)
		}
	}
}

func (s *identifierStepWalker) bind(target *lockFunction, callee *types.Func, call *ast.CallExpr) identBindings {
	relevant := s.walk.relevantParams(target)
	if len(relevant) == 0 {
		return nil
	}
	params := s.walk.paramsOf(target)
	offset := 0
	if callee != nil && callee.Signature().Recv() != nil {
		// A method expression ((*server).foo(s, arg)) passes the receiver as Args[0].
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			if selection, ok := s.walk.graph.info.Selections[sel]; ok && selection.Kind() == types.MethodExpr {
				offset = 1
			}
		}
	}
	bound := identBindings{}
	for index, variable := range params {
		if variable == nil || !relevant[variable] {
			continue
		}
		argIndex := index + offset
		if argIndex >= len(call.Args) {
			break
		}
		if val := s.evalValue(call.Args[argIndex]); val.kind != identBoundUnknown {
			bound[variable] = val
		}
	}
	if len(bound) == 0 {
		return nil
	}
	return bound
}

func (w *identifierWalk) paramsOf(fn *lockFunction) []*types.Var {
	if cached, ok := w.params[fn]; ok {
		return cached
	}
	var out []*types.Var
	if obj := w.objects[fn]; obj != nil {
		tuple := obj.Signature().Params()
		for index := range tuple.Len() {
			out = append(out, tuple.At(index))
		}
	} else if lit := w.literals[fn]; lit != nil && lit.Type.Params != nil {
		for _, field := range lit.Type.Params.List {
			if len(field.Names) == 0 {
				out = append(out, nil)
				continue
			}
			for _, name := range field.Names {
				variable, _ := w.graph.info.Defs[name].(*types.Var)
				out = append(out, variable)
			}
		}
	}
	w.params[fn] = out
	return out
}

// relevantParams limits environment propagation to parameters that a callee actually tests in an if
// condition or passes as warnOfALoneCR's field name, so arbitrary string messages passed into
// shared helpers never multiply step keys.
func (w *identifierWalk) relevantParams(fn *lockFunction) map[*types.Var]bool {
	if cached, ok := w.relevant[fn]; ok {
		return cached
	}
	paramSet := map[*types.Var]bool{}
	for _, variable := range w.paramsOf(fn) {
		if variable != nil {
			paramSet[variable] = true
		}
	}
	relevant := map[*types.Var]bool{}
	markRoots := func(expr ast.Expr) {
		ast.Inspect(expr, func(n ast.Node) bool {
			if ident, ok := n.(*ast.Ident); ok {
				if variable, ok := w.graph.info.Uses[ident].(*types.Var); ok && paramSet[variable] {
					relevant[variable] = true
				}
			}
			return true
		})
	}
	ast.Inspect(fn.body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt:
			markRoots(x.Cond)
		case *ast.CallExpr:
			if calledFunctionName(w.graph, x) == identifierWarning && len(x.Args) >= 2 {
				markRoots(x.Args[1])
			}
		}
		return true
	})
	w.relevant[fn] = relevant
	return relevant
}

func (s *identifierStepWalker) evalValue(expr ast.Expr) boundValue {
	expr = ast.Unparen(expr)
	switch x := expr.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			if text, err := strconv.Unquote(x.Value); err == nil {
				return boundValue{kind: identBoundText, text: text}
			}
		}
	case *ast.CompositeLit:
		return boundValue{kind: identBoundLiteral, literal: x}
	case *ast.Ident:
		switch obj := s.walk.graph.info.Uses[x].(type) {
		case *types.Nil:
			return boundValue{kind: identBoundNil}
		case *types.Const:
			if obj.Val().Kind() == constant.String {
				return boundValue{kind: identBoundText, text: constant.StringVal(obj.Val())}
			}
		case *types.Var:
			if val, ok := s.env[obj]; ok {
				return val
			}
		}
	case *ast.SelectorExpr:
		if obj, ok := s.walk.graph.info.Uses[x.Sel].(*types.Const); ok && obj.Val().Kind() == constant.String {
			return boundValue{kind: identBoundText, text: constant.StringVal(obj.Val())}
		}
	}
	return boundValue{}
}

func (s *identifierStepWalker) truth(expr ast.Expr) (bool, bool) {
	expr = ast.Unparen(expr)
	switch x := expr.(type) {
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			v, ok := s.truth(x.X)
			return !v, ok
		}
	case *ast.BinaryExpr:
		switch x.Op {
		case token.LAND:
			lv, lok := s.truth(x.X)
			if lok && !lv {
				return false, true
			}
			rv, rok := s.truth(x.Y)
			if rok && !rv {
				return false, true
			}
			if lok && rok {
				return true, true
			}
		case token.LOR:
			lv, lok := s.truth(x.X)
			if lok && lv {
				return true, true
			}
			rv, rok := s.truth(x.Y)
			if rok && rv {
				return true, true
			}
			if lok && rok {
				return false, true
			}
		case token.EQL, token.NEQ:
			eq, ok := s.equal(x.X, x.Y)
			if ok {
				if x.Op == token.NEQ {
					return !eq, true
				}
				return eq, true
			}
		}
	}
	return false, false
}

func (s *identifierStepWalker) equal(left, right ast.Expr) (bool, bool) {
	lv, rv := s.evalValue(left), s.evalValue(right)
	if lv.kind == identBoundText && rv.kind == identBoundText {
		return lv.text == rv.text, true
	}
	if rv.kind == identBoundNil {
		return s.isNilExpr(left)
	}
	if lv.kind == identBoundNil {
		return s.isNilExpr(right)
	}
	return false, false
}

func (s *identifierStepWalker) isNilExpr(expr ast.Expr) (bool, bool) {
	expr = ast.Unparen(expr)
	if val := s.evalValue(expr); val.kind == identBoundNil {
		return true, true
	}
	var path []string
	cur := expr
	for {
		sel, ok := ast.Unparen(cur).(*ast.SelectorExpr)
		if !ok {
			break
		}
		selection, ok := s.walk.graph.info.Selections[sel]
		if !ok || selection.Kind() != types.FieldVal || len(selection.Index()) != 1 {
			return false, false
		}
		path = append(path, sel.Sel.Name)
		cur = sel.X
	}
	if len(path) == 0 {
		return false, false
	}
	slices.Reverse(path)
	base := s.evalValue(cur)
	if base.kind != identBoundLiteral {
		return false, false
	}
	lit := base.literal
	for index, member := range path {
		valExpr, present, keyed := literalMember(lit, member)
		if !keyed {
			return false, false
		}
		if !present {
			// An omitted field of a struct composite literal takes its zero value, which is nil for
			// pointers, slices and maps (and for any further field beneath an omitted value struct).
			return true, true
		}
		valExpr = ast.Unparen(valExpr)
		if index == len(path)-1 {
			if ident, ok := valExpr.(*ast.Ident); ok {
				if _, isNil := s.walk.graph.info.Uses[ident].(*types.Nil); isNil {
					return true, true
				}
			}
			if _, ok := valExpr.(*ast.CompositeLit); ok {
				return false, true
			}
			if unary, ok := valExpr.(*ast.UnaryExpr); ok && unary.Op == token.AND {
				return false, true
			}
			return false, false
		}
		nextLit, ok := valExpr.(*ast.CompositeLit)
		if !ok {
			return false, false
		}
		lit = nextLit
	}
	return false, false
}

func literalMember(lit *ast.CompositeLit, name string) (expr ast.Expr, present, keyed bool) {
	if len(lit.Elts) == 0 {
		return nil, false, true
	}
	for _, element := range lit.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			return nil, false, false
		}
		ident, ok := pair.Key.(*ast.Ident)
		if !ok {
			return nil, false, false
		}
		if ident.Name == name {
			return pair.Value, true, true
		}
	}
	return nil, false, true
}

func (s *identifierStepWalker) recordRange(node *ast.RangeStmt) {
	ident, ok := node.Value.(*ast.Ident)
	if !ok || ident.Name == "_" {
		return
	}
	variable, _ := s.walk.graph.info.Defs[ident].(*types.Var)
	if variable == nil {
		variable, _ = s.walk.graph.info.Uses[ident].(*types.Var)
	}
	if variable == nil {
		return
	}
	if lit, ok := ast.Unparen(node.X).(*ast.CompositeLit); ok {
		s.rangeSource[variable] = lit
	}
}

func (s *identifierStepWalker) resolvedFields(expr ast.Expr) []string {
	if val := s.evalValue(expr); val.kind == identBoundText {
		return []string{val.text}
	}
	// Resolve struct-slice range expressions such as warnDeliverySettingsLoneCR's text.name and list.name.
	sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	ident, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok {
		return nil
	}
	variable, ok := s.walk.graph.info.Uses[ident].(*types.Var)
	if !ok {
		return nil
	}
	sliceLit := s.rangeSource[variable]
	if sliceLit == nil {
		return nil
	}
	var fields []string
	for _, element := range sliceLit.Elts {
		elemLit, ok := element.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		fieldExpr := structElementField(elemLit, variable.Type(), sel.Sel.Name)
		if fieldExpr == nil {
			return nil
		}
		val := s.evalValue(fieldExpr)
		if val.kind != identBoundText {
			return nil
		}
		fields = append(fields, val.text)
	}
	return fields
}

func structElementField(lit *ast.CompositeLit, elemType types.Type, name string) ast.Expr {
	if val, present, keyed := literalMember(lit, name); keyed {
		if present {
			return val
		}
		return nil
	}
	st, ok := elemType.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for index := range st.NumFields() {
		if st.Field(index).Name() == name && index < len(lit.Elts) {
			return lit.Elts[index]
		}
	}
	return nil
}

func (s *identifierStepWalker) isLabelQueryIndex(index *ast.IndexExpr) bool {
	if val := s.evalValue(index.Index); val.kind != identBoundText || val.text != "label" {
		return false
	}
	ident, ok := ast.Unparen(index.X).(*ast.Ident)
	if !ok {
		return false
	}
	variable, ok := s.walk.graph.info.Uses[ident].(*types.Var)
	if !ok {
		return false
	}
	named, ok := variable.Type().(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/url" && named.Obj().Name() == "Values"
}

func (s *identifierStepWalker) isLabelFilterSelection(sel *ast.SelectorExpr) bool {
	selection, ok := s.walk.graph.info.Selections[sel]
	if !ok || selection.Kind() != types.FieldVal {
		return false
	}
	cur := selection.Recv()
	indices := selection.Index()
	for pos, idx := range indices {
		for {
			ptr, ok := cur.Underlying().(*types.Pointer)
			if !ok {
				break
			}
			cur = ptr.Elem()
		}
		st, ok := cur.Underlying().(*types.Struct)
		if !ok || idx >= st.NumFields() {
			return false
		}
		if pos == len(indices)-1 {
			tag := reflect.StructTag(st.Tag(idx)).Get("query")
			name, _, _ := strings.Cut(tag, ",")
			return name == "label"
		}
		cur = st.Field(idx).Type()
	}
	return false
}

// packageVariable is the package-level variable a call goes through (var decode = func...), whose
// stored functions every caller runs; a local or field variable is nil.
func packageVariable(graph *lockGraph, fun ast.Expr) *types.Var {
	var ident *ast.Ident
	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		ident = f
	case *ast.SelectorExpr:
		if _, selected := graph.info.Selections[f]; selected {
			return nil
		}
		ident = f.Sel
	default:
		return nil
	}
	variable, ok := graph.info.Uses[ident].(*types.Var)
	if !ok || variable.IsField() || variable.Pkg() == nil || variable.Parent() != variable.Pkg().Scope() {
		return nil
	}
	return variable
}

func calledFunc(graph *lockGraph, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = generic.X
	case *ast.IndexListExpr:
		fun = generic.X
	}
	var object types.Object
	switch f := fun.(type) {
	case *ast.Ident:
		object = graph.info.Uses[f]
	case *ast.SelectorExpr:
		if selection, ok := graph.info.Selections[f]; ok {
			object = selection.Obj()
		} else {
			object = graph.info.Uses[f.Sel]
		}
	}
	fn, _ := object.(*types.Func)
	return fn
}

func functionNameOf(fn *types.Func) string {
	if fn == nil || fn.Pkg() == nil {
		return ""
	}
	return functionName(fn)
}

func passesNilActor(graph *lockGraph, callee *types.Func, call *ast.CallExpr) bool {
	tuple := callee.Signature().Params()
	offset := 0
	if callee.Signature().Recv() != nil {
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			if selection, ok := graph.info.Selections[sel]; ok && selection.Kind() == types.MethodExpr {
				offset = 1
			}
		}
	}
	for index := range tuple.Len() {
		if !isModelActorPointer(tuple.At(index).Type()) {
			continue
		}
		argIndex := index + offset
		if argIndex >= len(call.Args) {
			return false
		}
		ident, ok := ast.Unparen(call.Args[argIndex]).(*ast.Ident)
		if !ok {
			return false
		}
		_, isNil := graph.info.Uses[ident].(*types.Nil)
		return isNil
	}
	return false
}

func isModelActorPointer(t types.Type) bool {
	ptr, ok := t.(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := ptr.Elem().(*types.Named)
	return ok && named.Obj().Name() == "Actor" && named.Obj().Pkg() != nil &&
		strings.HasSuffix(named.Obj().Pkg().Path(), "/internal/dispatch/model")
}
