package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestEntryReach(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"packages/daemon/go.mod": `module github.com/sjawhar/legion/daemon

go 1.27.3

require github.com/spf13/cobra v0.0.0
replace github.com/spf13/cobra => ./cobra
`,
		"packages/daemon/cobra/go.mod": "module github.com/spf13/cobra\n\ngo 1.27.3\n",
		"packages/daemon/cobra/cobra.go": `package cobra

type Command struct {
 Use string
 Run func(*Command, []string)
 RunE func(*Command, []string) error
}
func (c *Command) AddCommand(...*Command) {}
func (c *Command) Execute() error { return nil }
`,
		"packages/daemon/shared/shared.go": `package shared
import "database/sql"
func Shared(db *sql.DB) { db.Exec("select 2") }
func Daemon(db *sql.DB) { db.Exec("select 3") }
`,
		"packages/daemon/cmd/legiond/main.go": `package main
import (
 "database/sql"
 "os/exec"
 "github.com/sjawhar/legion/daemon/shared"
)
func main() {
 shared.Daemon(new(sql.DB))
 _ = exec.Command("/opt/bin/legion", "group", "one", "--flag").Start()
 _ = exec.Command("echo", "legion", "group", "two").Start()
}
`,
		"packages/daemon/cmd/legion/main.go": `package main
import (
 "database/sql"
 "github.com/sjawhar/legion/daemon/shared"
 "os"
 "os/exec"
 "strings"
 "github.com/spf13/cobra"
)
func group(c *cobra.Command, children ...*cobra.Command) *cobra.Command {
 c.AddCommand(children...)
 return c
}
func run(perform func()) func(*cobra.Command, []string) error {
 return func(*cobra.Command, []string) error { perform(); return nil }
}
func one(db *sql.DB) *cobra.Command {
 cmd := &cobra.Command{Use: strings.TrimPrefix("usage: legion group one [args]", "usage: legion group ")}
 cmd.RunE = run(func() {
  onlyOne(db)
  shared.Shared(db)
  viaInterface(work{}, db)
  viaGeneric[int](db)
  invoke(func() { db.Exec("select 5") })
 })
 return cmd
}
func two(db *sql.DB) *cobra.Command {
 recordStartup(db)
 return &cobra.Command{Use: "two", Run: func(*cobra.Command, []string) { shared.Shared(db) }}
}
func root(db *sql.DB) *cobra.Command {
 root := &cobra.Command{Use: "legion", Run: func(*cobra.Command, []string) {}}
 root.AddCommand(group(&cobra.Command{Use: "group"}, one(db), two(db)))
 return root
}
func main() {
 _ = root(new(sql.DB)).Execute()
 reexec([]string{"group", "one"})
 launchTwo()
}
func reexec(argv []string) {
 self, _ := os.Executable()
 _ = exec.Command(self, argv...).Start()
}
var launchTwo = func() {
 self, _ := os.Executable()
 _ = exec.Command(self, "group", "two").Start()
}
func unknownExec(program string, argv []string) {
 _ = exec.Command(program, argv...).Start()
}
func runtimeArgs() {
 _ = exec.Command("legion", os.Args[1:]...).Start()
}
func onlyOne(db *sql.DB) {
 db.Exec("select 1")
 observeType(1)
}
func never(db *sql.DB) { db.Exec("select 6") }
func neverReturnsCallback() func() { return func() {} }
type task interface { perform(*sql.DB) }
type work struct{}
func (work) perform(db *sql.DB) { db.Exec("select 4") }
type promoted struct{ work }
func neverPromotesWork() any { return &promoted{} }
func viaInterface(t task, db *sql.DB) { t.perform(db) }
type genericWork[T any] struct{}
func (genericWork[T]) perform(db *sql.DB) { db.Exec("select 7") }
func viaGeneric[T any](db *sql.DB) { viaInterface(genericWork[T]{}, db) }
func neverGeneric(db *sql.DB) { genericWork[int]{}.perform(db) }
func invoke(callback func()) { callback() }
func init() { new(sql.DB).Exec("select 9") }
func recordStartup(db *sql.DB) {
 db.Exec("select 8")
 observeType("startup")
 startupInvoke(func(conn *sql.DB) { conn.Exec("select 10") }, db)
 _ = unusedAction(db)
}
func startupInvoke(f func(*sql.DB), db *sql.DB) { f(db) }
func unusedAction(db *sql.DB) func(*cobra.Command, []string) error {
 return func(*cobra.Command, []string) error { db.Exec("select 11"); return nil }
}
func observeType[T any](T) {}
`,
	}
	for name, source := range files {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(root, "rows.json")
	if err := generate(root, out, "HEAD", "0123456789abcdef0123456789abcdef01234567", "", ""); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		ReachByFunction map[string][]string `json:"reach_by_function"`
		Entries         []struct {
			Name   string
			File   string
			Line   int
			Starts []struct {
				Row  *int
				File string
				Line int
			}
		}
		Rows []struct {
			Name string
			From []struct {
				Symbol string
				Reach  *[]string
			}
		}
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	const first = "legion group one"
	const second = "legion group two"
	const daemon = "github.com/sjawhar/legion/daemon/cmd/legiond"
	for _, test := range []struct {
		name, statement string
		want            []string
	}{
		{"one_subcommand", "select 1", []string{first}},
		{"two_subcommands", "select 2", []string{first, second}},
		{"second_main", "select 3", []string{daemon}},
		{"interface", "select 4", []string{first}},
		{"callback", "select 5", []string{first}},
		{"unreachable", "select 6", []string{}},
		{"generic_interface", "select 7", []string{first}},
		{"constructor_during_startup", "select 8", []string{"legion"}},
		{"package_initialization_during_startup", "select 9", []string{"legion"}},
		{"callback_invoked_during_startup", "select 10", []string{"legion"}},
		{"callback_built_without_invocation", "select 11", []string{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, row := range got.Rows {
				if row.Name == test.statement {
					if reach := row.From[0].Reach; reach == nil || !reflect.DeepEqual(*reach, test.want) {
						t.Fatalf("%s reach = %v, want %v", test.statement, reach, test.want)
					}
					return
				}
			}
			t.Fatalf("missing fixture row for %s", test.statement)
		})
	}
	t.Run("function_symbol_table", func(t *testing.T) {
		for _, row := range got.Rows {
			end := row.From[0]
			if end.Reach == nil {
				t.Fatalf("no reach at %s", end.Symbol)
			}
			labels, exists := got.ReachByFunction[end.Symbol]
			if !exists {
				t.Errorf("table lacks SSA function %s", end.Symbol)
			} else if !reflect.DeepEqual(labels, *end.Reach) {
				t.Errorf("table[%q] = %v, want %v", end.Symbol, labels, *end.Reach)
			}
		}
		symbol := legionCLI + ".invoke"
		if labels := got.ReachByFunction[symbol]; !reflect.DeepEqual(labels, []string{first}) {
			t.Errorf("reachable function without a row: table[%q] = %v, want [%s]", symbol, labels, first)
		}
		if labels := got.ReachByFunction[legionCLI+".main"]; !reflect.DeepEqual(labels, []string{"legion"}) {
			t.Errorf("legion main reach = %v, want [legion]", labels)
		}
		for suffix, entry := range map[string]string{"[int]": first, "[string]": "legion"} {
			symbol := legionCLI + ".observeType" + suffix
			if labels := got.ReachByFunction[symbol]; !reflect.DeepEqual(labels, []string{entry}) {
				t.Errorf("generic instance %s reach = %v, want [%s]", symbol, labels, entry)
			}
		}
		for _, suffix := range []string{".neverReturnsCallback", ".neverReturnsCallback$1"} {
			symbol := legionCLI + suffix
			if labels := got.ReachByFunction[symbol]; !reflect.DeepEqual(labels, []string{}) {
				t.Errorf("unreached function without a row: table[%q] = %#v, want []", symbol, labels)
			}
		}
		symbol = "(*" + legionCLI + ".promoted).perform"
		if labels := got.ReachByFunction[symbol]; !reflect.DeepEqual(labels, []string{}) {
			t.Errorf("unreached promoted method: table[%q] = %#v, want []", symbol, labels)
		}
	})
	t.Run("entries_and_start", func(t *testing.T) {
		if len(got.Entries) != 4 {
			t.Fatalf("got %d entries, want 4", len(got.Entries))
		}
		type site struct {
			file string
			line int
		}
		want := map[string][]site{
			first:    {{"packages/daemon/cmd/legion/main.go", 39}, {"packages/daemon/cmd/legiond/main.go", 9}},
			second:   {{"packages/daemon/cmd/legion/main.go", 48}},
			"legion": {{"packages/daemon/cmd/legion/main.go", 54}},
		}
		for _, entry := range got.Entries {
			if entry.File == "" || entry.Line == 0 {
				t.Errorf("missing run location for %s", entry.Name)
			}
			var have []site
			for _, s := range entry.Starts {
				if s.Row == nil {
					t.Errorf("start of %s at %s:%d names no process row", entry.Name, s.File, s.Line)
				}
				have = append(have, site{s.File, s.Line})
			}
			if !reflect.DeepEqual(have, want[entry.Name]) {
				t.Errorf("starts for %s = %+v, want %+v", entry.Name, have, want[entry.Name])
			}
		}
	})
}
