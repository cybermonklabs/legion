package gcp_test

//ci:reads packages/envoy/internal/intake/receiver/**/*.go TestTheIntakeDeploymentsGracePeriodsAreTheirDrainLimitsPlusFive parses receiver.DrainLimit with go/parser (../../internal/intake/receiver), since this module does not link the receiver
//ci:reads packages/envoy/internal/intake/processor/**/*.go TestTheIntakeDeploymentsGracePeriodsAreTheirDrainLimitsPlusFive parses processor.DrainLimit with go/parser (../../internal/intake/processor), since this module does not link the processor

import (
	"go/ast"
	"go/constant"
	"go/parser"
	gotoken "go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// intakeDrainLimit is the program's own DrainLimit constant, read from the non-test Go files of
// packages/envoy/internal/intake/<program> and evaluated, so a change to either program's limit
// fails here until the component's grace follows it. A package with no DrainLimit, more than one,
// or one whose expression is not a duration of integer and time-unit constants fails by name.
func intakeDrainLimit(t *testing.T, program string) time.Duration {
	t.Helper()
	dir := filepath.Join("..", "..", "internal", "intake", program)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err, "read the %s package", program)
	var limits []time.Duration
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(gotoken.NewFileSet(), filepath.Join(dir, entry.Name()), nil, 0)
		require.NoError(t, err, "parse %s", entry.Name())
		timeName := ""
		for _, spec := range file.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			require.NoError(t, err)
			if path == "time" {
				timeName = "time"
				if spec.Name != nil {
					timeName = spec.Name.Name
				}
			}
		}
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != gotoken.CONST {
				continue
			}
			for _, spec := range group.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if name.Name != "DrainLimit" {
						continue
					}
					require.Less(t, i, len(value.Values), "%s.DrainLimit has a value of its own", program)
					nanoseconds, exact := constant.Int64Val(constant.ToInt(intakeDurationConstant(t, value.Values[i], timeName)))
					require.True(t, exact, "%s.DrainLimit is a whole number of nanoseconds", program)
					limits = append(limits, time.Duration(nanoseconds))
				}
			}
		}
	}
	require.Len(t, limits, 1, "the %s package declares one DrainLimit", program)
	return limits[0]
}

// intakeDurationConstant evaluates expr, a constant expression of integer literals and time units
// (time.Second), as Go evaluates it; anything else fails the test, naming the expression's kind.
func intakeDurationConstant(t *testing.T, expr ast.Expr, timeName string) constant.Value {
	t.Helper()
	switch expr := expr.(type) {
	case *ast.BasicLit:
		require.True(t, expr.Kind == gotoken.INT, "DrainLimit holds the %s literal %s, which this test does not evaluate", expr.Kind, expr.Value)
		return constant.MakeFromLiteral(expr.Value, expr.Kind, 0)
	case *ast.ParenExpr:
		return intakeDurationConstant(t, expr.X, timeName)
	case *ast.BinaryExpr:
		// Every operand is an integer, and Go divides integers by truncating toward zero: that is
		// go/constant's QUO_ASSIGN, where its QUO is the exact rational quotient.
		op := expr.Op
		if op == gotoken.QUO {
			op = gotoken.QUO_ASSIGN
		}
		return constant.BinaryOp(intakeDurationConstant(t, expr.X, timeName), op, intakeDurationConstant(t, expr.Y, timeName))
	case *ast.SelectorExpr:
		qualifier, ok := expr.X.(*ast.Ident)
		require.True(t, ok && timeName != "" && qualifier.Name == timeName, "DrainLimit names a unit of package time")
		unit, ok := map[string]time.Duration{
			"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond,
			"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour,
		}[expr.Sel.Name]
		require.True(t, ok, "DrainLimit names time.%s, which is no unit", expr.Sel.Name)
		return constant.MakeInt64(int64(unit))
	}
	t.Fatalf("DrainLimit's expression holds a %T, which this test does not evaluate", expr)
	return nil
}

// Each Deployment's termination grace period is its program's drain limit plus 5 seconds (R15,
// R19): 18 seconds for the receiver, whose receiver.DrainLimit is 13, and 35 for the processor,
// whose processor.DrainLimit is 30. The limits are read from the programs' own source, so either
// one moving fails here until the component follows it.
func TestTheIntakeDeploymentsGracePeriodsAreTheirDrainLimitsPlusFive(t *testing.T) {
	t.Parallel()
	m := constructedIntake(t)
	for _, row := range []struct {
		program, deployment string
		want                time.Duration
	}{
		{"receiver", intakeReceiver, 18 * time.Second},
		{"processor", intakeProcessor, 35 * time.Second},
	} {
		limit := intakeDrainLimit(t, row.program)
		seconds := deploymentPodTemplate(t, m, row.deployment)["spec"].(map[string]any)["terminationGracePeriodSeconds"].(float64)
		t.Logf("rendered %s terminationGracePeriodSeconds=%d (drain_limit=%s)", row.deployment, int(seconds), limit)
		grace := time.Duration(seconds) * time.Second
		require.Equal(t, limit+5*time.Second, grace, "%s's grace is %s.DrainLimit (%s) plus 5 seconds", row.deployment, row.program, limit)
		require.Equal(t, row.want, grace, "%s's grace", row.deployment)
	}
}
