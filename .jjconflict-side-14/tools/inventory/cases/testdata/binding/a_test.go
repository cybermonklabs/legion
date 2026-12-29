package binding

import (
	"os"
	"slices"
	"strings"
	"testing"

	"example.com/benchtime"
)

const constName = "FROM_CONST"

type config struct{ value string }

func plain() string { return "" }

func count(string) int { return 0 }

func TestShort(t *testing.T) {
	t.Parallel()
	databaseURL := os.Getenv("DISPATCH_BENCH_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("short")
	}
}

func TestVar(t *testing.T) {
	var value = os.Getenv("VAR")
	if value == "" {
		t.Skip("var")
	}
}

func TestLookup(t *testing.T) {
	value, ok := os.LookupEnv("LOOKUP")
	if !ok {
		t.Skip("lookup")
	}
	_ = value
}

func TestWrapped(t *testing.T) {
	value := strings.TrimSpace(os.Getenv("WRAPPED"))
	if value == "" {
		t.Skip("wrapped")
	}
}

func TestConstName(t *testing.T) {
	value := os.Getenv(constName)
	if value == "" {
		t.Skip("const name")
	}
}

func TestComputedName(t *testing.T) {
	value := os.Getenv(plain())
	if value == "" {
		t.Skip("computed name")
	}
}

func TestPair(t *testing.T) {
	first, second := os.Getenv("FIRST"), os.Getenv("SECOND")
	if second == "" {
		t.Skip("pair")
	}
	_ = first
}

func TestIfInit(t *testing.T) {
	if value := os.Getenv("IF_INIT"); value == "" {
		t.Skip("if init")
	}
}

func TestSwitchInit(t *testing.T) {
	switch value := os.Getenv("SWITCH_INIT"); {
	default:
		if value == "" {
			t.Skip("switch init")
		}
	}
}

func TestAppended(t *testing.T) {
	value := os.Getenv("APPENDED")
	value += plain()
	if value == "" {
		t.Skip("appended")
	}
}

func TestSubtest(t *testing.T) {
	value := os.Getenv("SUBTEST")
	t.Run("inner", func(t *testing.T) {
		if value == "" {
			t.Skip("subtest")
		}
	})
}

func TestHelperCall(t *testing.T) {
	value := os.Getenv("WRONG")
	benchtime.Timing(t, value, os.Getenv("HELPER_CALL"))
}

func TestSetenv(t *testing.T) {
	t.Setenv("PATH", "bin:"+os.Getenv("PATH"))
}

func TestNoRead(t *testing.T) {
	value := plain()
	if value == "" {
		t.Skip("no read")
	}
}

func TestReassigned(t *testing.T) {
	value := os.Getenv("WRONG")
	value = plain()
	if value == "" {
		t.Skip("reassigned")
	}
}

func TestReassignedInBranch(t *testing.T) {
	value := os.Getenv("WRONG")
	if value == "" {
		value = os.Getenv("WRONG_TOO")
	}
	if value == "" {
		t.Skip("reassigned in a branch")
	}
}

func TestDerived(t *testing.T) {
	value := os.Getenv("WRONG")
	rows := count(value)
	if rows == 0 {
		t.Skip("derived")
	}
}

func TestFunctionValue(t *testing.T) {
	read := func(key string) string { return os.Getenv(key) }
	if read("WRONG") == "" {
		t.Skip("function value")
	}
}

func TestOtherFunction(t *testing.T) {
	value := os.Getenv("WRONG")
	needs(t, value)
}

func needs(t *testing.T, value string) {
	if local := value; local == "" {
		t.Skip("other function, its own name")
	}
	if value == "" {
		t.Skip("other function, its parameter")
	}
}

func TestField(t *testing.T) {
	value := os.Getenv("WRONG")
	var c config
	if c.value == "" || c == (config{value: ""}) {
		t.Skip("field")
	}
	_ = value
}

func TestShadowedInCondition(t *testing.T) {
	value := os.Getenv("WRONG")
	if slices.ContainsFunc(nil, func(value string) bool { return value == "" }) {
		t.Skip("shadowed in the condition")
	}
	_ = value
}

func TestShadowedByParameter(t *testing.T) {
	value := os.Getenv("WRONG")
	check := func(value string) {
		if value == "" {
			t.Skip("shadowed by a parameter")
		}
	}
	check(value)
}

func TestShadowedByRange(t *testing.T) {
	value := os.Getenv("WRONG")
	for _, value := range []string{""} {
		if value == "" {
			t.Skip("shadowed by a range")
		}
	}
	_ = value
}

func TestShadowedByLoop(t *testing.T) {
	value := os.Getenv("WRONG")
	for value := plain(); ; {
		if value == "" {
			t.Skip("shadowed by a loop")
		}
	}
	_ = value
}

func TestShadowedByConst(t *testing.T) {
	value := os.Getenv("WRONG")
	{
		const value = ""
		if value == "" {
			t.Skip("shadowed by a constant")
		}
	}
	_ = value
}

func TestShadowedByTypeSwitch(t *testing.T) {
	value := os.Getenv("WRONG")
	switch value := any(plain()).(type) {
	case string:
		if value == "" {
			t.Skip("shadowed by a type switch")
		}
	}
	_ = value
}

func TestShadowedByReceive(t *testing.T) {
	value := os.Getenv("WRONG")
	select {
	case value := <-make(chan string):
		if value == "" {
			t.Skip("shadowed by a receive")
		}
	default:
	}
	_ = value
}
