package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The pod-wait-held notice of a pod that two held agents of one role keep, the role's own agent on
// the role's token and a second agent on its `-implementer-2` token, both suspended by the
// operator, names the two apart by their slots (heldSuspensions, which the notice's words read).
//
// The negative control is heldSuspensions naming a claim by c.Role: the notice then reads
// `implementer (suspended), implementer (suspended)`, and this test fails.
func TestThePodWaitHeldNoticeNamesTwoHeldAgentsOfOneRoleApart(t *testing.T) {
	t.Parallel()
	first, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatalf("the role's own token: %v", err)
	}
	second, err := claim.AgentToken("legion", "LEGION-208", "implementer-2")
	if err != nil {
		t.Fatalf("the second agent's token: %v", err)
	}
	view := pods.IdleView{Issue: "LEGION-208", Claims: []pods.IdleClaim{
		{Token: first, Role: claim.RoleImplementer, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator},
		{Token: second, Role: claim.RoleImplementer, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator},
	}}
	byOperator, byController := heldSuspensions(view)
	if len(byController) != 0 {
		t.Errorf("heldSuspensions names %q as the controller's, want none", byController)
	}
	if want := []string{"implementer (suspended)", "implementer-2 (suspended)"}; !slices.Equal(byOperator, want) {
		t.Errorf("heldSuspensions names %q as the operator's, want %q: each held agent named by its slot", byOperator, want)
	}
	got := podWaitHeldWords("LEGION-208", []pods.PodWait{{Role: claim.RoleImplementer, Slot: "implementer-2"}}, byOperator, byController, 10*time.Minute)
	want := "implementer-2 of LEGION-208 cannot start. The pod of LEGION-208 cannot start implementer-2, and no role runs in it: " +
		"the pod was made without the agent's slot, before the deployment defined the role of its step, " +
		"or by an earlier daemon that cannot give it a task's own branch. " +
		"The daemon removes such a pod when it has had no activity for 10 minutes, but not while the operator or the controller holds a claim of it. " +
		"The operator suspended implementer (suspended), implementer-2 (suspended). " +
		"Resume or stop that claim. Then the daemon replaces or removes the pod, and implementer-2 start in a new pod."
	if got != want {
		t.Errorf("notice = %q, want %q", got, want)
	}
}

// Two agents of one role that an operator suspended, the role's own agent on the role's token and
// a second agent on its `-implementer-2` token, are named apart wherever a hold is told: the
// late-round notice's sentence (holdSentences) names each by its slot with its state, and the log
// line's names (holdNames) name each by its slot. Both claims hold the role implementer, so a name
// read from the role would name them alike.
//
// The negative control is agentStates and holdNames naming a claim by c.Role rather than by
// agentName(c.Token): the notice then reads `implementer (suspended), implementer (suspended)` and
// the names `holds implementer` twice, and this test fails on both.
func TestTwoSuspendedAgentsOfOneRoleAreNamedApartByTheirSlots(t *testing.T) {
	t.Parallel()
	first, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatalf("the role's own token: %v", err)
	}
	second, err := claim.AgentToken("legion", "LEGION-208", "implementer-2")
	if err != nil {
		t.Fatalf("the second agent's token: %v", err)
	}
	held := []supervise.Claim{
		{Token: first, Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator},
		{Token: second, Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator},
	}
	if got, want := holdSentences(held), "An operator suspended implementer (suspended), implementer-2 (suspended). Only the operator can resume them."; got != want {
		t.Errorf("holdSentences = %q, want %q: each agent named by its slot", got, want)
	}
	if got, want := holdNames(held), []string{"an operator's suspension holds implementer", "an operator's suspension holds implementer-2"}; !slices.Equal(got, want) {
		t.Errorf("holdNames = %q, want %q: each agent named by its slot", got, want)
	}
}

// Every source whose suspension holds (supervise.SuspendSource.Holds) has exactly one row of
// holdWords, and no other source has one. A holding source with no row would drop its claims out
// of the late-round notice (holdSentences) and the log line (holdNames) while those claims kept the
// round past its bound, and a second row would name them twice. The sources are read from
// supervise's own source rather than listed here, so a third holding source declared there and
// given no row fails this test instead of passing it.
//
// The negative control is holdWords without its controller row: the controller's source then
// holds with no row.
func TestEverySuspendSourceThatHoldsHasOneHoldWordsRow(t *testing.T) {
	t.Parallel()
	declared := declaredSuspendSources(t)
	holding := 0
	for _, by := range declared {
		rows := 0
		for _, row := range holdWords {
			if row.by == by {
				rows++
			}
		}
		switch {
		case by.Holds() && rows != 1:
			t.Errorf("source %q holds, and holdWords has %d rows of it, want one", by, rows)
		case !by.Holds() && rows != 0:
			t.Errorf("source %q does not hold, and holdWords has %d rows of it, want none", by, rows)
		}
		if by.Holds() {
			holding++
		}
	}
	if holding == 0 {
		t.Fatalf("no source of %v holds, want the operator's and the controller's", declared)
	}
	for _, row := range holdWords {
		if !slices.Contains(declared, row.by) {
			t.Errorf("holdWords has a row of %q, which supervise declares no SuspendSource for", row.by)
		}
	}
}

// declaredSuspendSources is the value of every SuspendSource constant supervise's own source
// declares: a constant typed SuspendSource, or one whose value converts a string to it. A value of
// any other shape fails the test, so no source is skipped for how it is spelled.
func declaredSuspendSources(t *testing.T) []supervise.SuspendSource {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "supervise", "*.go"))
	if err != nil {
		t.Fatalf("list internal/supervise: %v", err)
	}
	var sources []supervise.SuspendSource
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				typed := isSuspendSource(value.Type)
				for i, expr := range value.Values {
					isSource := typed
					if call, ok := expr.(*ast.CallExpr); ok && isSuspendSource(call.Fun) && len(call.Args) == 1 {
						expr, isSource = call.Args[0], true
					}
					if !isSource {
						continue
					}
					literal, ok := expr.(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						t.Fatalf("%s declares the SuspendSource %s as no string literal", file, value.Names[i].Name)
					}
					text, err := strconv.Unquote(literal.Value)
					if err != nil {
						t.Fatalf("unquote the SuspendSource %s of %s: %v", value.Names[i].Name, file, err)
					}
					sources = append(sources, supervise.SuspendSource(text))
				}
			}
		}
	}
	if len(sources) == 0 {
		t.Fatal("read no SuspendSource from internal/supervise's source")
	}
	return sources
}

// isSuspendSource is whether expr names the type SuspendSource.
func isSuspendSource(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == "SuspendSource"
}
