//go:build cgo

package main

import (
	"fmt"
	"strings"
	"testing"
)

// TestDebugReadFileSinks prints, for three fixtures of the round-4b rows, each sink the scan finds
// and the values that reach it, and what previousUse reports.
func TestDebugReadFileSinks(t *testing.T) {
	mainOf := "package main\n\nimport (\n\t_ \"example.com/older/store\"\n)\n\nfunc main() {}\n"
	head := "package store\n\nimport (\"context\"; \"embed\"; \"io/fs\"; pgx \"github.com/jackc/pgx/v5\")\n\n//go:embed writes.sql\nvar files embed.FS\n\n"
	headMethod := "package store\n\nimport (\"context\"; \"embed\"; pgx \"github.com/jackc/pgx/v5\")\n\n//go:embed writes.sql\nvar files embed.FS\n\n"
	controlSink := "func control(ctx context.Context, tx pgx.Tx) { _ = tx.Query(ctx, `select 1`) }\n"
	migrationsMain := "package main\n\nimport (\n\t_ \"example.com/older/internal/store/migrations\"\n)\n\nfunc main() {}\n"
	apply := "func apply(ctx context.Context, tx pgx.Tx) error {\n\tnames, _ := fs.Glob(files, \"*.up.sql\")\n\tfor _, name := range names {\n" +
		"\t\ttext, _ := fs.ReadFile(files, name)\n\t\tif _, err := tx.Exec(ctx, string(text)); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\treturn nil\n}\n"
	for name, files := range map[string]map[string]string{
		"missing": {"go.mod": "module example.com/older\n\ngo 1.24\n", "cmd/older/main.go": mainOf,
			"store/older.go":   head + "func write(ctx context.Context, tx pgx.Tx) { text, _ := fs.ReadFile(files, \"missing.sql\"); _, _ = tx.Exec(ctx, string(text)) }\n",
			"store/writes.sql": "select 1;\n"},
		"method": {"go.mod": "module example.com/older\n\ngo 1.24\n", "cmd/older/main.go": mainOf,
			"store/older.go":   headMethod + "func write(ctx context.Context, tx pgx.Tx) { text, _ := files.ReadFile(\"writes.sql\"); _, _ = tx.Exec(ctx, string(text)) }\n",
			"store/writes.sql": "\\echo writing\nselect 1;\n"},
		"migrations": {"go.mod": "module example.com/older\n\ngo 1.24\n", "cmd/older/main.go": migrationsMain,
			"internal/store/migrations/embed.go":                    "package migrations\n\nimport (\"context\"; \"embed\"; pgx \"github.com/jackc/pgx/v5\"; \"io/fs\")\n\n//go:embed *.up.sql\nvar files embed.FS\n\n" + controlSink + apply,
			"internal/store/migrations/20990101000000_fence.up.sql": "\\echo applying\nselect 1;\n"},
	} {
		code, err := shippedSources(files)
		if err != nil {
			t.Fatalf("%s: shippedSources: %v", name, err)
		}
		data := map[string]string{}
		var keys []string
		for _, file := range code.embedded {
			data[file.path] = file.text
			keys = append(keys, file.path)
		}
		flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
		if err != nil {
			t.Fatalf("%s: scan: %v", name, err)
		}
		fmt.Printf("DEBUG %s files=%d embedded=%v fsDir=%v embedFS=%v rounds=%d\n", name, len(code.files), keys, flow.fsDir, flow.embedFS, flow.number+1)
		for _, sink := range flow.sinks {
			var values []string
			for _, o := range sink.values.sorted() {
				values = append(values, fmt.Sprintf("{kind=%d text=%q at=%s}", o.kind, o.text, flow.program.position(o.pos)))
			}
			fmt.Printf("DEBUG %s sink %s %s exec=%t exempt=%q values=[%s]\n", name, flow.program.position(sink.pos), sink.kind, sink.exec, sink.exempt, strings.Join(values, " "))
		}
		for v, assigns := range flow.assigns {
			if v.Name() == "text" || v.Name() == "files" || v.Name() == "names" {
				fmt.Printf("DEBUG %s var %s assigns=%d memo=%v\n", name, v.Name(), len(assigns), flow.memo[flowNode{what: nodeVariable, key: v, pos: v.Pos()}])
			}
		}
		use, err := previousUse(files)
		fmt.Printf("DEBUG %s previousUse err=%v use=%.1500s\n", name, err, fmt.Sprintf("%+v", use))
	}
}
