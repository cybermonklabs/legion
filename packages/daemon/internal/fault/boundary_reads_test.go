package fault_test

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	daemonModule     = "github.com/sjawhar/legion/daemon"
	faultPath        = daemonModule + "/internal/fault"
	pgconnPath       = "github.com/jackc/pgx/v5/pgconn"
	pgerrcodePath    = "github.com/jackc/pgerrcode"
	unixPath         = "golang.org/x/sys/unix"
	kubeErrorsPath   = "k8s.io/apimachinery/pkg/api/errors"
	metaV1Path       = "k8s.io/apimachinery/pkg/apis/meta/v1"
	natsPath         = "github.com/nats-io/nats.go"
	listenerWirePath = "github.com/sjawhar/envoy/listenerwire"
)

// boundaryRead is one decision input, at the identifier that reads it.
type boundaryRead struct {
	pos  token.Pos
	name string
}

// boundaryChecks has one row per policy. New boundaries add a row, not a new
// package walk. Each row names an input by its type or declaration, not by the
// spelling of its import or of a local variable that holds it.
var boundaryChecks = []struct {
	name   string
	read   func(*types.Info, ast.Node) []boundaryRead
	exempt func(*types.Info, []ast.Node, boundaryRead, procRoots) bool
}{
	{name: "PostgreSQL", read: postgresReads},
	{name: "/proc", read: procReads, exempt: exemptProcRead},
	{name: "provider", read: providerReads},
	{name: "Kubernetes", read: kubernetesReads},
	{name: "NATS", read: natsReads},
	{name: "Envoy", read: envoyReads, exempt: exemptEnvoyRead},
}

// TestNoCodeOutsideABoundaryPolicyReadsItsCodes checks every daemon package in
// the current build against the compiler's export data (decision_senders_test.go).
// The planted package is checked from source by the same code as the real ones.
func TestNoCodeOutsideABoundaryPolicyReadsItsCodes(t *testing.T) {
	t.Parallel()
	inventory, err := daemonInventoryOnce()
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	imports := importer.ForCompiler(fset, "gc", inventory.lookup)
	t.Run("planted field read", func(t *testing.T) {
		checkPlantedBoundaryReads(t, fset, imports, "internal/supervise/planted_claim_write.go", `package supervise
import (
    "errors"
    sys "syscall"
    pg "github.com/jackc/pgx/v5/pgconn"
    "golang.org/x/sys/unix"
    "github.com/sjawhar/legion/daemon/internal/claim"
)
func plantedClaimWrite(e *pg.PgError, err error, r claim.TurnOutcomeRequest) bool {
    var connected *pg.ConnectError
    e.Code = "write only"
    r.HTTPStatus = 503
    _ = unix.ENOENT // no decision
    carriedStatus := r.HTTPStatus // transport, not a decision
    _ = carriedStatus
    if e.Code == "28P01" || errors.As(err, &connected) || pg.SafeToRetry(err) { return true }
    switch e.Code { case "57P01": return true }
    switch err { case unix.ECHILD: return true }
    switch int((r.HTTPStatus)) { case 500: return true }
    return errors.Is(err, sys.ESRCH) || err == unix.EPERM || r.HTTPStatus == 429
}
`, []plantedBoundaryRead{
			{16, " PostgreSQL: pgconn.PgError.Code"},
			{16, " PostgreSQL: pgconn.ConnectError"},
			{16, " PostgreSQL: pgconn.SafeToRetry"},
			{17, " PostgreSQL: pgconn.PgError.Code"},
			{18, " /proc: unix.ECHILD"},
			{19, " provider: claim.TurnOutcomeRequest.HTTPStatus"},
			{20, " /proc: syscall.ESRCH"},
			{20, " /proc: unix.EPERM"},
			{20, " provider: claim.TurnOutcomeRequest.HTTPStatus"},
		})
	})
	t.Run("planted proc reads", func(t *testing.T) {
		checkPlantedBoundaryReads(t, fset, imports, "internal/supervise/planted_proc.go", `package supervise
import (
    "errors"
    "fmt"
    file "io/fs"
    system "os"
    "path/filepath"
)
const proc = "/proc"
func plantedProcRead(pid int) bool {
    _, err := system.ReadFile(filepath.Join(proc, fmt.Sprint(pid), "stat"))
    _ = file.ErrPermission // transport, not a decision
    return errors.Is(err, file.ErrNotExist) || err == system.ErrNotExist ||
        system.IsNotExist(err) || errors.Is(err, file.ErrPermission) ||
        err != system.ErrPermission || system.IsPermission(err)
}
func plantedHomeRead() bool {
    path := filepath.Join(system.Getenv("HOME"), ".legion")
    f, err := system.Open(path)
    if err == nil {
        f.Close()
    }
    return errors.Is(err, file.ErrNotExist)
}
`, []plantedBoundaryRead{
			{13, " /proc: fs.ErrNotExist"},
			{13, " /proc: os.ErrNotExist"},
			{14, " /proc: os.IsNotExist"},
			{14, " /proc: fs.ErrPermission"},
			{15, " /proc: os.ErrPermission"},
			{15, " /proc: os.IsPermission"},
		})
	})
	t.Run("planted SQLState uses", func(t *testing.T) {
		checkPlantedBoundaryReads(t, fset, imports, "internal/supervise/planted_sqlstate.go", `package supervise
import (
    "fmt"
    "log"
    "github.com/sjawhar/legion/daemon/internal/fault"
)
func plantedSQLStateDecision(err error) bool {
    switch string(fault.SQLState(err)) {
    case "28P01":
        return true
    }
    return "" != (fault.SQLState(err))
}
func plantedSQLStateText(err error) string {
    log.Print(fault.SQLState(err))
    _ = fmt.Sprintf("SQLSTATE %s", fault.SQLState(err))
    _ = "SQLSTATE " + fault.SQLState(err)
    return fault.SQLState(err)
}
`, []plantedBoundaryRead{
			{8, " PostgreSQL: fault.SQLState"},
			{12, " PostgreSQL: fault.SQLState"},
		})
	})
	t.Run("planted Kubernetes, NATS and Envoy decisions", func(t *testing.T) {
		checkPlantedBoundaryReads(t, fset, imports, "internal/notify/planted_listener.go", `package notify
import (
    "errors"
    web "net/http"
    bus "github.com/nats-io/nats.go"
    js "github.com/nats-io/nats.go/jetstream"
    "github.com/sjawhar/envoy/listenerwire"
    kube "k8s.io/apimachinery/pkg/api/errors"
    meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)
func planted(err error, status meta.Status, reply *web.Response) bool {
    status.Reason = ""
    _ = reply.StatusCode
    _ = bus.ErrNoServers
    if kube.IsNotFound(err) || kube.ReasonForError(err) == status.Reason { return true }
    if errors.Is(err, bus.ErrNoServers) || err == js.ErrConsumerNotFound { return true }
    if int(reply.StatusCode) == 404 { return true }
    switch reply.StatusCode { case 200: return true }
    if code := reply.StatusCode; code == web.StatusAccepted { return true }
    if listenerwire.Outage(reply.StatusCode) { return true }
    return false
}
`, []plantedBoundaryRead{
			{15, " Kubernetes: errors.IsNotFound"},
			{15, " Kubernetes: errors.ReasonForError"},
			{15, " Kubernetes: v1.Status.Reason"},
			{16, " NATS: nats.ErrNoServers"},
			{16, " NATS: jetstream.ErrConsumerNotFound"},
			{17, " Envoy: http.Response.StatusCode"},
			{18, " Envoy: http.Response.StatusCode"},
			{19, " Envoy: http.StatusAccepted"},
			{20, " Envoy: listenerwire.Outage"},
		})
	})
	t.Run("planted boot role lookup decisions", func(t *testing.T) {
		checkPlantedBoundaryReads(t, fset, imports, "internal/daemon/planted_boot.go", `package daemon
import (
    "errors"
    "github.com/sjawhar/legion/daemon/internal/notify"
)
func planted(err error) bool {
    var outage *notify.RoleLookupOutage
    if errors.As(err, &outage) { switch outage.Status { case 429, 503: return true } }
    var refused *notify.RoleLookupRefused
    return errors.As(err, &refused) && refused.Status == 500
}
`, []plantedBoundaryRead{
			{8, " Envoy: notify.RoleLookupOutage.Status"},
			{10, " Envoy: notify.RoleLookupRefused.Status"},
		})
	})

	rows, errs := inventory.reads(t, fset)
	for _, err := range errs {
		t.Errorf("%v", err)
	}
	if len(rows) != 0 {
		t.Errorf("%d reads outside the boundary policies:\n%s", len(rows), strings.Join(rows, "\n"))
	}
}

// daemonInventory is the daemon module's packages that the boundary inventory reads, and the
// compiler's types of what they import (daemonInventoryOnce).
type daemonInventory struct {
	// root is the daemon module's directory in the checkout: under Bazel the test runs in its
	// runfiles, which hold no module (testcheckout).
	root string
	// packages is each package of the module that no exemption covers (exemptBoundaryPackage),
	// sorted by import path (testtypes.ModulePackages, which lists them as `go list ./...` does
	// and runs no go command).
	packages []daemonPackage
	// lookup opens the compiler's types of each package those packages import and of each
	// package a planted file imports (plantedImports), through testtypes.CompiledDependencies:
	// under Bazel every package fault_export_data holds, under go test the go command's build
	// cache, where it names no package of the module that nothing imports, cmd/legion and the
	// test helpers among them, since no check reads their own types and the go command would
	// build each of them for nothing.
	lookup importer.Lookup
}

// daemonPackage is one package of the daemon module, by its import path and its directory.
type daemonPackage struct{ path, dir string }

// plantedImports is each package a planted file of the inventory tests imports, which the lookup
// holds beside the module's own imports.
var plantedImports = []string{
	"errors", "fmt", "io/fs", "log", "os", "path/filepath", "strconv", "syscall",
	pgconnPath, unixPath, daemonModule + "/internal/claim", faultPath,
}

// daemonInventoryOnce lists the daemon module and opens the compiled types of what it imports
// once for the test binary: both inventory tests read it.
var daemonInventoryOnce = sync.OnceValues(listDaemonInventory)

func listDaemonInventory() (daemonInventory, error) {
	dir, err := testcheckout.Find()
	if err != nil {
		return daemonInventory{}, err
	}
	inv := daemonInventory{root: filepath.Join(dir, "..", "..")}
	listed, err := testtypes.ModulePackages(daemonModule, inv.root)
	if err != nil {
		return daemonInventory{}, fmt.Errorf("list daemon packages: %w", err)
	}
	// plant-modproof: print what the inventory lists, the modules go.work names, each listed
	// package inside one of those modules, and whether the manifest holds stockgit's export data.
	{
		repo := filepath.Join(inv.root, "..", "..")
		for _, pkg := range listed {
			fmt.Fprintf(os.Stderr, "plant-inventory: %s %s\n", pkg.Path, pkg.Dir)
		}
		work, werr := os.ReadFile(filepath.Join(repo, "go.work"))
		if werr != nil {
			fmt.Fprintf(os.Stderr, "plant-go.work: missing (%v)\n", werr)
		}
		var modules []string
		inUse := false
		for _, line := range strings.Split(string(work), "\n") {
			line = strings.TrimSpace(line)
			switch {
			case line == "use (":
				inUse = true
			case inUse && line == ")":
				inUse = false
			case inUse && line != "" && !strings.HasPrefix(line, "//"):
				modules = append(modules, filepath.Clean(filepath.Join(repo, line)))
			}
		}
		daemon, _ := filepath.Abs(inv.root)
		nested := 0
		for _, module := range modules {
			abs, _ := filepath.Abs(module)
			fmt.Fprintf(os.Stderr, "plant-module: %s\n", abs)
			if abs == daemon {
				continue
			}
			for _, pkg := range listed {
				dir, _ := filepath.Abs(pkg.Dir)
				if dir == abs || strings.HasPrefix(dir, abs+string(filepath.Separator)) {
					nested++
					fmt.Fprintf(os.Stderr, "plant-nested-listed: %s (module %s)\n", pkg.Path, abs)
				}
			}
		}
		fmt.Fprintf(os.Stderr, "plant-nested-listed-count: %d of %d modules, go.work read: %t\n", nested, len(modules), werr == nil)
		manifest, merr := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("LEGION_TEST_GO_EXPORT_DATA")))
		fmt.Fprintf(os.Stderr, "plant-manifest-stockgit: %t (read error: %v)\n", strings.Contains(string(manifest), "\"github.com/cybermonklabs/legion/packages/daemon/stockgit\""), merr)
	}
	imports := map[string]bool{}
	for _, path := range plantedImports {
		imports[path] = true
	}
	for _, pkg := range listed {
		if exemptBoundaryPackage(pkg.Path) {
			continue
		}
		inv.packages = append(inv.packages, daemonPackage{path: pkg.Path, dir: pkg.Dir})
		for _, path := range pkg.Imports {
			if path != "C" {
				imports[path] = true
			}
		}
	}
	inv.lookup, err = testtypes.CompiledDependencies(slices.Sorted(maps.Keys(imports))...)
	return inv, err
}

// reads type-checks each package of the inventory and answers the boundary reads of each, in the
// inventory's order, and why each package that did not check did not. GOMAXPROCS workers check
// packages beside each other, each through an importer of its own over the one lookup, since the
// gc importer keeps the packages it has imported in a map that no lock guards. The check fails t
// where the workers have not checked every package by the end of checkSpan.
func (inv daemonInventory) reads(t *testing.T, fset *token.FileSet) (rows []string, errs []error) {
	type result struct {
		rows []string
		err  error
	}
	results := make([]result, len(inv.packages))
	next := make(chan int)
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			imports := importer.ForCompiler(fset, "gc", inv.lookup)
			for i := range next {
				pkg, err := testtypes.CheckPackage(fset, imports, inv.packages[i].path, inv.packages[i].dir)
				if err != nil {
					results[i].err = err
					continue
				}
				results[i].rows = readBoundaryCodes(fset, inv.root, pkg)
			}
		})
	}
	testwait.Returns(t, "the workers to type-check every package of the inventory", func() {
		for i := range inv.packages {
			next <- i
		}
		close(next)
		workers.Wait()
	}, checkSpan)
	for _, r := range results {
		if r.err != nil {
			errs = append(errs, r.err)
		}
		rows = append(rows, r.rows...)
	}
	return rows, errs
}

// checkSpan bounds reads' type-check of every daemon package: pure CPU over the whole module,
// which on a loaded machine, or one with few CPUs for its GOMAXPROCS workers, takes minutes.
const checkSpan = testwait.Span(15 * time.Minute)

type plantedBoundaryRead struct {
	line int
	text string
}

func checkPlantedBoundaryReads(t *testing.T, fset *token.FileSet, imports types.Importer, file, source string, want []plantedBoundaryRead) {
	t.Helper()
	f, err := parser.ParseFile(fset, file, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	path := daemonModule + "/" + filepath.ToSlash(filepath.Dir(file))
	pkg, err := testtypes.CheckFiles(fset, imports, path, []*ast.File{f})
	if err != nil {
		t.Fatal(err)
	}
	rows := readBoundaryCodes(fset, ".", pkg)
	for _, read := range want {
		prefix := fmt.Sprintf("%s %s:%d:", path, file, read.line)
		i := slices.IndexFunc(rows, func(row string) bool {
			return strings.HasPrefix(row, prefix) && strings.Contains(row, read.text)
		})
		if i < 0 {
			t.Errorf("no planted read at %s containing %q", prefix, read.text)
			continue
		}
		rows[i] = "" // Consume this row so it cannot satisfy another expectation.
	}
	for _, row := range rows {
		if row != "" {
			t.Errorf("unexpected planted read: %s", row)
		}
	}
}

// These support packages build test inputs, not daemon decisions. They have
// non-test Go files so tests in several packages can share them. The fault
// package itself owns the boundary code reads.
func exemptBoundaryPackage(path string) bool {
	for _, prefix := range []string{"internal/test", "internal/fixture"} {
		if strings.HasPrefix(path, daemonModule+"/"+prefix) {
			return true
		}
	}
	for _, name := range []string{"internal/apifixture", "internal/githubtest", "internal/fault"} {
		full := daemonModule + "/" + name
		if path == full || strings.HasPrefix(path, full+"/") {
			return true
		}
	}
	return false
}

// ENOENT, EACCES and EPERM also describe file operations. The type checker
// cannot tell which path an error came from without following its data flow.
// Exempt only these audited functions, and only for those three errnos.
// ESRCH and ECHILD are process-only even in an exempt function.
var fileErrnoFunctions = map[string]string{
	daemonModule + "/cmd/legion.deniedRead":                           "read faccessat's answer for a path the pane user may not read",
	daemonModule + "/cmd/legion.openSessionFileBeneath":               "open a session file on the tree volume",
	daemonModule + "/cmd/legion.wrapperStartFailure":                  "report a missing executable or interpreter from exec",
	daemonModule + "/internal/launcher.prepareRoleNamespace":          "open the optional test database log",
	daemonModule + "/internal/launcher.mountPointBeneath":             "make a missing file or directory for a mount point",
	"(*" + daemonModule + "/internal/launcher.treeRemoval).remove":    "unlink or reopen a volume entry that may already be gone",
	"(*" + daemonModule + "/internal/launcher.treeRemoval).removeDir": "unlink a directory that may already be gone",
	daemonModule + "/internal/paneuser.cloneBelow":                    "stat a state-directory clone's .git with no link followed",
	daemonModule + "/internal/paneuser.directoryBelow":                "stat a state-directory entry removed since its directory was read",
	daemonModule + "/internal/paneuser.makeDirOnce":                   "stat a directory's name before making it",
	daemonModule + "/internal/paneuser.renameNoFollow":                "stat a name before a rename replaces it",
	daemonModule + "/internal/rolefile.RenameUnlessThere":             "stat a rename's destination before taking it",
	"(*" + daemonModule + "/internal/rolefile.walk).removeAt":         "unlink an entry or try removing it as a directory",
	daemonModule + "/internal/workspace.removeCheckoutMarker":         "unlink an optional checkout marker",
}

func exemptProcRead(info *types.Info, stack []ast.Node, read boundaryRead, roots procRoots) bool {
	pkg, code, _ := strings.Cut(read.name, ".")
	if pkg == "fs" || pkg == "os" {
		return !inProcReader(info, stack, roots)
	}
	switch code {
	case "ENOENT", "EACCES", "EPERM":
		fn := enclosingFunc(info, stack)
		return fn != nil && fileErrnoFunctions[fn.FullName()] != ""
	}
	return false
}

func enclosingFunc(info *types.Info, stack []ast.Node) *types.Func {
	for _, parent := range stack {
		if decl, ok := parent.(*ast.FuncDecl); ok {
			fn, _ := info.Defs[decl.Name].(*types.Func)
			return fn
		}
	}
	return nil
}

// These readers receive the proc root or PID directory rather than naming it.
// Each checks an error from a process read, not from a file on another volume.
var procReaderFunctions = map[string]string{
	daemonModule + "/internal/memoryguard.Scan":                       "read the process identity under the supplied proc root",
	daemonModule + "/internal/memoryguard.unreadOrEnded":              "handle the failed exe or ns/pid read and reread stat",
	daemonModule + "/internal/memoryguard.endedSince":                 "reread stat in the supplied PID directory",
	"(*" + daemonModule + "/internal/memoryguard.Guard).startedSince": "read the new process identity under the guard's proc root",
	"(*" + daemonModule + "/internal/memoryguard.Guard).assess":       "read the process smaps under the guard's proc root",
}

// A proc reader names a proc path, uses a variable or parameter that holds one,
// or is listed in procReaderFunctions. This is a clue, not error data flow:
// audit matches for ordinary file operations.
func inProcReader(info *types.Info, stack []ast.Node, roots procRoots) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch fn := stack[i].(type) {
		case *ast.FuncDecl:
			obj, _ := info.Defs[fn.Name].(*types.Func)
			return obj != nil && procReaderFunctions[obj.FullName()] != "" || hasProcPath(info, fn.Body, roots)
		case *ast.FuncLit:
			return hasProcPath(info, fn.Body, roots)
		}
	}
	return false
}

func hasProcPath(info *types.Info, body *ast.BlockStmt, roots procRoots) bool {
	for n := range ast.Preorder(body) {
		if expr, ok := n.(ast.Expr); ok && roots.hasPath(info, expr) {
			return true
		}
	}
	return false
}

// readBoundaryCodes reports each read in source order. Assignment targets and
// literal field keys are writes, not reads. A compound assignment is both.
func readBoundaryCodes(fset *token.FileSet, root string, pkg *testtypes.Package) []string {
	var rows []string
	roots := passedProcRoots(pkg)
	for _, f := range pkg.Files {
		writes := map[ast.Expr]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if n.Tok == token.ASSIGN {
					for _, x := range n.Lhs {
						writes[ast.Unparen(x)] = true
					}
				}
			case *ast.RangeStmt:
				if n.Tok == token.ASSIGN {
					for _, x := range []ast.Expr{n.Key, n.Value} {
						if x != nil {
							writes[ast.Unparen(x)] = true
						}
					}
				}
			case *ast.CallExpr:
				// A structured log copies the raw answer without judging it.
				if fn, ok := objectOf(pkg.Info, n.Fun).(*types.Func); ok && fn.FullName() == "(*log/slog.Logger).Info" {
					for _, arg := range n.Args {
						writes[ast.Unparen(arg)] = true
					}
				}
			}
			return true
		})
		copies, copiedAt := copiedBoundaryCodes(pkg.Info, f)
		type site struct {
			boundary string
			boundaryRead
		}
		var sites []site
		ast.PreorderStack(f, nil, func(n ast.Node, stack []ast.Node) bool {
			if x, ok := n.(ast.Expr); ok && writes[x] {
				return true // still visit the expression's operands
			}
			record := func(boundary string, r boundaryRead, exempt func(*types.Info, []ast.Node, boundaryRead, procRoots) bool) {
				if exempt == nil || !exempt(pkg.Info, stack, r, roots) {
					sites = append(sites, site{boundary, r})
				}
			}
			for _, check := range boundaryChecks {
				for _, r := range check.read(pkg.Info, n) {
					if !copiedAt[r.pos] {
						record(check.name, r, check.exempt)
					}
				}
			}
			for _, operand := range copiedCodeOperands(pkg.Info, n) {
				id, _ := boundaryOperand(pkg.Info, operand.expr).(*ast.Ident)
				for _, code := range copies[id] {
					if operand.procOnly && code.boundary != "/proc" {
						continue
					}
					r := boundaryRead{id.Pos(), code.name}
					if code.boundary == "/proc" {
						record(code.boundary, r, exemptProcRead)
					} else {
						record(code.boundary, r, nil)
					}
				}
			}
			return true
		})
		slices.SortStableFunc(sites, func(a, b site) int {
			if a.pos == b.pos {
				return strings.Compare(a.name, b.name)
			}
			return int(a.pos - b.pos)
		})
		for _, s := range sites {
			p := fset.Position(s.pos)
			if rel, err := filepath.Rel(root, p.Filename); err == nil {
				p.Filename = rel
			}
			rows = append(rows, pkg.Types.Path()+" "+p.String()+" "+s.boundary+": "+s.name)
		}
	}
	return rows
}

// postgresReads checks PgError fields and SQLState calls, the pgconn retry
// predicate, ConnectError type tests, pgerrcode constants, and comparisons of
// the fault.SQLState result. The latter helper can still supply text or records.
func postgresReads(info *types.Info, n ast.Node) []boundaryRead {
	if x, ok := n.(ast.Expr); ok {
		if r, ok := postgresCode(info, x); ok {
			return []boundaryRead{r}
		}
	}
	switch n := n.(type) {
	case *ast.Ident:
		obj := info.Uses[n]
		if isFunc(obj, pgconnPath, "SafeToRetry") {
			return []boundaryRead{{n.Pos(), "pgconn.SafeToRetry"}}
		}
	case *ast.CallExpr:
		fn := objectOf(info, n.Fun)
		if isFunc(fn, "errors", "As") && len(n.Args) == 2 {
			if ptr, ok := types.Unalias(info.TypeOf(n.Args[1])).(*types.Pointer); ok && isConnectError(ptr.Elem()) {
				return []boundaryRead{{n.Args[1].Pos(), "pgconn.ConnectError"}}
			}
		}
	case *ast.IndexExpr:
		if isFunc(objectOf(info, n.X), "errors", "AsType") && isConnectError(info.TypeOf(n.Index)) {
			return []boundaryRead{{n.Index.Pos(), "pgconn.ConnectError"}}
		}
	case *ast.TypeAssertExpr:
		if n.Type != nil && isConnectError(info.TypeOf(n.Type)) {
			return []boundaryRead{{n.Type.Pos(), "pgconn.ConnectError"}}
		}
	case *ast.CaseClause:
		var found []boundaryRead
		for _, expr := range n.List {
			if tv := info.Types[expr]; tv.IsType() && isConnectError(tv.Type) {
				found = append(found, boundaryRead{expr.Pos(), "pgconn.ConnectError"})
			}
		}
		return found
	case *ast.BinaryExpr, *ast.SwitchStmt:
		if binary, ok := n.(*ast.BinaryExpr); ok && binary.Op != token.EQL && binary.Op != token.NEQ {
			return nil
		}
		var found []boundaryRead
		for _, expr := range comparedOperands(n) {
			if r, ok := sqlStateHelperCode(info, boundaryOperand(info, expr)); ok {
				found = append(found, r)
			}
		}
		return found
	}
	return nil
}

func postgresCode(info *types.Info, x ast.Expr) (boundaryRead, bool) {
	switch n := x.(type) {
	case *ast.SelectorExpr:
		if f := selectedField(info, n); f != nil && inPackage(f, pgconnPath) && fieldOf(info, n, pgconnPath, "PgError") {
			switch f.Name() {
			case "Code", "Severity", "SeverityUnlocalized":
				return boundaryRead{n.Sel.Pos(), "pgconn.PgError." + f.Name()}, true
			}
		}
		// The direct walk visits the selector's identifier, which names the constant.
	case *ast.Ident:
		if obj, ok := info.Uses[n].(*types.Const); ok && inPackage(obj, pgerrcodePath) {
			return boundaryRead{n.Pos(), "pgerrcode." + obj.Name()}, true
		}
	case *ast.CallExpr:
		if fn, ok := objectOf(info, n.Fun).(*types.Func); ok && isFunc(fn, pgconnPath, "SQLState") {
			if recv := fn.Signature().Recv(); recv != nil && pointsTo(recv.Type(), pgconnPath, "PgError") {
				return boundaryRead{identifierPos(n.Fun), "pgconn.PgError.SQLState"}, true
			}
		}
	}
	return boundaryRead{}, false
}

func sqlStateHelperCode(info *types.Info, x ast.Expr) (boundaryRead, bool) {
	if call, ok := x.(*ast.CallExpr); ok && isFunc(objectOf(info, call.Fun), faultPath, "SQLState") {
		return boundaryRead{identifierPos(call.Fun), "fault.SQLState"}, true
	}
	return boundaryRead{}, false
}

func isConnectError(typ types.Type) bool {
	return pointsTo(typ, pgconnPath, "ConnectError")
}

func pointsTo(typ types.Type, path, name string) bool {
	ptr, ok := types.Unalias(typ).(*types.Pointer)
	return ok && namedType(ptr.Elem(), path, name)
}

// comparedOperands returns the explicit inputs of comparisons and expression
// switches. A condition in a tagless switch is visited as its own expression.
func comparedOperands(n ast.Node) []ast.Expr {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		switch n.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			return []ast.Expr{n.X, n.Y}
		}
	case *ast.SwitchStmt:
		if n.Tag != nil {
			return []ast.Expr{n.Tag}
		}
	case *ast.CaseClause:
		return n.List
	}
	return nil
}

// boundaryOperand unwraps parentheses and explicit type conversions. It
// leaves function calls intact, not their inputs.
func boundaryOperand(info *types.Info, expr ast.Expr) ast.Expr {
	x := ast.Unparen(expr)
	for call, ok := x.(*ast.CallExpr); ok && len(call.Args) == 1 && info.Types[call.Fun].IsType(); call, ok = x.(*ast.CallExpr) {
		x = ast.Unparen(call.Args[0])
	}
	return x
}

// procReads checks errno and file sentinels used as decision inputs, not as
// values to carry onward. exemptProcRead limits the file sentinels to proc readers.
func procReads(info *types.Info, n ast.Node) []boundaryRead {
	exprs := comparedOperands(n)
	errorsIs := false
	if call, ok := n.(*ast.CallExpr); ok {
		obj := objectOf(info, call.Fun)
		switch {
		case isFunc(obj, "errors", "Is"):
			exprs, errorsIs = call.Args, true
		case isFunc(obj, "os", "IsNotExist"), isFunc(obj, "os", "IsPermission"):
			return []boundaryRead{{identifierPos(call.Fun), "os." + obj.Name()}}
		}
	}
	var found []boundaryRead
	for i, x := range exprs {
		if r, ok := procCode(info, boundaryOperand(info, x), !errorsIs || i == 1); ok {
			found = append(found, r)
		}
	}
	return found
}

func procCode(info *types.Info, x ast.Expr, allowFileSentinel bool) (boundaryRead, bool) {
	switch obj := objectOf(info, x).(type) {
	case *types.Const:
		if inPackage(obj, "syscall") || inPackage(obj, unixPath) {
			switch obj.Name() {
			case "EACCES", "ESRCH", "EPERM", "ENOENT", "ECHILD":
				return boundaryRead{identifierPos(x), obj.Pkg().Name() + "." + obj.Name()}, true
			}
		}
	case *types.Var:
		if allowFileSentinel && (inPackage(obj, "io/fs") || inPackage(obj, "os")) {
			switch obj.Name() {
			case "ErrNotExist", "ErrPermission":
				return boundaryRead{identifierPos(x), obj.Pkg().Name() + "." + obj.Name()}, true
			}
		}
	}
	return boundaryRead{}, false
}

// providerReads flags comparisons and switches on an outcome field. Passing
// the raw status onward to the policy or a log does not judge it.
func providerReads(info *types.Info, n ast.Node) []boundaryRead {
	var found []boundaryRead
	for _, expr := range comparedOperands(n) {
		if read, ok := providerStatusField(info, boundaryOperand(info, expr)); ok {
			found = append(found, read)
		}
	}
	return found
}

func providerStatusField(info *types.Info, expr ast.Expr) (boundaryRead, bool) {
	s, ok := expr.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != "HTTPStatus" || selectedField(info, s) == nil {
		return boundaryRead{}, false
	}
	for _, row := range []struct{ pkg, name string }{
		{"claim", "TurnOutcomeRequest"}, {"supervise", "RequestTurnOutcome"}, {"supervise", "StreamPromptResult"},
	} {
		if fieldOf(info, s, daemonModule+"/internal/"+row.pkg, row.name) {
			return boundaryRead{s.Sel.Pos(), row.pkg + "." + row.name + ".HTTPStatus"}, true
		}
	}
	return boundaryRead{}, false
}

func kubernetesReads(info *types.Info, n ast.Node) []boundaryRead {
	switch n := n.(type) {
	case *ast.Ident:
		if fn, ok := info.Uses[n].(*types.Func); ok && inPackage(fn, kubeErrorsPath) &&
			(strings.HasPrefix(fn.Name(), "Is") || fn.Name() == "ReasonForError") {
			return []boundaryRead{{n.Pos(), "errors." + fn.Name()}}
		}
	case *ast.SelectorExpr:
		if (n.Sel.Name == "Code" || n.Sel.Name == "Reason") && fieldOf(info, n, metaV1Path, "Status") {
			return []boundaryRead{{n.Sel.Pos(), "v1.Status." + n.Sel.Name}}
		}
	}
	return nil
}

func natsReads(info *types.Info, n ast.Node) []boundaryRead {
	exprs := comparedOperands(n)
	if call, ok := n.(*ast.CallExpr); ok && isFunc(objectOf(info, call.Fun), "errors", "Is") {
		exprs = call.Args
	}
	var found []boundaryRead
	for _, expr := range exprs {
		x := boundaryOperand(info, expr)
		if v, ok := objectOf(info, x).(*types.Var); ok && strings.HasPrefix(v.Name(), "Err") &&
			(inPackage(v, natsPath) || inPackage(v, natsPath+"/jetstream")) {
			found = append(found, boundaryRead{identifierPos(x), v.Pkg().Name() + "." + v.Name()})
		}
	}
	return found
}

// Only notify and the controller liveness probe use HTTP for this boundary.
// Other HTTP clients have their own policy rows. Copying a status to a log,
// error or classifier does not decide from it. The status a failed role lookup
// carries is the listener's answer too, so no package decides from it.
func envoyReads(info *types.Info, n ast.Node) []boundaryRead {
	if call, ok := n.(*ast.CallExpr); ok && isFunc(objectOf(info, call.Fun), listenerWirePath, "Outage") {
		return []boundaryRead{{identifierPos(call.Fun), "listenerwire.Outage"}}
	}
	var fields, constants []boundaryRead
	for _, expr := range comparedOperands(n) {
		x := boundaryOperand(info, expr)
		if s, ok := x.(*ast.SelectorExpr); ok && s.Sel.Name == "StatusCode" && fieldOf(info, s, "net/http", "Response") {
			fields = append(fields, boundaryRead{s.Sel.Pos(), "http.Response.StatusCode"})
		}
		for _, lookup := range []string{"RoleLookupOutage", "RoleLookupRefused"} {
			if s, ok := x.(*ast.SelectorExpr); ok && s.Sel.Name == "Status" && fieldOf(info, s, daemonModule+"/internal/notify", lookup) {
				fields = append(fields, boundaryRead{s.Sel.Pos(), "notify." + lookup + ".Status"})
			}
		}
		if c, ok := objectOf(info, x).(*types.Const); ok && inPackage(c, "net/http") && strings.HasPrefix(c.Name(), "Status") {
			constants = append(constants, boundaryRead{identifierPos(x), "http." + c.Name()})
		}
	}
	if len(fields) != 0 {
		return fields
	}
	return constants
}

func exemptEnvoyRead(info *types.Info, stack []ast.Node, read boundaryRead, _ procRoots) bool {
	if read.name == "listenerwire.Outage" || strings.HasPrefix(read.name, "notify.RoleLookup") {
		return false
	}
	fn := enclosingFunc(info, stack)
	return fn == nil || !(inPackage(fn, daemonModule+"/internal/notify") || inPackage(fn, daemonModule+"/internal/controller") && fn.Name() == "Probe")
}

// fieldOf also recognizes a promoted field of the original struct type.
func fieldOf(info *types.Info, s *ast.SelectorExpr, path, name string) bool {
	selection := info.Selections[s]
	if selection == nil || selection.Kind() != types.FieldVal {
		return false
	}
	typ := selection.Recv()
	for _, idx := range selection.Index()[:len(selection.Index())-1] {
		st, ok := deref(typ).Underlying().(*types.Struct)
		if !ok {
			return false
		}
		typ = st.Field(idx).Type()
	}
	return namedType(deref(typ), path, name)
}

func deref(typ types.Type) types.Type {
	if ptr, ok := types.Unalias(typ).(*types.Pointer); ok {
		return ptr.Elem()
	}
	return typ
}

func selectedField(info *types.Info, s *ast.SelectorExpr) *types.Var {
	if sel := info.Selections[s]; sel != nil && sel.Kind() == types.FieldVal {
		field, _ := sel.Obj().(*types.Var)
		return field
	}
	return nil
}

func namedType(typ types.Type, path, name string) bool {
	n, ok := types.Unalias(typ).(*types.Named)
	return ok && inPackage(n.Obj(), path) && n.Obj().Name() == name
}

func inPackage(obj types.Object, path string) bool {
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == path
}

func isFunc(obj types.Object, path, name string) bool {
	fn, ok := obj.(*types.Func)
	return ok && inPackage(fn, path) && fn.Name() == name
}

func objectOf(info *types.Info, expr ast.Expr) types.Object {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return info.Uses[x]
	case *ast.SelectorExpr:
		return info.Uses[x.Sel]
	}
	return nil
}

func identifierPos(expr ast.Expr) token.Pos {
	x := ast.Unparen(expr)
	if sel, ok := x.(*ast.SelectorExpr); ok {
		return sel.Sel.Pos()
	}
	return x.Pos()
}
