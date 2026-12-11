package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// The packages the writers' inventory reads from source, and the packages whose functions it
// knows as writes.
const (
	writerSessionPackage  = envoyModule + "/internal/session"
	writerStorePackage    = envoyModule + "/internal/store"
	writerListenerPackage = envoyModule + "/cmd/listener"
	writerBusPackage      = envoyModule + "/internal/bus"
	writerKVChunkPackage  = envoyModule + "/internal/kvchunk"
	writerKVWatchPackage  = envoyModule + "/internal/kvwatch"
)

// Each writing call site maps to one term of the production check. Sent-write terms also name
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
	termEdgeRenewal             = "edge renewal (envoy_edge_session_writes_total)"
	termEdgeGapMarkSet          = "edge gap mark set (envoy_edge_session_writes_total)"
	termEdgeGapMarkClear        = "edge gap mark clear (envoy_edge_session_writes_total)"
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
type bucketWriterTerm struct {
	member, caller, within string
	term                   string
	series                 string
}

// bucketWriterTerms maps each bucket-writing member and its production call sites to one term.
var bucketWriterTerms = []bucketWriterTerm{
	{member: "session.SessionRegistry.PutAt", term: termUnchangedRegistration, series: `Registrations{path="unchanged"}`},
	{member: "session.SessionRegistry.PutWithin", caller: "main.listenerDeps.registerPass", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="sessions"}`},
	{member: "session.SessionRegistry.Put", caller: writerOnlyMembersCall, term: termFullRegistrationWrites},
	{member: "session.KnownSessions.AdmitRegistration", caller: "main.subscribeHandler", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="known_sessions"}`},
	{member: "store.Registry.UpsertPlanned", caller: "main.listenerDeps.registerPass", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="interests"}`},
	{member: "session.KnownSessions.RecordRegistrationWithin", caller: "main.answerRegistration", term: termFullRegistrationWrites, series: `FullRegistrationWrites{bucket="known_sessions"}`},
	{member: "session.SessionRegistry.Delete", caller: "main.deleteSessionHandler", term: termCleanStop},
	{member: "session.SessionRegistry.DeleteIf", caller: "main.deleteSessionHandler", term: termCleanStop},
	{member: "session.KnownSessions.TouchWithin", caller: "main.deleteSessionHandler", term: termRecordWrites, series: `RecordWrites{term="clean_stop"}`},
	{member: "store.Registry.Remove", caller: "main.registerV1Routes", within: `HandleFunc("/v1/interests/unsubscribe")`, term: termRecordWrites, series: `RecordWrites{term="unsubscribe"}`},
	{member: "main.recordFollowedTopics", caller: "main.registerV1Routes", within: `HandleFunc("/v1/interests/unsubscribe")`, term: termRecordWrites, series: `RecordWrites{term="unsubscribe"}`},
	{member: "store.Registry.Remove", caller: "main.adminInterestsHandler", term: termRecordWrites, series: `RecordWrites{term="interest_admin_delete"}`},
	{member: "main.recordFollowedTopics", caller: "main.registerV1Routes", within: "adminInterestsHandler", term: termRecordWrites, series: `RecordWrites{term="interest_admin_delete"}`},
	{member: "session.SessionRegistry.PutClearingGap", caller: "main.roleSetHandler", term: termRoleClaim},
	{member: "store.Registry.SetRoleWithPrevious", caller: "main.roleSetHandler", term: termRecordWrites, series: `RecordWrites{term="role_claim"}`},
	{member: "store.Registry.SetRole", caller: writerOnlyMembersCall, term: termRecordWrites},
	{member: "store.Registry.UpsertWithin", caller: writerOnlyMembersCall, term: termRecordWrites},
	{member: "store.Registry.Upsert", caller: writerOnlyMembersCall, term: termRecordWrites},
	{member: "store.Registry.restoreClaimTopic", caller: writerOnlyMembersCall, term: termRecordWrites},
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
	{member: "session.SessionRegistry.RenewWithin", caller: "main.edgeTopicHold.renewThroughOutage", term: termEdgeRenewal, series: `EdgeSessionWrites{kind="renewal"}`},
	{member: "session.SessionRegistry.SetRepositoryGap", caller: "main.sessionRelays.noteRepositoryGap", term: termEdgeGapMarkSet, series: `EdgeSessionWrites{kind="gap_mark_set"}`},
	{member: "session.SessionRegistry.ClearRepositoryGap", caller: "main.sessionRelays.repositoryGapSent", term: termEdgeGapMarkClear, series: `EdgeSessionWrites{kind="gap_mark_clear"}`},
	{member: "store.Registry.Remove", caller: "main.pruneEdgeInterests", term: termRecordWrites, series: `RecordWrites{term="edge_prune"}`},
	{member: "main.recordFollowedTopics", caller: "main.pruneEdgeInterests", term: termRecordWrites, series: `RecordWrites{term="edge_prune"}`},
	{member: "store.Registry.StartInterestMarkerCollector", caller: "main.main", term: termMarkerPurge},
	{member: "session.KnownSessions.purgeChunkMarkers", caller: "session.KnownSessions.sweepUntilStopped", term: termMarkerPurge},
	{member: "store.Registry.ReleaseRefusedRoleClaims", caller: "main.edgeTopicHold.releaseRefusedRoles", term: termRolesOnly},
	{member: "store.Registry.ReapRoleClaims", caller: "store.Registry.StartRoleClaimReaper", term: termRolesOnly},
	{member: "store.Registry.RenewRoleClaims", caller: "main.subscribeHandler", term: termRolesOnly},
}

// TestEveryWriterOfTheSessionInterestAndKnownBucketsHasATerm holds bucketWriterTerms to the code:
// every write of the session, interest and known-session buckets the production check reads is
// made through a member of the inventory, and every production call site of a member maps to
// exactly one term of the check, passing the series its row names.
//
// It type-checks internal/session, internal/store and cmd/listener from the checkout's source
// (testcheckout), with every package they import read from its export data (go list -export), as
// TestCopyLockComesBeforeEveryPendingRowAndEvent reads the Dispatch server. A write is a call of
// bus.KeyValue's Put, PutString, Create, Update, Delete, Purge, DeleteAtRead or DeleteAt, of
// kvchunk.Write, Delete or Collect, or of nats.go's key-value Put, PutString, Create, Update,
// Delete or Purge. Its bucket is decided by the handle it writes through, traced back through the
// variables, parameters and accessors that carry it to the field that holds it
// (writerHandleFields); a write through a handle that field table does not hold fails. Each
// function of internal/session and internal/store is walked with its function literals, and a
// call into another follows the handle it passes.
//
// It fails for a function that reaches a write of the three buckets other than through a member
// when no member reaches it, and for an exported one that does so at all; for a production call of
// a member, outside the members themselves, that no row maps to a term or that two rows map; for a
// row whose call site the code no longer has; for a member whose term says it writes none of the
// three buckets and that writes one; and, for a member that takes a series (a parameter of type
// bus.Sent, or such a field of its request), for a call site that passes another counter or label
// than its row names. The inventory is keyed by the innermost production call into a member, so a
// reaper whose pass reaches several (store.Registry.StartReaper) has a call site for each. A caller
// that hands a member a series it was given (recordFollowedTopics) is a member of its own, keyed by
// its own callers, and a series kept in a field is read where the field is set and where its
// setter is called.
func TestEveryWriterOfTheSessionInterestAndKnownBucketsHasATerm(t *testing.T) {
	t.Parallel()
	program, err := loadWriterProgram()
	if err != nil {
		t.Fatal(err)
	}
	program.check(t, bucketWriterTerms)
}

// writerProgram is internal/session, internal/store and cmd/listener, type-checked from source.
type writerProgram struct {
	fset *token.FileSet
	info *types.Info
	// root is packages/envoy in the checkout, which the positions this test reports are relative
	// to.
	root string
	// files are the production files of the three packages, by import path.
	files map[string][]*ast.File
	// functions are the three packages' declared functions and methods with a body.
	functions map[*types.Func]*writerFunction
	byName    map[string]*writerFunction
	// params maps each parameter of a declared function to it; literalParams holds the parameters
	// of function literals.
	params        map[*types.Var]writerParam
	literalParams map[*types.Var]bool
	// assigned is what each local variable is set to, and fieldSets what each struct field is set
	// to, in a composite literal or an assignment.
	assigned  map[*types.Var][]writerValue
	fieldSets map[*types.Var][]writerValue
	// callers are the production calls of each function of the three packages.
	callers map[*types.Func][]writerCall

	sent       types.Type
	counters   *types.Named
	sentSeries *types.Func
}

// writerFunction is one declared function or method of the three packages.
type writerFunction struct {
	object *types.Func
	decl   *ast.FuncDecl
	pkg    string
	name   string
}

type writerParam struct {
	in    *writerFunction
	index int
}

// writerValue is an expression a variable or field is set to, and the result of it the variable
// takes where the expression answers several.
type writerValue struct {
	value ast.Expr
	index int
	in    *writerFunction
}

// writerCall is one production call: where it is, the function it is in, and what it calls.
type writerCall struct {
	call   *ast.CallExpr
	in     *writerFunction
	within string
}

// writerListedPackage is the part of go list -json the inventory reads.
type writerListedPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Imports    []string
	Export     string
	Deps       []string
	Module     *struct{ Main bool }
}

// writerImporter type-checks from source the packages the inventory reads and every package of
// this module that imports one of them, since such a package's export data carries its own copy of
// their types, and imports every other package from its export data.
type writerImporter struct {
	fset     *token.FileSet
	listed   map[string]writerListedPackage
	exported types.Importer
	checked  map[string]*types.Package
	info     *types.Info
	files    map[string][]*ast.File
	problems []error
}

func (m *writerImporter) fromSource(pkg writerListedPackage) bool {
	switch pkg.ImportPath {
	case writerSessionPackage, writerStorePackage, writerListenerPackage:
		return true
	}
	if pkg.Module == nil || !pkg.Module.Main {
		return false
	}
	return slices.Contains(pkg.Deps, writerSessionPackage) || slices.Contains(pkg.Deps, writerStorePackage)
}

func (m *writerImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := m.checked[path]; ok {
		return pkg, nil
	}
	listed, ok := m.listed[path]
	if !ok || !m.fromSource(listed) {
		return m.exported.Import(path)
	}
	var files []*ast.File
	for _, name := range listed.GoFiles {
		file, err := parser.ParseFile(m.fset, filepath.Join(listed.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	// Only the three packages' syntax is read, so only theirs is recorded.
	var info *types.Info
	switch path {
	case writerSessionPackage, writerStorePackage, writerListenerPackage:
		info = m.info
		m.files[path] = files
	}
	config := types.Config{Importer: m, Error: func(err error) { m.problems = append(m.problems, err) }}
	pkg, _ := config.Check(path, m.fset, files, info)
	m.checked[path] = pkg
	return pkg, nil
}

// writerGoList runs go list in dir with args and decodes each package it lists.
func writerGoList(dir string, args ...string) ([]writerListedPackage, error) {
	command := exec.Command("go", append([]string{"list"}, args...)...)
	command.Dir = dir
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}
	var listed []writerListedPackage
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg writerListedPackage
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			return listed, nil
		} else if err != nil {
			return nil, fmt.Errorf("decode go list: %w", err)
		}
		listed = append(listed, pkg)
	}
}

// loadWriterProgram lists cmd/listener in the checkout, then the export data of every package it
// imports, without the listener's own (which go list would compile), and type-checks the three
// packages from the files on disk.
func loadWriterProgram() (*writerProgram, error) {
	dir, err := testcheckout.Find()
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(filepath.Join(dir, "..", ".."))
	if err != nil {
		return nil, err
	}
	self, err := writerGoList(dir, "-json=ImportPath,Dir,GoFiles,Imports,Module", ".")
	if err != nil {
		return nil, err
	}
	if len(self) != 1 || self[0].ImportPath != writerListenerPackage {
		return nil, fmt.Errorf("go list . in %s listed %d packages, want %s alone", dir, len(self), writerListenerPackage)
	}
	deps, err := writerGoList(dir, append([]string{"-deps", "-export", "-json=ImportPath,Dir,GoFiles,Export,Deps,Module"}, self[0].Imports...)...)
	if err != nil {
		return nil, err
	}
	listed := map[string]writerListedPackage{writerListenerPackage: self[0]}
	for _, pkg := range deps {
		listed[pkg.ImportPath] = pkg
	}
	fset := token.NewFileSet()
	modules := &writerImporter{
		fset:   fset,
		listed: listed,
		exported: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			pkg, ok := listed[path]
			if !ok || pkg.Export == "" {
				return nil, fmt.Errorf("no export data for %s", path)
			}
			return os.Open(pkg.Export)
		}),
		checked: map[string]*types.Package{},
		info: &types.Info{
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		},
		files: map[string][]*ast.File{},
	}
	listener, err := modules.Import(writerListenerPackage)
	if err != nil {
		return nil, fmt.Errorf("type-check cmd/listener: %w", err)
	}
	if len(modules.problems) > 0 {
		return nil, fmt.Errorf("type-check cmd/listener: %w", errors.Join(modules.problems...))
	}
	busPackage, err := modules.Import(writerBusPackage)
	if err != nil {
		return nil, err
	}
	program := &writerProgram{
		fset:          fset,
		info:          modules.info,
		root:          root,
		files:         modules.files,
		functions:     map[*types.Func]*writerFunction{},
		byName:        map[string]*writerFunction{},
		params:        map[*types.Var]writerParam{},
		literalParams: map[*types.Var]bool{},
		assigned:      map[*types.Var][]writerValue{},
		fieldSets:     map[*types.Var][]writerValue{},
		callers:       map[*types.Func][]writerCall{},
	}
	sent, ok := busPackage.Scope().Lookup("Sent").(*types.TypeName)
	if !ok {
		return nil, errors.New("bus.Sent, the type of a write's series, is gone: point the inventory at its replacement")
	}
	program.sent = sent.Type()
	counters, ok := listener.Scope().Lookup("productionCheckCounters").(*types.TypeName)
	if !ok {
		return nil, errors.New("productionCheckCounters is gone: point the inventory at the counters that replaced it")
	}
	program.counters, _ = counters.Type().(*types.Named)
	if program.sentSeries, ok = listener.Scope().Lookup("sentSeries").(*types.Func); !ok {
		return nil, errors.New("sentSeries, which binds a label to a counter as a series, is gone: point the inventory at its replacement")
	}
	program.index()
	return program, nil
}

// writerFunctionName is a declared function's name as the inventory names it: its package's name,
// its receiver's type for a method, and its own (session.SessionRegistry.PutWithin,
// main.recordFollowedTopics).
func writerFunctionName(fn *types.Func) string {
	name := fn.Pkg().Name() + "."
	if receiver := fn.Signature().Recv(); receiver != nil {
		recv := receiver.Type()
		if pointer, ok := recv.(*types.Pointer); ok {
			recv = pointer.Elem()
		}
		if named, ok := recv.(*types.Named); ok {
			name += named.Obj().Name() + "."
		}
	}
	return name + fn.Name()
}

// writerFieldName is a struct field's name as writerHandleFields names it: its package's name, its
// struct type's and its own.
func writerFieldName(selection *types.Selection) string {
	recv := selection.Recv()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	field := selection.Obj()
	if named, ok := recv.(*types.Named); ok {
		return named.Obj().Pkg().Name() + "." + named.Obj().Name() + "." + field.Name()
	}
	return field.Pkg().Name() + "." + field.Name()
}

// index records the three packages' functions, their parameters, what each variable and field is
// set to, and every production call.
func (p *writerProgram) index() {
	for path, files := range p.files {
		for _, file := range files {
			for _, declared := range file.Decls {
				decl, ok := declared.(*ast.FuncDecl)
				if !ok || decl.Body == nil {
					continue
				}
				object, ok := p.info.Defs[decl.Name].(*types.Func)
				if !ok {
					continue
				}
				fn := &writerFunction{object: object, decl: decl, pkg: path, name: writerFunctionName(object)}
				p.functions[object] = fn
				p.byName[fn.name] = fn
				index := 0
				for _, field := range decl.Type.Params.List {
					if len(field.Names) == 0 {
						index++
						continue
					}
					for _, name := range field.Names {
						if variable, ok := p.info.Defs[name].(*types.Var); ok {
							p.params[variable] = writerParam{in: fn, index: index}
						}
						index++
					}
				}
			}
		}
	}
	for _, files := range p.files {
		for _, file := range files {
			for _, declared := range file.Decls {
				var in *writerFunction
				if decl, ok := declared.(*ast.FuncDecl); ok {
					if object, ok := p.info.Defs[decl.Name].(*types.Func); ok {
						in = p.functions[object]
					}
				}
				p.indexNode(declared, in)
			}
		}
	}
}

// indexNode records what a declaration sets and calls. in is nil for a package-level declaration.
func (p *writerProgram) indexNode(node ast.Node, in *writerFunction) {
	var stack []ast.Node
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.FuncLit:
			for _, field := range x.Type.Params.List {
				for _, name := range field.Names {
					if variable, ok := p.info.Defs[name].(*types.Var); ok {
						p.literalParams[variable] = true
					}
				}
			}
		case *ast.AssignStmt:
			p.recordSets(x.Lhs, x.Rhs, in)
		case *ast.ValueSpec:
			lhs := make([]ast.Expr, len(x.Names))
			for index, name := range x.Names {
				lhs[index] = name
			}
			p.recordSets(lhs, x.Values, in)
		case *ast.CompositeLit:
			for _, element := range x.Elts {
				pair, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := pair.Key.(*ast.Ident)
				if !ok {
					continue
				}
				if field, ok := p.info.Uses[key].(*types.Var); ok && field.IsField() {
					p.fieldSets[field.Origin()] = append(p.fieldSets[field.Origin()], writerValue{value: pair.Value, in: in})
				}
			}
		case *ast.CallExpr:
			if callee, _ := p.callee(x); callee != nil && in != nil {
				p.callers[callee] = append(p.callers[callee], writerCall{call: x, in: in, within: literalWithin(stack)})
			}
		}
		return true
	})
}

// recordSets records what each variable or field of lhs is set to by rhs.
func (p *writerProgram) recordSets(lhs, rhs []ast.Expr, in *writerFunction) {
	for index, target := range lhs {
		var set writerValue
		switch {
		case len(lhs) == len(rhs):
			set = writerValue{value: rhs[index], in: in}
		case len(rhs) == 1:
			set = writerValue{value: rhs[0], index: index, in: in}
		default:
			continue
		}
		switch t := ast.Unparen(target).(type) {
		case *ast.Ident:
			object := p.info.Defs[t]
			if object == nil {
				object = p.info.Uses[t]
			}
			if variable, ok := object.(*types.Var); ok && !variable.IsField() {
				p.assigned[variable] = append(p.assigned[variable], set)
			}
		case *ast.SelectorExpr:
			if selection, ok := p.info.Selections[t]; ok && selection.Kind() == types.FieldVal {
				if field, ok := selection.Obj().(*types.Var); ok {
					p.fieldSets[field.Origin()] = append(p.fieldSets[field.Origin()], set)
				}
			}
		}
	}
}

// literalWithin describes the innermost function literal of stack, the path from a declaration to
// a node, that is handed to a call: the call's function and its first argument where that is a
// string (HandleFunc("/v1/interests/unsubscribe")). It is empty for a node no such literal holds.
func literalWithin(stack []ast.Node) string {
	for index := len(stack) - 2; index > 0; index-- {
		lit, ok := stack[index].(*ast.FuncLit)
		if !ok {
			continue
		}
		call, ok := stack[index-1].(*ast.CallExpr)
		if !ok || !slices.Contains(call.Args, ast.Expr(lit)) {
			return ""
		}
		name := ""
		switch fun := ast.Unparen(call.Fun).(type) {
		case *ast.Ident:
			name = fun.Name
		case *ast.SelectorExpr:
			name = fun.Sel.Name
		}
		if first, ok := call.Args[0].(*ast.BasicLit); ok && first.Kind == token.STRING {
			name += "(" + first.Value + ")"
		}
		return name
	}
	return ""
}

// callee is the function call names, with the expression of its receiver for a method.
func (p *writerProgram) callee(call *ast.CallExpr) (*types.Func, ast.Expr) {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = generic.X
	case *ast.IndexListExpr:
		fun = generic.X
	}
	switch f := fun.(type) {
	case *ast.Ident:
		if fn, ok := p.info.Uses[f].(*types.Func); ok {
			return fn.Origin(), nil
		}
	case *ast.SelectorExpr:
		if selection, ok := p.info.Selections[f]; ok {
			if fn, ok := selection.Obj().(*types.Func); ok && selection.Kind() == types.MethodVal {
				return fn.Origin(), f.X
			}
			return nil, nil
		}
		if fn, ok := p.info.Uses[f.Sel].(*types.Func); ok {
			return fn.Origin(), nil
		}
	}
	return nil, nil
}

// receiverTypeIs reports whether fn is a method of the type named name in the package at path.
func receiverTypeIs(fn *types.Func, path, name string) bool {
	receiver := fn.Signature().Recv()
	if receiver == nil {
		return false
	}
	recv := receiver.Type()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == path && named.Obj().Name() == name
}

// writeHandle is the handle a call writes a bucket through, and whether the call is such a write.
func (p *writerProgram) writeHandle(call *ast.CallExpr) (ast.Expr, bool) {
	fn, recv := p.callee(call)
	if fn == nil || fn.Pkg() == nil {
		return nil, false
	}
	switch fn.Pkg().Path() {
	case writerBusPackage:
		switch fn.Name() {
		case "Put", "PutString", "Create", "Update", "Delete", "Purge", "DeleteAtRead", "DeleteAt":
			return recv, receiverTypeIs(fn, writerBusPackage, "KeyValue")
		}
	case writerKVChunkPackage:
		switch fn.Name() {
		case "Write", "Delete", "Collect":
			if fn.Signature().Recv() == nil && len(call.Args) > 1 {
				return call.Args[1], true
			}
		}
	case "github.com/nats-io/nats.go", "github.com/nats-io/nats.go/jetstream":
		switch fn.Name() {
		case "Put", "PutString", "Create", "Update", "Delete", "Purge":
			return recv, receiverTypeIs(fn, fn.Pkg().Path(), "KeyValue")
		}
	}
	return nil, false
}

// handleOrigin is where a handle comes from: a bucket, a parameter of the function being walked,
// or neither, which why describes.
type handleOrigin struct {
	bucket string
	param  int
	why    string
}

// resolveHandle is where expr, a handle or the watcher that holds one in in's body, comes from:
// result index of it where it answers several.
func (p *writerProgram) resolveHandle(expr ast.Expr, in *writerFunction, index int, seen map[ast.Expr]bool) []handleOrigin {
	expr = ast.Unparen(expr)
	if seen[expr] {
		return nil
	}
	seen[expr] = true
	unknown := func(why string) []handleOrigin {
		return []handleOrigin{{param: -1, why: why + " " + types.ExprString(expr)}}
	}
	switch e := expr.(type) {
	case *ast.Ident:
		object := p.info.Uses[e]
		if object == nil {
			object = p.info.Defs[e]
		}
		if _, ok := object.(*types.Nil); ok {
			// A nil handle or watcher writes nothing: a store with no bucket open answers before
			// any write.
			return nil
		}
		variable, ok := object.(*types.Var)
		if !ok {
			return unknown("the value")
		}
		if param, ok := p.params[variable]; ok {
			if param.in == in {
				return []handleOrigin{{param: param.index}}
			}
			return unknown("a parameter of " + param.in.name + ",")
		}
		if p.literalParams[variable] {
			return unknown("a parameter of a function literal,")
		}
		values := p.assigned[variable]
		if len(values) == 0 {
			return unknown("the variable")
		}
		var origins []handleOrigin
		for _, value := range values {
			origins = append(origins, p.resolveHandle(value.value, value.in, value.index, seen)...)
		}
		return origins
	case *ast.SelectorExpr:
		selection, ok := p.info.Selections[e]
		if !ok || selection.Kind() != types.FieldVal {
			return unknown("the selection")
		}
		if bucket, ok := writerHandleFields[writerFieldName(selection)]; ok {
			return []handleOrigin{{bucket: bucket, param: -1}}
		}
		return unknown("the field " + writerFieldName(selection) + ",")
	case *ast.CallExpr:
		fn, recv := p.callee(e)
		switch {
		case fn == nil:
		case receiverTypeIs(fn, writerKVWatchPackage, "Watcher") && (fn.Name() == "Handle" || fn.Name() == "KV"),
			receiverTypeIs(fn, writerBusPackage, "KeyValue") && (fn.Name() == "Legacy" || fn.Name() == "WatchHandle"):
			return p.resolveHandle(recv, in, 0, seen)
		case p.functions[fn] != nil:
			return p.returnOrigins(p.functions[fn], index, e, in, seen)
		}
		return unknown("the call")
	}
	return unknown("the expression")
}

// returnOrigins is where the result index of call, a call in in's body of the accessor fn, comes
// from: what fn returns there, with a parameter of fn read from call's argument.
func (p *writerProgram) returnOrigins(fn *writerFunction, index int, call *ast.CallExpr, in *writerFunction, seen map[ast.Expr]bool) []handleOrigin {
	var origins []handleOrigin
	ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if index >= len(x.Results) {
				return false
			}
			for _, origin := range p.resolveHandle(x.Results[index], fn, 0, seen) {
				if origin.param >= 0 {
					if origin.param < len(call.Args) {
						origins = append(origins, p.resolveHandle(call.Args[origin.param], in, 0, seen)...)
					}
					continue
				}
				origins = append(origins, origin)
			}
		}
		return true
	})
	return origins
}

// where is node's position as file:line from packages/envoy.
func (p *writerProgram) where(node ast.Node) string {
	position := p.fset.Position(node.Pos())
	path, err := filepath.Rel(p.root, position.Filename)
	if err != nil {
		path = position.Filename
	}
	return filepath.ToSlash(path) + ":" + strconv.Itoa(position.Line)
}

// writerReach is what a function reaches: each bucket it writes, with where one such write is, and
// each of its parameters a handle it writes through comes from.
type writerReach struct {
	buckets map[string]string
	params  map[int]string
}

// writerStep is one write or call of a function of internal/session or internal/store, its
// function literals included: a write's handle origins, or the function a call or a function value
// reaches and the call (nil for a value).
type writerStep struct {
	where   string
	origins []handleOrigin
	callee  *writerFunction
	call    *ast.CallExpr
}

// steps are the writes and calls of each function of internal/session and internal/store, with
// each write through a handle the field table does not hold in problems.
func (p *writerProgram) steps() (map[*writerFunction][]writerStep, []string) {
	steps := map[*writerFunction][]writerStep{}
	var problems []string
	for _, fn := range p.functions {
		if fn.pkg != writerSessionPackage && fn.pkg != writerStorePackage {
			continue
		}
		var stack []ast.Node
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			switch x := n.(type) {
			case *ast.CallExpr:
				if handle, ok := p.writeHandle(x); ok {
					origins := p.resolveHandle(handle, fn, 0, map[ast.Expr]bool{})
					for _, origin := range origins {
						if origin.bucket == "" && origin.param < 0 {
							problems = append(problems, fmt.Sprintf("%s in %s writes through %s, a handle the inventory's table of handles does not hold", p.where(x), fn.name, origin.why))
						}
					}
					steps[fn] = append(steps[fn], writerStep{where: p.where(x), origins: origins})
				}
				if target := p.walkedFunction(p.calleeObject(x)); target != nil {
					steps[fn] = append(steps[fn], writerStep{where: p.where(x), callee: target, call: x})
				}
			case *ast.SelectorExpr:
				if !referencedNotCalled(stack) {
					break
				}
				if selection, ok := p.info.Selections[x]; ok && selection.Kind() == types.MethodVal {
					if target := p.walkedFunction(selection.Obj()); target != nil {
						steps[fn] = append(steps[fn], writerStep{where: p.where(x), callee: target})
					}
				}
			case *ast.Ident:
				if _, selected := stack[len(stack)-2].(*ast.SelectorExpr); selected || !referencedNotCalled(stack) {
					break
				}
				if target := p.walkedFunction(p.info.Uses[x]); target != nil {
					steps[fn] = append(steps[fn], writerStep{where: p.where(x), callee: target})
				}
			}
			return true
		})
	}
	return steps, problems
}

// calleeObject is the function call names, or nil.
func (p *writerProgram) calleeObject(call *ast.CallExpr) types.Object {
	if fn, _ := p.callee(call); fn != nil {
		return fn
	}
	return nil
}

// walkedFunction is the function of internal/session or internal/store object is, or nil.
func (p *writerProgram) walkedFunction(object types.Object) *writerFunction {
	fn, ok := object.(*types.Func)
	if !ok {
		return nil
	}
	target := p.functions[fn.Origin()]
	if target == nil || (target.pkg != writerSessionPackage && target.pkg != writerStorePackage) {
		return nil
	}
	return target
}

// referencedNotCalled reports whether the last node of stack, a function's name or selector, is
// taken as a value rather than called (or instantiated for a call) by its parent.
func referencedNotCalled(stack []ast.Node) bool {
	if len(stack) < 2 {
		return false
	}
	node := stack[len(stack)-1]
	switch parent := stack[len(stack)-2].(type) {
	case *ast.CallExpr:
		return ast.Unparen(parent.Fun) != node
	case *ast.IndexExpr, *ast.IndexListExpr:
		return false
	}
	return true
}

// reach is what each function of internal/session and internal/store reaches through its writes
// and calls; stopAt names the functions whose writes are not followed (the members).
func (p *writerProgram) reach(steps map[*writerFunction][]writerStep, stopAt map[string]bool) (map[*writerFunction]*writerReach, []string) {
	reach := map[*writerFunction]*writerReach{}
	for fn := range steps {
		reach[fn] = &writerReach{buckets: map[string]string{}, params: map[int]string{}}
	}
	for _, fn := range p.functions {
		if reach[fn] == nil {
			reach[fn] = &writerReach{buckets: map[string]string{}, params: map[int]string{}}
		}
	}
	problems := map[string]bool{}
	add := func(r *writerReach, origin handleOrigin, where string) bool {
		switch {
		case origin.bucket != "":
			if _, ok := r.buckets[origin.bucket]; !ok {
				r.buckets[origin.bucket] = where
				return true
			}
		case origin.param >= 0:
			if _, ok := r.params[origin.param]; !ok {
				r.params[origin.param] = where
				return true
			}
		}
		return false
	}
	for changed := true; changed; {
		changed = false
		for fn, list := range steps {
			r := reach[fn]
			for _, step := range list {
				if step.callee == nil {
					for _, origin := range step.origins {
						changed = add(r, origin, step.where) || changed
					}
					continue
				}
				if stopAt[step.callee.name] {
					continue
				}
				callee := reach[step.callee]
				for bucket, where := range callee.buckets {
					changed = add(r, handleOrigin{bucket: bucket, param: -1}, where) || changed
				}
				for param, where := range callee.params {
					if step.call == nil {
						problems[fmt.Sprintf("%s in %s takes %s as a value, whose writes go through its parameter %d (%s), so no handle can be read for them", step.where, fn.name, step.callee.name, param, where)] = true
						continue
					}
					if param >= len(step.call.Args) {
						continue
					}
					for _, origin := range p.resolveHandle(step.call.Args[param], fn, 0, map[ast.Expr]bool{}) {
						if origin.bucket == "" && origin.param < 0 {
							problems[fmt.Sprintf("%s in %s passes %s %s, a handle the inventory's table of handles does not hold, and %s writes through it at %s", step.where, fn.name, step.callee.name, origin.why, step.callee.name, where)] = true
							continue
						}
						changed = add(r, origin, where) || changed
					}
				}
			}
		}
	}
	return reach, slices.Sorted(func(yield func(string) bool) {
		for problem := range problems {
			if !yield(problem) {
				return
			}
		}
	})
}

// writerMember is a member of the inventory: the function, and the parameter, or the field of the
// parameter, its series is passed in (sent is -1 for a member that takes none).
type writerMember struct {
	fn        *types.Func
	sent      int
	sentField string
}

// seriesParam is the parameter of fn its series is passed in: one of type bus.Sent, or a struct
// with such a field.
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
				if types.Identical(field.Type(), p.sent) {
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
		for _, passed := range p.seriesOf(p.seriesArgument(site.call.call, member), site.call.in, 0) {
			if passed.series != row.series {
				origin := ""
				if passed.where != "" {
					origin = " (set at " + passed.where + ")"
				}
				t.Errorf("%s, passing the series %s%s where its row names %s, of the term %s", site.describe(p), passed.series, origin, row.series, row.term)
			}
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

// termBucketWrites observes the bucket subjects themselves, not the code's counters. Each
// subscription has its own atomic count. A write's publish acknowledgement does not show that the
// observer has the write: the server can store and acknowledge a write before it hands the
// observer the write's copy. The server hands on what one connection sends in the order that
// connection sent it, so a snapshot first waits for a mark published on writer, the connection
// the rig's stores write on: the observer reads it after every write writer sent before it, as
// takeoverWire.countAfter reads its mark. A flush and a callback barrier then finish delivery: the
// barrier waits for the callbacks of messages the observer has read.
type termBucketWrites struct {
	conn, writer *nats.Conn
	mark         string
	marks        chan *nats.Msg
	counts       [3]atomic.Int64
}

// observeTermBucketWrites counts each write of writerCheckedBuckets on the test's server; writer
// is the connection the rig's stores send those writes on.
func observeTermBucketWrites(t *testing.T, writer *nats.Conn) *termBucketWrites {
	t.Helper()
	writes := &termBucketWrites{conn: testnats.Connect(t, testnats.URL(t)), writer: writer, mark: "termbucketwrites.mark." + id.New(), marks: make(chan *nats.Msg, 1)}
	if _, err := writes.conn.ChanSubscribe(writes.mark, writes.marks); err != nil {
		t.Fatal(err)
	}
	for index, bucket := range writerCheckedBuckets {
		if _, err := writes.conn.Subscribe("$KV."+bucket+".>", func(*nats.Msg) {
			writes.counts[index].Add(1)
		}); err != nil {
			t.Fatal(err)
		}
	}
	// The server holds every subscription before writer publishes the first mark.
	if err := writes.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	writes.snapshot(t)
	return writes
}

// snapshot is each bucket's count of writes, every write writer sent before the call among them.
func (w *termBucketWrites) snapshot(t *testing.T) [3]int64 {
	t.Helper()
	if err := w.writer.Publish(w.mark, nil); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the bucket-write observation's mark, published on the writer after the writes the snapshot counts", w.marks)
	if err := w.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	if err := w.conn.Barrier(func() { close(done) }); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the bucket-write observation callbacks to finish", done)
	return [3]int64{w.counts[0].Load(), w.counts[1].Load(), w.counts[2].Load()}
}

func termWriteDifference(after, before [3]int64) [3]int64 {
	return [3]int64{after[0] - before[0], after[1] - before[1], after[2] - before[2]}
}

func termWriteTotal(writes [3]int64) int64 { return writes[0] + writes[1] + writes[2] }

// termCounter reads exactly the named series from /metrics. A registered counter with no sample
// is zero; an unregistered counter or a duplicate sample is an invalid observation.
func termCounter(t *testing.T, met *metrics.Registry, name, labels string) int64 {
	t.Helper()
	value, err := readTermCounter(metricsScrape(t, met.Handler()), name, labels)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// readTermCounter parses one series without ending a test, so a callback can report a failed
// observation and return normally to the bucket call waiting for its answer.
func readTermCounter(text, name, labels string) (int64, error) {
	if !strings.Contains(text, "# TYPE "+name+" counter\n") {
		return 0, fmt.Errorf("/metrics has no counter %s", name)
	}
	prefix := name + labels + " "
	var value int64
	found := false
	for line := range strings.Lines(text) {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		if found {
			return 0, fmt.Errorf("/metrics has two samples of %s%s", name, labels)
		}
		found = true
		var err error
		value, err = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, prefix)), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("read %s%s: %w", name, labels, err)
		}
	}
	return value, nil
}

type termWeightRig struct {
	*productionCounterRig
	deps   *listenerDeps
	routes *http.ServeMux
	writes *termBucketWrites
}

func newTermWeightRig(t *testing.T, owns bool) *termWeightRig {
	t.Helper()
	r := &termWeightRig{productionCounterRig: newProductionCounterRig(t, nil)}
	r.deps = r.registrationDeps(t)
	r.routes = http.NewServeMux()
	registerV1Routes(r.routes, r.deps, "test-machine", logging.NewWithWriter("test", io.Discard))
	if owns {
		ownTermWeightRig(t, r)
	}
	r.writes = observeTermBucketWrites(t, r.client.Conn)
	return r
}

func (r *termWeightRig) request(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, httptest.NewRequest(method, path, strings.NewReader(body)))
	if answer.Code != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, path, answer.Code, answer.Body.String())
	}
	return answer
}

func (r *termWeightRig) register(t *testing.T, id string) {
	t.Helper()
	r.request(t, http.MethodPost, "/v1/interests/subscribe",
		consumerRegistration(id, "weights", "notifications.team.weights"))
}

func (r *termWeightRig) claim(t *testing.T, id string) {
	t.Helper()
	r.request(t, http.MethodPost, "/v1/roles/set",
		fmt.Sprintf(`{"session_id":%q,"role":"weights-role"}`, id))
}

func (r *termWeightRig) reapSessions(t *testing.T) {
	t.Helper()
	reaped := r.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
		Known:       r.known,
		KnownWrites: r.counters.KnownSessionReapWrites,
	})
	if reaped != 1 {
		t.Errorf("session reap deleted %d entries, want 1", reaped)
	}
}

// TestTheWritesOfEachPathToTheSessionInterestAndKnownBuckets holds the production check's
// weights to the bucket subjects. Request-weighted rows isolate the entry write: a clean stop's
// delete, a claim's PutClearingGap (with and without takeover), and a session reap's delete.
// Interest and known-record writes of those paths have their own sent-write terms.
//
// Every other writing row is either an unchanged registration, which must write the entry alone,
// or a sent-write term whose weight is one. A chunked reap record must produce several bucket
// writes, not just one increment for the record. A fault-free consumer delete repair must make
// one entry rewrite, and its counter must equal the wrapped handle's compare-and-swaps. The
// role-claim reap and edge role release rows free an actual claim and write none of these three
// buckets. Every row logs its observed writes and counter rise separately.
func TestTheWritesOfEachPathToTheSessionInterestAndKnownBuckets(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"unchanged registration",
		"clean stop",
		"role claim without takeover",
		"role claim with takeover",
		"session reap",
		"reap known write",
		"consumer repair rewrite",
		"interest stop",
		"interest delete",
		"interest chunk collection",
		"known chunk collection",
		"known refresh",
		"edge renewal",
		"edge gap mark set",
		"edge gap mark clear",
		"role-claim reap",
		"edge role release",
	} {
		t.Run(path, func(t *testing.T) {
			runTermWeight(t, path)
		})
	}
}

func runTermWeight(t *testing.T, path string) {
	t.Helper()
	r := newTermWeightRig(t, path == "unchanged registration")
	ctx := testwait.Context(t)
	switch path {
	case "unchanged registration":
		r.register(t, "ses_weights")
		var largest int64
		for heartbeat := range 9 {
			r.stamp.Advance(90 * time.Second)
			before := r.writes.snapshot(t)
			r.register(t, "ses_weights")
			writes := termWriteDifference(r.writes.snapshot(t), before)
			largest = max(largest, termWriteTotal(writes))
			t.Logf("heartbeat %d: sessions=%d interests=%d known_sessions=%d",
				heartbeat+1, writes[0], writes[1], writes[2])
			if writes != ([3]int64{1, 0, 0}) {
				t.Errorf("unchanged registration heartbeat %d writes %v (sessions, interests, known_sessions), want [1 0 0]",
					heartbeat+1, writes)
			}
		}
		t.Logf("largest writes for one unchanged registration: %d; weight 1", largest)

	case "clean stop":
		r.register(t, "ses_weights")
		r.stamp.Advance(time.Minute)
		before := r.writes.snapshot(t)
		r.request(t, http.MethodDelete, "/v1/sessions/ses_weights", "")
		r.deps.consumers.awaitDeletes(ctx)
		writes := termWriteDifference(r.writes.snapshot(t), before)
		t.Logf("clean stop: sessions=%d interests=%d known_sessions=%d; entry delete weight 1", writes[0], writes[1], writes[2])
		if writes[0] != 1 {
			t.Errorf("clean stop writes %d session entries, want 1 delete", writes[0])
		}
		if _, err := r.sessions.Get("ses_weights"); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Errorf("clean stop left a session entry: %v", err)
		}

	case "role claim without takeover", "role claim with takeover":
		r.register(t, "ses_weights")
		if path == "role claim with takeover" {
			r.register(t, "ses_weights_former")
			r.claim(t, "ses_weights_former")
		}
		before := r.writes.snapshot(t)
		r.claim(t, "ses_weights")
		writes := termWriteDifference(r.writes.snapshot(t), before)
		t.Logf("%s: sessions=%d interests=%d known_sessions=%d; entry write weight 1", path, writes[0], writes[1], writes[2])
		if writes[0] != 1 {
			t.Errorf("%s writes %d session entries, want 1 PutClearingGap", path, writes[0])
		}
		holder, err := r.harness.registry.RoleHolder("weights-role")
		if err != nil || holder != "ses_weights" {
			t.Errorf("role holder = %q, %v; want ses_weights", holder, err)
		}

	case "session reap", "reap known write":
		if path == "reap known write" {
			r.seedKnown(t, true)
		}
		id := "ses_weights"
		if path == "reap known write" {
			id = "ses_counter"
		}
		r.stamp.Advance(time.Minute)
		if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatal(err)
		}
		_, gone := r.harness.sessions.Windows()
		r.stamp.Advance(gone + time.Millisecond)
		before := r.writes.snapshot(t)
		countBefore := termCounter(t, r.met, "envoy_known_session_reap_writes_total", "")
		r.reapSessions(t)
		writes := termWriteDifference(r.writes.snapshot(t), before)
		count := termCounter(t, r.met, "envoy_known_session_reap_writes_total", "") - countBefore
		t.Logf("%s: sessions=%d interests=%d known_sessions=%d; reap known counter rise=%d",
			path, writes[0], writes[1], writes[2], count)
		if path == "session reap" {
			if writes[0] != 1 {
				t.Errorf("session reap writes %d session entries, want 1 delete", writes[0])
			}
			return
		}
		if writes[2] <= 1 {
			t.Errorf("reap known write wrote %d known-bucket messages for a chunked record, want more than 1", writes[2])
		}
		if count == 0 {
			t.Error("reap known write counter did not move")
		}
		if count != writes[2] {
			t.Errorf("reap known write counter rose by %d, want %d bucket writes (weight 1 per write)", count, writes[2])
		}
		record, found, err := r.known.Read(ctx, id)
		want := r.start.Add(time.Minute).UnixMilli()
		if err != nil || !found || record.LastSeen != want {
			t.Errorf("reaped known record last_seen = %d, found %t, %v; want %d", record.LastSeen, found, err, want)
		}

	case "consumer repair rewrite":
		r.register(t, "ses_weights")
		entry, err := r.sessions.Get("ses_weights")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.harness.sessions.Delete(ctx, "ses_weights"); err != nil {
			t.Fatal(err)
		}
		var before [3]int64
		var countBefore, sendsBefore int64
		repaired := false
		r.deps.consumers.beforeConsumerDelete = func(id string) {
			if _, err := r.sessions.Put(id, entry.Value()); err != nil {
				t.Fatal(err)
			}
			// The registration above is the race the repair answers. It is not part of the
			// repair rewrite being measured, and uses the unwrapped handle.
			before = r.writes.snapshot(t)
			countBefore = termCounter(t, r.met, "envoy_session_consumer_repair_rewrites_total", "")
			sendsBefore = r.sessionWrites.writes.Load()
		}
		r.deps.consumers.beforeDeleteRepair = func(id string) {
			if _, err := r.deps.consumers.consumers.Info(ctx, id); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Errorf("consumer before repair = %v, want missing", err)
			}
		}
		r.deps.consumers.afterDeleteRepairFence = func(string) { repaired = true }
		if !r.deps.consumers.deleteConsumer(ctx, r.deps, "ses_weights", nil) || !repaired {
			t.Fatal("consumer delete did not reach its repair fence")
		}
		if _, err := r.deps.consumers.consumers.Info(ctx, "ses_weights"); err != nil {
			t.Fatalf("repair did not recreate the consumer: %v", err)
		}
		writes := termWriteDifference(r.writes.snapshot(t), before)
		count := termCounter(t, r.met, "envoy_session_consumer_repair_rewrites_total", "") - countBefore
		sends := r.sessionWrites.writes.Load() - sendsBefore
		t.Logf("consumer repair rewrite: sessions=%d interests=%d known_sessions=%d; compare-and-swaps sent=%d; counter rise=%d",
			writes[0], writes[1], writes[2], sends, count)
		if writes != ([3]int64{1, 0, 0}) {
			t.Errorf("consumer repair rewrite writes %v, want [1 0 0]", writes)
		}
		if count == 0 {
			t.Error("consumer repair rewrite counter did not move")
		}
		if count != sends {
			t.Errorf("consumer repair rewrite counter rose by %d, want %d compare-and-swaps sent", count, sends)
		}

	case "interest stop", "interest delete", "interest chunk collection", "known chunk collection", "known refresh":
		runExistingCounterTerm(t, r, path)

	case "edge renewal", "edge gap mark set", "edge gap mark clear":
		id := "ses_weights"
		if err := r.harness.sessions.Put(id, session.SessionEntry{
			MachineID: "test-machine", SelfSubscribed: true, Projects: []string{"WGT"},
		}); err != nil {
			t.Fatal(err)
		}
		hold := &edgeTopicHold{
			sessionID: id, projects: []string{"WGT"}, logger: logging.NewWithWriter("test", io.Discard),
			checkCounters: r.counters,
		}
		relays := &sessionRelays{
			sessions: r.harness.sessions, logger: hold.logger, clock: clocktest.New(r.start),
			checkCounters: r.counters,
		}
		mark := ""
		if path == "edge gap mark clear" {
			var err error
			mark, err = relays.noteRepositoryGap(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
		}
		kind := map[string]string{"edge renewal": "renewal", "edge gap mark set": "gap_mark_set", "edge gap mark clear": "gap_mark_clear"}[path]
		labels := `{kind="` + kind + `"}`
		countBefore := termCounter(t, r.met, "envoy_edge_session_writes_total", labels)
		before := r.writes.snapshot(t)
		r.stamp.Advance(time.Minute)
		switch path {
		case "edge renewal":
			hold.renewThroughOutage(ctx, r.harness.sessions, "test-machine")
		case "edge gap mark set":
			var err error
			mark, err = relays.noteRepositoryGap(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
		case "edge gap mark clear":
			relays.repositoryGapSent(ctx, id, mark)
		}
		writes := termWriteDifference(r.writes.snapshot(t), before)
		count := termCounter(t, r.met, "envoy_edge_session_writes_total", labels) - countBefore
		t.Logf("%s: sessions=%d interests=%d known_sessions=%d; counter rise=%d", path, writes[0], writes[1], writes[2], count)
		if writes != ([3]int64{1, 0, 0}) {
			t.Errorf("%s writes %v, want [1 0 0] for one send", path, writes)
		}
		if count == 0 {
			t.Errorf("%s counter did not move", path)
		}
		if count != writes[0] {
			t.Errorf("%s counter rose by %d, want %d session-bucket writes (weight 1 per send)", path, count, writes[0])
		}

	case "role-claim reap", "edge role release":
		r.register(t, "ses_weights")
		r.claim(t, "ses_weights")
		before := r.writes.snapshot(t)
		if path == "role-claim reap" {
			live, _ := r.harness.sessions.Windows()
			r.stamp.Advance(2 * live)
			sweep, err := r.harness.registry.ReapRoleClaims(ctx, func(string) bool { return false }, r.harness.sessions.TTL(), live)
			if err != nil || sweep.Reaped != 1 {
				t.Fatalf("role-claim reap = %+v, %v; want one freed claim", sweep, err)
			}
		} else {
			hold := &edgeTopicHold{sessionID: "ses_weights", projects: []string{"WGT"}, logger: logging.NewWithWriter("test", io.Discard)}
			released, err := hold.releaseRefusedRoles(ctx, r.harness.registry)
			if err != nil || !slices.Equal(released, []string{"weights-role"}) {
				t.Fatalf("edge role release = %v, %v; want weights-role released", released, err)
			}
		}
		writes := termWriteDifference(r.writes.snapshot(t), before)
		t.Logf("%s: sessions=%d interests=%d known_sessions=%d; weight 0", path, writes[0], writes[1], writes[2])
		if writes != ([3]int64{}) {
			t.Errorf("%s writes %v, want [0 0 0]", path, writes)
		}

	default:
		t.Fatalf("no weight row for %s", path)
	}
}

// runExistingCounterTerm drives the five store-owned sent-write terms with the counter test's
// fixtures. A chunked rewrite has several writes, each with weight one; the chunk-collection rows
// delete one orphan and the delete row deletes a head and its chunks.
func runExistingCounterTerm(t *testing.T, r *termWeightRig, path string) {
	t.Helper()
	counter := map[string]string{
		"interest stop":             "envoy_interest_reaper_stopped_total",
		"interest delete":           "envoy_interest_reaper_deleted_total",
		"interest chunk collection": "envoy_interest_chunks_collected_total",
		"known chunk collection":    "envoy_known_session_chunks_collected_total",
		"known refresh":             "envoy_known_session_refreshes_total",
	}[path]
	switch path {
	case "interest stop", "interest delete":
		r.seedInterest(t, true)
	case "known refresh":
		r.seedKnown(t, true)
	case "interest chunk collection":
		r.seedOrphan(t, false)
	case "known chunk collection":
		r.seedOrphan(t, true)
	}
	countBefore := termCounter(t, r.met, counter, "")
	before := r.writes.snapshot(t)
	switch path {
	case "interest stop":
		r.stamp.Advance(store.InterestReapAllowance(store.InterestReapGrace) + time.Millisecond)
		r.reap(t)
	case "interest delete":
		r.stamp.Advance(store.InterestReapAllowance(store.StoppedInterestRetention) + time.Millisecond)
		r.reap(t)
	case "interest chunk collection":
		r.interestLoop(t)
		r.interestTimers.AwaitArmedAt(t, "the interest collection to finish", r.interestTimers.Now().Add(time.Hour))
	case "known chunk collection":
		r.knownPass(t)
	case "known refresh":
		r.stamp.Advance(25 * time.Hour)
		r.knownPass(t)
	}
	writes := termWriteDifference(r.writes.snapshot(t), before)
	count := termCounter(t, r.met, counter, "") - countBefore
	t.Logf("%s: sessions=%d interests=%d known_sessions=%d; %s rise=%d", path, writes[0], writes[1], writes[2], counter, count)
	if termWriteTotal(writes) == 0 {
		t.Errorf("%s made no bucket write, want an occurrence to measure", path)
	}
	if count != termWriteTotal(writes) {
		t.Errorf("%s counter rose by %d, want %d bucket writes (weight 1 per write)", path, count, termWriteTotal(writes))
	}
}
