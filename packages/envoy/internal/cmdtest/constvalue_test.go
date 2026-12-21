package cmdtest

import (
	"errors"
	"go/constant"
	"os"
	"path/filepath"
	"testing"
)

// constValueSource is the file each row of TestConstValue reads its constant out of.
const constValueSource = `package infra

const sum = 10 + 5 + 13

const (
	first, second = 1, 2
	counted       = iota
	repeated
	ownPackage    = sum + 1
	nothing       = nil
)

var notConstant = 3
`

// ConstValue reads a constant expression of literals whatever its spelling, and each way of losing
// the constant is an error: a name that is gone, a spec with no value of its own and a variable
// wrap ErrNoConstant; an expression that names its own package or iota, or holds no constant, and
// a file that does not parse or is not there do not.
func TestConstValue(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source := filepath.Join(dir, "infra.go")
	garbled := filepath.Join(dir, "garbled.go")
	for path, text := range map[string]string{source: constValueSource, garbled: "package infra\n\nconst sum = (\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	for _, row := range []struct {
		name string
		want int64
	}{{"sum", 28}, {"second", 2}} {
		value, err := ConstValue(source, row.name)
		if err != nil || value.Kind() != constant.Int {
			t.Fatalf("ConstValue(%s) = %v, %v, want the integer %d", row.name, value, err, row.want)
		}
		if got, exact := constant.Int64Val(value); !exact || got != row.want {
			t.Fatalf("ConstValue(%s) = %v, want %d", row.name, value, row.want)
		}
	}

	for _, row := range []struct {
		path, name string
		absent     bool
	}{
		{source, "gone", true},
		{source, "repeated", true},
		{source, "notConstant", true},
		{source, "counted", false},
		{source, "ownPackage", false},
		{source, "nothing", false},
		{garbled, "sum", false},
		{filepath.Join(dir, "missing.go"), "sum", false},
	} {
		value, err := ConstValue(row.path, row.name)
		if err == nil {
			t.Fatalf("ConstValue(%s, %s) = %v, want an error", filepath.Base(row.path), row.name, value)
		}
		if absent := errors.Is(err, ErrNoConstant); absent != row.absent {
			t.Fatalf("ConstValue(%s, %s) = %v: wraps ErrNoConstant = %t, want %t", filepath.Base(row.path), row.name, err, absent, row.absent)
		}
	}
}
