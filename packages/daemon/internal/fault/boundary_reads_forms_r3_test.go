package fault_test

import (
	"go/importer"
	"go/token"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
)

func TestTheBoundaryInventoryNamesCopiedCodesAndPassedProcRoots(t *testing.T) {
	t.Parallel()
	lookup, err := testtypes.CompiledDependencies("../../...")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	imports := importer.ForCompiler(fset, "gc", lookup)
	t.Run("planted copied codes", func(t *testing.T) {
		checkPlantedBoundaryReads(t, fset, imports, "internal/supervise/planted_copied_codes.go", `package supervise
import (
    "errors"
    "fmt"
    "io/fs"
    "log"
    "syscall"

    pg "github.com/jackc/pgx/v5/pgconn"
    "github.com/sjawhar/legion/daemon/internal/claim"
    "github.com/sjawhar/legion/daemon/internal/fault"
)
func decisions(e *pg.PgError, err error, r claim.TurnOutcomeRequest) bool {
    code := e.Code
    method := e.SQLState()
    state := fault.SQLState(err)
    gone := syscall.ESRCH
    status := r.HTTPStatus
    if code == "23505" || string(method) == "28P01" {
        return true
    }
    switch state {
    case "40001":
        return true
    }
    stat, missing := "/proc/self/stat", fs.ErrNotExist
    _ = stat
    return errors.Is(err, missing) || err == gone || status >= 500
}
func text(e *pg.PgError, err error, r claim.TurnOutcomeRequest) string {
    code, method, state := e.Code, e.SQLState(), fault.SQLState(err)
    errno, status := syscall.ESRCH, r.HTTPStatus
    log.Print(code, method, errno)
    _ = fmt.Sprint(status)
    return state
}
`, []plantedBoundaryRead{
			{19, " PostgreSQL: pgconn.PgError.Code"},
			{19, " PostgreSQL: pgconn.PgError.SQLState"},
			{22, " PostgreSQL: fault.SQLState"},
			{28, " /proc: fs.ErrNotExist"},
			{28, " /proc: syscall.ESRCH"},
			{28, " provider: claim.TurnOutcomeRequest.HTTPStatus"},
		})
	})
	t.Run("planted passed proc roots", func(t *testing.T) {
		checkPlantedBoundaryReads(t, fset, imports, "internal/supervise/planted_passed_proc_roots.go", `package supervise
import (
    "errors"
    "io/fs"
    "os"
    "path/filepath"
    "strconv"
)
func readStat(root string, pid int) bool {
    _, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
    return errors.Is(err, fs.ErrNotExist)
}
func readStatus(pid int, root string) bool {
    _, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "status"))
    return os.IsPermission(err)
}
func readOther(root string, pid int) bool {
    _, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
    return errors.Is(err, fs.ErrNotExist)
}
type scanner struct { root string }
func (s scanner) scan(pid int) bool { return readStatus(pid, s.root) }
const procRoot = "/proc"
func scan(pid int) bool {
    s := scanner{root: procRoot}
    return readStat(procRoot, pid) || s.scan(pid) || readOther("/tmp", pid)
}
`, []plantedBoundaryRead{
			{11, " /proc: fs.ErrNotExist"},
			{15, " /proc: os.IsPermission"},
		})
	})
}
