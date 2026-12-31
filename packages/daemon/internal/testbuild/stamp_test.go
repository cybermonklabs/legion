package testbuild

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNATSServerStampTakesTheFlagsOfATreesHelperAndNoneFromATreeWithoutOne(t *testing.T) {
	for _, tree := range []struct {
		name, helper string
		want         []string
		fails        string
	}{
		{name: "a tree from before the rule"},
		{name: "a tree with a helper", helper: "printf '%s\\n' -buildvcs=false '-ldflags=-s -X=a.b=c'\n",
			want: []string{"-buildvcs=false", "-ldflags=-s -X=a.b=c"}},
		{name: "a tree whose helper cannot read the value", helper: "echo 'holds no value' >&2\nexit 1\n",
			fails: "holds no value"},
	} {
		t.Run(tree.name, func(t *testing.T) {
			module := t.TempDir()
			if tree.helper != "" {
				if err := os.Mkdir(filepath.Join(module, "scripts"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(module, "scripts", "nats-server-stamp.sh"), []byte(tree.helper), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			got, err := NATSServerStamp(module)
			if tree.fails != "" {
				if err == nil || !strings.Contains(err.Error(), tree.fails) {
					t.Fatalf("the flags are %q with the error %v, want an error that holds %q", got, err, tree.fails)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tree.want) {
				t.Errorf("the flags are %q, want %q", got, tree.want)
			}
		})
	}
}
