//go:build cgo

package main

import (
	"fmt"
	"go/ast"
	"testing"
)

// TestZZDiagWrites is a scratch run for INFRA-10310 PR 1 (not for merge): it prints each list write
// of a row's source with the origins its base evaluates to.
func TestZZDiagWrites(t *testing.T) {
	mainOf := func(imports ...string) string {
		text := "package main\n\nimport (\n"
		for _, imported := range imports {
			text += "\t_ \"" + imported + "\"\n"
		}
		return text + ")\n\nfunc main() {}\n"
	}
	goJobs := func(source string) map[string]string {
		return shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/jobs"), "jobs/jobs.go": source})
	}
	for _, tc := range []struct {
		name    string
		sources map[string]string
	}{
		{"a list a context holds, beside a decoding call into a new list", goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type key struct{}\nfunc forget(ctx context.Context, tx pgx.Tx, data []byte) {\n\tparts := []string{\"select 1\"}\n\tctx = context.WithValue(ctx, key{}, parts)\n\tvar out []string\n\t_ = json.Unmarshal(data, &out)\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n")},
		{"psql and another program, each from the list a range reads", goJobs("package jobs\n" +
			"import \"os/exec\"\n" +
			"const program = \"legion-testpg\"\n" +
			"func check(dsn string) error {\n" +
			"\trun := func(name string, argv ...string) error { return exec.Command(name, argv...).Run() }\n" +
			"\tsteps := [][]string{{program, \"check\"}, {\"psql\", \"-X\", dsn, \"-c\", \"create database probe\"}, {\"psql\", \"-X\", dsn, \"-c\", \"drop database probe\"}}\n" +
			"\tfor _, step := range steps {\n" +
			"\t\tif err := run(step[0], step[1:]...); err != nil {\n" +
			"\t\t\t_ = run(program, \"stop\")\n" +
			"\t\t\treturn err\n" +
			"\t\t}\n" +
			"\t}\n" +
			"\treturn run(program, \"stop\")\n" +
			"}\n")},
		{"a shell script joined from a map a store gives a key that names psql", goJobs("package jobs\n\nimport (\"context\"; \"maps\"; \"os\"; \"os/exec\"; \"slices\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tenv := map[string]string{\"HOME\": \"/root\"}\n\tenv[\"psql\"] = os.Getenv(\"USER\")\n\tall := map[string]string{}\n\tmaps.Copy(all, env)\n\tvar names []string\n\tfor k := range maps.Keys(all) {\n\t\tnames = append(names, k)\n\t}\n\tvar args []string\n\tfor _, k := range slices.Sorted(slices.Values(names)) {\n\t\targs = append(args, k+\"=\"+all[k])\n\t}\n\targs = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == \"\" })\n\twords := slices.Concat(args, []string{\"LANG=C\"})\n\treturn exec.Command(\"sh\", \"-c\", \"env \"+strings.Join(words, \" \")+\" git status\").Run()\n}\n")},
		{"a list a context holds, which a decoding call through a value the check cannot resolve can change", goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type key struct{}\nfunc forget(ctx context.Context, tx pgx.Tx, pp **[]string, data []byte) {\n\tparts := []string{\"select 1\"}\n\tctx = context.WithValue(ctx, key{}, parts)\n\t_ = json.Unmarshal(data, *pp)\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n")},
	} {
		code, err := shippedSources(tc.sources)
		if err != nil {
			t.Fatal(err)
		}
		data := map[string]string{}
		for _, file := range code.embedded {
			data[file.path] = file.text
		}
		flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("DIAG ROW %q writes=%d escaping=%d\n", tc.name, len(flow.writes), len(flow.escaping))
		for _, w := range flow.writes {
			fmt.Printf("DIAG WRITE at=%s deep=%v elem=%v fresh=%v base=%T\n", flow.program.position(w.pos), w.deep, w.elem, w.fresh, w.base)
			for o := range flow.eval(w.base, nil) {
				fmt.Printf("DIAG   BASE kind=%d text=%q at=%s loose=%v soft=%v node=%v\n", o.kind, o.text, flow.program.position(o.pos), o.loose, softUnknown(o), o.node != nil)
			}
		}
		for _, e := range flow.escaping {
			fmt.Printf("DIAG ESCAPING at=%s %T\n", flow.program.position(e.Pos()), e)
		}
		for w := range flow.writtenLists() {
			fmt.Printf("DIAG MARK node=%s at=%s loose=%v\n", flow.program.position(w.node.Pos()), flow.program.position(w.pos), w.loose)
		}
		_ = ast.Node(nil)
	}
}
