package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// writerModule is this module's import path. inbox_prefix_test.go names it too (envoyModule), but
// main compiles that file in listener_source_guards_test alone, which this file is not part of.
const writerModule = "github.com/sjawhar/envoy"

// The packages the writers' inventory reads from source, and the packages whose functions it
// knows as writes.
const (
	writerSessionPackage  = writerModule + "/internal/session"
	writerStorePackage    = writerModule + "/internal/store"
	writerListenerPackage = writerModule + "/cmd/listener"
	writerBusPackage      = writerModule + "/internal/bus"
	writerKVChunkPackage  = writerModule + "/internal/kvchunk"
	writerKVWatchPackage  = writerModule + "/internal/kvwatch"
)

// Each write maps to one term of the production check. Sent-write terms also name
// their counter; the series a call site passes supplies its label.
const (
	termUnchangedRegistration   = "unchanged registration"
	termFullRegistrationWrites  = "full registration writes (envoy_listener_full_registration_writes_total)"
	termCleanStop               = "clean stop (the entry delete alone)"
	termRecordWrites            = "record writes (envoy_listener_record_writes_total)"
	termRoleClaim               = "role claim, with and without a takeover (the entry write alone)"
	termSessionReap             = "session reap"
	termReapKnownWrite          = "reap known write (envoy_known_session_reap_writes_total)"
	termConsumerRepairRewrite   = "consumer repair rewrite (envoy_session_consumer_repair_rewrites_total)"
	termInterestStop            = "interest stop"
	termInterestDelete          = "interest delete"
	termInterestChunkCollection = "interest chunk collection"
	termKnownChunkCollection    = "known chunk collection"
	termKnownRefresh            = "known refresh"
	termEdgeBindingCreate       = "edge binding create (envoy_edge_session_writes_total)"
	termEdgeBindingRelease      = "edge binding release (envoy_edge_session_writes_total)"
	termEdgeBindingRecheck      = "edge binding recheck (envoy_edge_session_writes_total)"
	termMarkerPurge             = "none: a purge of one subject moves no sequence"
	termRolesOnly               = "none of the three buckets: envoy_roles alone"
)

// writerOnlyMembersCall is the caller of a row whose member no production code calls but the
// inventory's other members, whose own call sites carry the term.
const writerOnlyMembersCall = "no production caller but the inventory's members"

// writerTermsOfNoWrite are the terms whose members write no bucket of the three: the inventory
// holds them so their call sites map to a term, and fails where one does write.
var writerTermsOfNoWrite = map[string]bool{termMarkerPurge: true, termRolesOnly: true}

// writerHandleFields is the bucket each handle the stores write through is of, by the field that
// holds it: the session registry's watcher, the known-session store's, and the interest registry's
// watcher and role claim handle (store.Registry's interests and roles).
var writerHandleFields = map[string]string{
	"session.SessionRegistry.watcher": bus.SessionBucket,
	"session.KnownSessions.watcher":   bus.KnownSessionBucket,
	"store.Registry.watcher":          bus.InterestBucket,
	"store.Registry.roleKV":           bus.RoleClaimBucket,
}

// writerCheckedBuckets are the three buckets the production check reads.
var writerCheckedBuckets = []string{bus.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket}

// bucketWriterTerm is one row of the writers' inventory: the production call sites of member made
// in caller (any caller where it is empty), inside a function literal handed to the call within
// describes where it is set, and the term they map to. series is the counter and label the call
// site passes as the member's series, for a member that takes one: nil, a counter field of
// productionCheckCounters, or such a field with the one label sentSeries binds to it.
// If alternateSeries is set, the call site must be able to pass either series and no others.
type bucketWriterTerm struct {
	member, caller, within  string
	term                    string
	series, alternateSeries string
}

// bucketWriterTerms maps each bucket-writing member and its production call sites to one term.
var bucketWriterTerms = []bucketWriterTerm{
	{member: "session.SessionRegistry.PutAt", term: termUnchangedRegistration, series: `Registrations{path="unchanged"}`},
	{member: "session.SessionRegistry.PutWithin", caller: "main.listenerDeps.registerPass", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="sessions"}`},
	{member: "session.SessionRegistry.Put", caller: writerOnlyMembersCall, term: termFullRegistrationWrites},
	{member: "session.KnownSessions.AdmitRegistration", caller: "main.subscribeHandler", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="known_sessions"}`},
	{member: "store.Registry.UpsertPlanned", caller: "main.listenerDeps.registerPass", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="interests"}`},
	{member: "store.Registry.UpsertPlannedWrite", caller: "main.listenerDeps.registerPass", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="interests"}`},
	{member: "store.Registry.TakeBack", caller: "main.listenerDeps.registerPass", term: termFullRegistrationWrites},
	{member: "store.Registry.TakeBack", caller: "store.Registry.removeInterestTopicsChecked", term: termRecordWrites},
	{member: "session.KnownSessions.RecordRegistrationWithin", caller: "main.answerRegistration", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="known_sessions"}`},
	{member: "session.KnownSessions.RecordRegistrationAgainWithin", caller: "main.answerRegistration", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="known_sessions"}`},
	{member: "session.SessionRegistry.Delete", caller: writerOnlyMembersCall, term: termCleanStop},
	{member: "session.SessionRegistry.DeleteIf", caller: writerOnlyMembersCall, term: termCleanStop},
	{member: "session.SessionRegistry.StopWithin", caller: "main.deleteSessionHandler", term: termCleanStop},
	{member: "session.KnownSessions.RecordStopScopeWithin", caller: "main.deleteSessionHandler", term: termRecordWrites, series: `RecordWrites{term="clean_stop"}`},
	{member: "session.KnownSessions.TouchWithin", caller: "main.deleteSessionHandler", term: termRecordWrites, series: `RecordWrites{term="clean_stop"}`},
	{member: "store.Registry.RemoveChecked", caller: "main.registerV1Routes", within: `HandleFunc("/v1/interests/unsubscribe")`, term: termRecordWrites, series: `RecordWrites{term="unsubscribe"}`},
	{member: "main.recordFollowedTopics", caller: "main.registerV1Routes", within: `HandleFunc("/v1/interests/unsubscribe")`, term: termRecordWrites, series: `RecordWrites{term="unsubscribe"}`},
	{member: "store.Registry.RemoveChecked", caller: "main.adminInterestsHandler", term: termRecordWrites, series: `RecordWrites{term="interest_admin_delete"}`},
	{member: "main.recordFollowedTopics", caller: "main.registerV1Routes", within: "adminInterestsHandler", term: termRecordWrites, series: `RecordWrites{term="interest_admin_delete"}`},
	{member: "session.SessionRegistry.PutClaimRefresh", caller: "main.roleSetHandler", term: termRoleClaim},
	{member: "session.SessionRegistry.ClaimCredentialWithin", caller: "main.roleSetHandler", term: termRoleClaim},
	{member: "session.KnownSessions.RecordClaimScopeWithin", caller: "main.roleSetHandler", term: termRecordWrites, series: `RecordWrites{term="role_claim"}`},
	{member: "session.SessionRegistry.RenewWithin", caller: "main.edgeTopicHold.answerPrivateOutage", term: termRecordWrites, series: `RecordWrites{term="private_outage_renewal"}`},
	{member: "store.Registry.SetRoleWithPrevious", caller: "main.roleSetHandler", term: termRecordWrites, series: `RecordWrites{term="role_claim"}`},
	{member: "store.Registry.SetRole", caller: writerOnlyMembersCall, term: termRecordWrites},
	{member: "store.Registry.UpsertWithin", caller: writerOnlyMembersCall, term: termRecordWrites},
	{member: "store.Registry.Upsert", caller: writerOnlyMembersCall, term: termRecordWrites},
	{member: "store.Registry.restoreClaimTopic", caller: writerOnlyMembersCall, term: termRecordWrites},
	{member: "store.Registry.Remove", caller: "main.dropRefusedStored", term: termRecordWrites, series: `RecordWrites{term="registration_refused"}`},
	{member: "main.writeFollowedTopics", caller: "main.dropRefusedStored", term: termRecordWrites, series: `RecordWrites{term="registration_refused"}`},
	{member: "session.KnownSessions.RecordWithin", caller: writerOnlyMembersCall, term: termRecordWrites},
	{member: "main.recordFollowedTopics", caller: "main.narrowFormerHolder", term: termRecordWrites, series: `RecordWrites{term="role_claim"}`},
	{member: "session.SessionRegistry.deleteGone", caller: "session.SessionRegistry.ReapSessions", term: termSessionReap},
	{member: "session.KnownSessions.recordLastHeartbeat", caller: "session.SessionRegistry.ReapSessions", term: termReapKnownWrite, series: "KnownSessionReapWrites"},
	{member: "session.SessionRegistry.RewriteUnchanged", term: termConsumerRepairRewrite, series: "SessionConsumerRepairRewrites"},
	{member: "store.Registry.stopInterest", caller: "store.Registry.Reap", term: termInterestStop},
	{member: "store.Registry.reapInterest", caller: "store.Registry.Reap", term: termInterestDelete},
	{member: "store.Registry.collectInterestChunks", caller: "store.Registry.StartReaper", term: termInterestChunkCollection},
	{member: "session.KnownSessions.collectChunks", caller: "session.KnownSessions.pass", term: termKnownChunkCollection},
	{member: "session.KnownSessions.touch", caller: "session.KnownSessions.touchDue", term: termKnownRefresh},
	{member: "session.SessionRegistry.ReserveRegistration", caller: "main.listenerDeps.bindEdgeRegistration", term: termEdgeBindingCreate + " or " + termFullRegistrationWrites, series: `EdgeSessionWrites{kind="binding_create"}`, alternateSeries: `FullRegistrationWrites{bucket="sessions"}`},
	{member: "session.SessionRegistry.ReleaseEdgeBinding", caller: "main.listenerDeps.releaseEdgeBinding", term: termEdgeBindingRelease + " or " + termFullRegistrationWrites, series: `EdgeSessionWrites{kind="binding_release"}`, alternateSeries: `FullRegistrationWrites{bucket="sessions"}`},
	{member: "session.SessionRegistry.RecheckEdgeWithin", caller: "main.edgeCheckHandler", term: termEdgeBindingRecheck, series: `EdgeSessionWrites{kind="binding_recheck"}`},
	{member: "session.SessionRegistry.RecheckEdgeWithin", caller: "main.relaySockets.checkBinding", term: termEdgeBindingRecheck, series: `EdgeSessionWrites{kind="binding_recheck"}`},
	{member: "store.Registry.Remove", caller: writerOnlyMembersCall, term: termRecordWrites},
	{member: "store.Registry.StartInterestMarkerCollector", caller: "main.main", term: termMarkerPurge},
	{member: "session.KnownSessions.purgeChunkMarkers", caller: "session.KnownSessions.sweepUntilStopped", term: termMarkerPurge},
	{member: "store.Registry.ReleaseRefusedRoleClaims", caller: "main.edgeTopicHold.releaseRefusedRoles", term: termRolesOnly},
	{member: "store.Registry.ReapRoleClaims", caller: "store.Registry.StartRoleClaimReaper", term: termRolesOnly},
	{member: "store.Registry.RenewRoleClaims", caller: "main.subscribeHandler", term: termRolesOnly},
}

// writerMember is a member of the inventory: the function, and the parameter, or the field of the
// parameter, its series is passed in (sent is -1 for a member that takes none).
type writerMember struct {
	fn        *types.Func
	sent      int
	sentField string
}

// seriesParam locates a caller-selected series. A receipt such as RowWrite may retain the series
// of its originating write, but the caller of TakeBack cannot select its private field.
func (p *writerProgram) seriesParam(fn *types.Func) (int, string) {
	params := fn.Signature().Params()
	for index := range params.Len() {
		param := params.At(index).Type()
		if types.Identical(param, p.sent) {
			return index, ""
		}
		if pointer, ok := param.(*types.Pointer); ok {
			param = pointer.Elem()
		}
		if structure, ok := param.Underlying().(*types.Struct); ok {
			for field := range structure.Fields() {
				if field.Exported() && types.Identical(field.Type(), p.sent) {
					return index, field.Name()
				}
			}
		}
	}
	return -1, ""
}

// writerSite is one production call of a member, outside the members: where it is, the
// declaration it is in, the literal handed to a call it is in (literalWithin), and the member.
type writerSite struct {
	call   writerCall
	member string
}

func (s writerSite) describe(p *writerProgram) string {
	within := ""
	if s.call.within != "" {
		within = " inside the function literal handed to " + s.call.within
	}
	return fmt.Sprintf("%s: %s calls %s%s", p.where(s.call.call), s.call.in.name, s.member, within)
}

// check runs every check of TestEveryWriterOfTheSessionInterestAndKnownBucketsHasATerm against
// rows.
func (p *writerProgram) check(t *testing.T, rows []bucketWriterTerm) {
	t.Helper()
	members := map[string]*writerMember{}
	for _, row := range rows {
		if members[row.member] != nil {
			continue
		}
		fn := p.byName[row.member]
		if fn == nil {
			t.Errorf("the inventory names member %s, which the code does not declare", row.member)
			continue
		}
		sent, field := p.seriesParam(fn.object)
		members[row.member] = &writerMember{fn: fn.object, sent: sent, sentField: field}
	}

	// A caller that hands a member a series it was given is a member of its own, keyed by its own
	// callers.
	var sites []writerSite
	for changed := true; changed; {
		changed = false
		sites = sites[:0]
		for _, member := range members {
			for _, call := range p.callers[member.fn] {
				if members[call.in.name] != nil {
					continue
				}
				sites = append(sites, writerSite{call: call, member: writerFunctionName(member.fn)})
			}
		}
		for _, site := range sites {
			member := members[site.member]
			if member.sent < 0 {
				continue
			}
			argument := p.seriesArgument(site.call.call, member)
			ident, ok := ast.Unparen(argument).(*ast.Ident)
			if !ok {
				continue
			}
			variable, ok := p.info.Uses[ident].(*types.Var)
			if !ok {
				continue
			}
			if param, ok := p.params[variable]; ok && param.in == site.call.in && members[site.call.in.name] == nil {
				members[site.call.in.name] = &writerMember{fn: site.call.in.object, sent: param.index}
				changed = true
			}
		}
	}
	slices.SortFunc(sites, func(a, b writerSite) int { return strings.Compare(a.describe(p), b.describe(p)) })

	matched := make([]int, len(rows))
	for _, site := range sites {
		var terms []int
		for index, row := range rows {
			if row.member == site.member && row.caller != writerOnlyMembersCall &&
				(row.caller == "" || row.caller == site.call.in.name) && (row.within == "" || row.within == site.call.within) {
				terms = append(terms, index)
			}
		}
		switch len(terms) {
		case 0:
			t.Errorf("%s, a call site no row of the inventory maps to a term", site.describe(p))
			continue
		case 1:
		default:
			var names []string
			for _, index := range terms {
				names = append(names, rows[index].term)
			}
			t.Errorf("%s, a call site %d rows of the inventory map to terms: %s", site.describe(p), len(terms), strings.Join(names, "; "))
			continue
		}
		row := rows[terms[0]]
		matched[terms[0]]++
		member := members[site.member]
		if member.sent < 0 {
			continue
		}
		var primary, alternate bool
		for _, passed := range p.seriesOf(p.seriesArgument(site.call.call, member), site.call.in, 0) {
			switch {
			case passed.series == row.series:
				primary = true
			case row.alternateSeries != "" && passed.series == row.alternateSeries:
				alternate = true
			default:
				origin := ""
				if passed.where != "" {
					origin = " (set at " + passed.where + ")"
				}
				want := row.series
				if row.alternateSeries != "" {
					want += " or " + row.alternateSeries
				}
				t.Errorf("%s, passing the series %s%s where its row names %s, of the term %s", site.describe(p), passed.series, origin, want, row.term)
			}
		}
		if row.alternateSeries != "" && (!primary || !alternate) {
			t.Errorf("%s, its row requires both %s and %s, of the term %s", site.describe(p), row.series, row.alternateSeries, row.term)
		}
	}
	for index, row := range rows {
		if row.caller == writerOnlyMembersCall || matched[index] > 0 || members[row.member] == nil {
			continue
		}
		caller := row.caller
		if caller == "" {
			caller = "any production caller"
		}
		within := ""
		if row.within != "" {
			within = " inside the function literal handed to " + row.within
		}
		t.Errorf("the inventory maps the calls of %s by %s%s to %s, and the code makes no such call", row.member, caller, within, row.term)
	}

	steps, problems := p.steps()
	for _, problem := range problems {
		t.Error(problem)
	}
	stopAt := map[string]bool{}
	for name := range members {
		stopAt[name] = true
	}
	// The walk that follows every call meets every handle the walk that stops at members meets, so
	// its problems are the ones reported.
	all, problems := p.reach(steps, nil)
	outside, _ := p.reach(steps, stopAt)
	for _, problem := range problems {
		t.Error(problem)
	}
	// The walk must find the writes the inventory is about, or it read too little to say that no
	// other write exists.
	for member, bucket := range map[string]string{
		"session.SessionRegistry.PutWithin":              bus.SessionBucket,
		"session.KnownSessions.RecordRegistrationWithin": bus.KnownSessionBucket,
		"store.Registry.UpsertPlanned":                   bus.InterestBucket,
		"store.Registry.SetRoleWithPrevious":             bus.RoleClaimBucket,
	} {
		if fn := p.byName[member]; fn == nil || all[fn].buckets[bucket] == "" {
			t.Errorf("the walk finds no write of %s under %s, so it reads too little to judge any other writer", bucket, member)
		}
	}
	for _, row := range rows {
		if !writerTermsOfNoWrite[row.term] || members[row.member] == nil {
			continue
		}
		fn := p.functions[members[row.member].fn]
		if fn == nil {
			continue
		}
		for _, bucket := range writerCheckedBuckets {
			if where, ok := all[fn].buckets[bucket]; ok {
				t.Errorf("%s writes %s at %s, and its row's term says it writes none of the three buckets: %s", row.member, bucket, where, row.term)
			}
		}
	}

	// Every function a member reaches, through calls that pass no other member.
	underMember := map[*writerFunction]bool{}
	var queue []*writerFunction
	for _, member := range members {
		if fn := p.functions[member.fn]; fn != nil {
			queue = append(queue, fn)
		}
	}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		if underMember[fn] {
			continue
		}
		underMember[fn] = true
		for _, step := range steps[fn] {
			if step.callee != nil {
				queue = append(queue, step.callee)
			}
		}
	}
	var offences []string
	for fn := range steps {
		if stopAt[fn.name] {
			continue
		}
		for _, bucket := range writerCheckedBuckets {
			where, ok := outside[fn].buckets[bucket]
			if !ok {
				continue
			}
			switch {
			case !underMember[fn]:
				offences = append(offences, fmt.Sprintf("%s writes %s at %s, and no member of the inventory reaches it", fn.name, bucket, where))
			case fn.object.Exported():
				offences = append(offences, fmt.Sprintf("%s, an exported function that is no member of the inventory, writes %s at %s through no member", fn.name, bucket, where))
			}
		}
		if fn.object.Exported() && len(outside[fn].params) > 0 {
			for param, where := range outside[fn].params {
				offences = append(offences, fmt.Sprintf("%s, an exported function that is no member of the inventory, writes through the handle its caller passes as parameter %d at %s", fn.name, param, where))
			}
		}
	}
	slices.Sort(offences)
	for _, offence := range offences {
		t.Error(offence)
	}
}

// seriesArgument is the expression call passes as member's series: its argument, or the field of
// its request argument that carries it, nil (the zero value) where a composite literal leaves the
// field out.
func (p *writerProgram) seriesArgument(call *ast.CallExpr, member *writerMember) ast.Expr {
	if member.sent >= len(call.Args) {
		return ast.NewIdent("nil")
	}
	argument := call.Args[member.sent]
	if member.sentField == "" {
		return argument
	}
	if unary, ok := ast.Unparen(argument).(*ast.UnaryExpr); ok && unary.Op == token.AND {
		argument = unary.X
	}
	literal, ok := ast.Unparen(argument).(*ast.CompositeLit)
	if !ok {
		return argument
	}
	for _, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok && key.Name == member.sentField {
				return pair.Value
			}
		}
	}
	return ast.NewIdent("nil")
}

// passedSeries is a series a call site passes, as the inventory names it, and, for one that
// reaches the call site through a variable, a field or a parameter, where it is set.
type passedSeries struct {
	series string
	where  string
}

// seriesOf is the series expr, an expression in in's body, passes: nil, a counter field of
// productionCheckCounters, sentSeries of one with its label, or what reaches it through a local
// variable, a field another struct keeps it in, and the callers of the function that sets that
// field from its parameter; depth counts those steps. An expression it cannot read is named as
// such.
func (p *writerProgram) seriesOf(expr ast.Expr, in *writerFunction, depth int) []passedSeries {
	expr = ast.Unparen(expr)
	where := ""
	if depth > 0 && expr.Pos().IsValid() {
		where = p.where(expr)
	}
	unreadable := []passedSeries{{series: "that the inventory cannot read, " + types.ExprString(expr), where: where}}
	if depth > 4 {
		return unreadable
	}
	switch e := expr.(type) {
	case *ast.Ident:
		if e.Name == "nil" && !e.Pos().IsValid() {
			return []passedSeries{{series: "nil", where: where}}
		}
		switch object := p.info.Uses[e].(type) {
		case *types.Nil:
			return []passedSeries{{series: "nil", where: where}}
		case *types.Var:
			if param, ok := p.params[object]; ok && in != nil && param.in == in {
				var passed []passedSeries
				for _, call := range p.callers[in.object] {
					if param.index < len(call.call.Args) {
						passed = append(passed, p.seriesOf(call.call.Args[param.index], call.in, depth+1)...)
					}
				}
				return passed
			}
			var passed []passedSeries
			for _, value := range p.assigned[object] {
				passed = append(passed, p.seriesOf(value.value, value.in, depth+1)...)
			}
			if len(passed) > 0 {
				return passed
			}
		}
	case *ast.CallExpr:
		if fn, _ := p.callee(e); fn != nil && fn == p.sentSeries && len(e.Args) == 3 {
			field, ok := p.counterField(e.Args[0])
			label, labelOK := p.constantString(e.Args[1])
			value, valueOK := p.constantString(e.Args[2])
			if ok && labelOK && valueOK {
				return []passedSeries{{series: fmt.Sprintf("%s{%s=%q}", field, label, value), where: where}}
			}
		}
	case *ast.SelectorExpr:
		if field, ok := p.counterField(e); ok {
			return []passedSeries{{series: field, where: where}}
		}
		if selection, ok := p.info.Selections[e]; ok && selection.Kind() == types.FieldVal {
			var passed []passedSeries
			for _, set := range p.fieldSets[selection.Obj().(*types.Var).Origin()] {
				passed = append(passed, p.seriesOf(set.value, set.in, depth+1)...)
			}
			if len(passed) > 0 {
				return passed
			}
		}
	}
	return unreadable
}

// counterField is the field of productionCheckCounters expr selects.
func (p *writerProgram) counterField(expr ast.Expr) (string, bool) {
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	selection, ok := p.info.Selections[selector]
	if !ok || selection.Kind() != types.FieldVal {
		return "", false
	}
	recv := selection.Recv()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	if !types.Identical(recv, p.counters) {
		return "", false
	}
	return selection.Obj().Name(), true
}

// constantString is the string expr is, a literal or a named constant.
func (p *writerProgram) constantString(expr ast.Expr) (string, bool) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(e.Value)
		return value, err == nil
	case *ast.Ident:
		if constant, ok := p.info.Uses[e].(*types.Const); ok {
			value, err := strconv.Unquote(constant.Val().ExactString())
			return value, err == nil
		}
	}
	return "", false
}
