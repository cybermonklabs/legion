//go:build cgo

package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// surveyControl is planted in a shipped package at each release: one call that sends SQL built
// from a value the check cannot resolve, which the survey must count, and one prose string that
// reaches no call, which the survey must ignore.
const surveyControl = `package pg

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/jackc/pgx/v5"
)

var errSurveyProse = errors.New("update failed: the claim moved")

func surveyControl(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "delete from "+os.Getenv("SURVEY_CONTROL_TABLE")); err != nil {
		return errSurveyProse
	}
	return nil
}

func surveyControlRun(ctx context.Context) error {
	if err := exec.CommandContext(ctx, strings.TrimSpace(os.Getenv("SURVEY_CONTROL_PROGRAM")), "-c", "select 1").Run(); err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, os.Getenv("SURVEY_CONTROL_OUTSIDE"), "-c", "update survey_control set token = 2").Run(); err != nil {
		return err
	}
	return exec.CommandContext(ctx, "git", "status").Run()
}
`

const surveyControlPath = "packages/daemon/internal/platform/pg/zz_survey_control.go"

func surveyClean(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 160 {
		text = text[:160] + "..."
	}
	return strings.ReplaceAll(text, "\t", " ")
}

// TestSurveyGoSinks is a scratch survey for INFRA-10310 PR 1 round 4b (not for merge): for each
// real previous release it lists the calls that send SQL, each value the check cannot resolve with
// its place and reason, each string whose piece does not parse, the derived wrappers, and the
// control's result. Each TSV line starts with "TSV\t".
func TestSurveyGoSinks(t *testing.T) {
	t.Chdir("../../../..")
	for _, tag := range []string{"refs/tags/legion-v41.29.0", "refs/tags/legion-v41.30.0"} {
		release := strings.TrimPrefix(tag, "refs/tags/legion-")
		sources, err := releaseSources(tag)
		if err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		code, err := shippedSources(sources)
		if err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		if _, ok := code.files["packages/daemon/internal/platform/pg/statement.go"]; !ok {
			t.Fatalf("%s: platform/pg is not shipped; the control has no home", tag)
		}
		files := maps.Clone(code.files)
		files[surveyControlPath] = surveyControl
		data := map[string]string{}
		for _, file := range code.embedded {
			data[file.path] = file.text
		}
		fmt.Printf("SURVEY %s mains=%v images=%q packages=%d files=%d embedded=%d unknown=%q conforming=%q pgx=%q\n", release, code.summary.Mains,
			code.summary.Images, code.summary.Packages, code.summary.Files, code.summary.Embedded, code.summary.Unknown, code.conforming, code.modules.requires[pgxModule])
		for _, place := range code.conforming {
			fmt.Printf("TSV\t%s\tconforming\t%s\n", release, place)
		}
		for _, main := range code.summary.Mains {
			fmt.Printf("TSV\t%s\tmain\t%s\n", release, main)
		}
		for _, control := range []bool{false, true} {
			scanned := code.files
			label := release
			if control {
				scanned = files
				label = release + "+control"
			}
			started := time.Now()
			flow, err := scanGoSQL(scanned, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			fmt.Printf("SCAN %s took %v rounds=%d nodes=%d computed=%d bound=%d\n", label, time.Since(started).Round(time.Millisecond), flow.number+1, len(flow.memo), len(flow.reads), len(flow.bound))
			surveyFlow(t, label, sources, flow, control)
		}
	}
}

func surveyFlow(t *testing.T, label string, sources map[string]string, flow *goFlow, control bool) {
	line := func(pos string) string {
		file, rest, _ := strings.Cut(pos, ":")
		number := 0
		fmt.Sscanf(rest, "%d", &number)
		text := sources[file]
		if text == "" {
			text = surveyControl
		}
		lines := strings.Split(text, "\n")
		if number >= 1 && number <= len(lines) {
			return surveyClean(lines[number-1])
		}
		return ""
	}
	kinds := map[string]int{}
	unresolved := map[origin][]string{}
	refusals := map[origin]string{}
	texts := map[origin]bool{}
	exempt, execs, psql := 0, 0, 0
	for _, sink := range flow.sinks {
		at := flow.program.position(sink.pos)
		kind := sink.kind
		if strings.HasSuffix(kind, "on a value whose type the check cannot resolve") {
			kind = "unresolved receiver"
		}
		kinds[kind]++
		if sink.exec {
			execs++
			if sink.psql {
				psql++
			}
		}
		nTexts, nUnknown := 0, 0
		for _, o := range sink.values.sorted() {
			switch o.kind {
			case textOrigin:
				nTexts++
				texts[o] = true
			case unknownOrigin:
				nUnknown++
				unresolved[o] = append(unresolved[o], at)
			}
		}
		if sink.exempt != "" {
			exempt++
		}
		fmt.Printf("TSV\t%s\tsink\t%s\t%s\ttexts=%d unresolved=%d exempt=%q psql=%v\t%s\n", label, at, sink.kind, nTexts, nUnknown, sink.exempt, sink.psql, line(at))
	}
	for o := range texts {
		for _, statement := range goStatements(o.text) {
			if statement == nil {
				refusals[o] = o.text
			}
		}
	}
	var wrappers []string
	for node := range flow.wrappers {
		name := "func literal"
		if decl, ok := node.(*ast.FuncDecl); ok {
			name = decl.Name.Name
			if decl.Recv != nil && len(decl.Recv.List) > 0 {
				name = types.ExprString(decl.Recv.List[0].Type) + "." + name
			}
		}
		wrappers = append(wrappers, flow.program.position(node.Pos())+"\t"+name)
	}
	slices.Sort(wrappers)
	for _, wrapper := range wrappers {
		fmt.Printf("TSV\t%s\twrapper\t%s\n", label, wrapper)
	}
	byReason := map[string]int{}
	all := originSet{}
	for o := range unresolved {
		all[o] = struct{}{}
	}
	for _, o := range all.sorted() {
		at := flow.program.position(o.pos)
		byReason[o.text]++
		reached := unresolved[o]
		record := "unresolved"
		if strings.Contains(o.text, "os/exec") || strings.Contains(o.text, "SQL client") || strings.Contains(o.text, " run of ") || strings.Contains(o.text, "command that runs") {
			record = "program"
		}
		fmt.Printf("TSV\t%s\t%s\t%s\t%s\tsinks=%d first-sink=%s\t%s\n", label, record, at, o.text, len(reached), reached[0], line(at))
	}
	refused := slices.Collect(maps.Keys(refusals))
	slices.SortFunc(refused, func(a, b origin) int { return int(a.pos) - int(b.pos) })
	for _, o := range refused {
		at := flow.program.position(o.pos)
		fmt.Printf("TSV\t%s\trefusal\t%s\ta resolved string with a piece that does not parse\t%q\t%s\n", label, at, surveyClean(o.text), line(at))
	}
	fmt.Printf("SURVEY %s sinks=%d kinds=%v exempt=%d exec=%d psql-runs=%d wrappers=%d distinct-texts=%d unresolved=%d refusals=%d\n",
		label, len(flow.sinks), kinds, exempt, execs, psql, len(wrappers), len(texts), len(unresolved), len(refusals))
	reasons := slices.Sorted(maps.Keys(byReason))
	for _, reason := range reasons {
		fmt.Printf("SURVEY %s reason %d %q\n", label, byReason[reason], reason)
	}
	reader := newSQLReader(false)
	if err := flow.read(reader); err != nil {
		fmt.Printf("SURVEY %s read error %v\n", label, err)
	}
	unknownWrites := 0
	for _, write := range reader.use.Writes {
		if write.Unknown != "" {
			unknownWrites++
		}
	}
	fmt.Printf("SURVEY %s reader writes=%d unknown-writes=%d names=%d outside=%d bounded=%q\n", label, len(reader.use.Writes), unknownWrites, len(reader.use.Names), len(reader.use.Outside), reader.use.Bounded)
	for _, listed := range reader.use.Outside {
		fmt.Printf("TSV\t%s\toutside\t%s\n", label, listed)
	}
	if !control {
		return
	}
	controlLine := func(needle string) string {
		for i, text := range strings.Split(surveyControl, "\n") {
			if strings.Contains(text, needle) {
				return fmt.Sprintf("zz_survey_control.go:%d", i+1)
			}
		}
		t.Fatalf("the control has no line with %q", needle)
		return ""
	}
	sqlLine, programLine, gitLine, proseLine := controlLine("SURVEY_CONTROL_TABLE"), controlLine("SURVEY_CONTROL_PROGRAM"), controlLine(`"git"`), controlLine("errSurveyProse = ")
	outsideLine := controlLine("SURVEY_CONTROL_OUTSIDE")
	planted, program, git, prose, outsideWrite, outsideListed := false, false, false, false, false, false
	for o, reached := range unresolved {
		at := flow.program.position(o.pos)
		for _, sink := range reached {
			switch {
			case strings.Contains(sink, sqlLine+":"):
				planted = true
			case strings.Contains(sink, programLine+":") && strings.Contains(o.text, "os/exec program"):
				program = true
			case strings.Contains(sink, gitLine+":"):
				git = true
			}
		}
		if strings.HasPrefix(at, surveyControlPath) {
			fmt.Printf("SURVEY %s CONTROL planted value counted: %s at %s (sinks %v)\n", label, o.text, at, reached)
		}
	}
	for o := range texts {
		if strings.Contains(o.text, "update failed: the claim moved") {
			prose = true
		}
	}
	for _, write := range reader.use.Writes {
		if strings.Contains(write.Unknown+write.At, proseLine+":") || strings.Contains(write.At, gitLine+":") {
			prose = true
		}
		if write.Unknown == "" && strings.Contains(write.At, outsideLine+":") {
			outsideWrite = true
		}
	}
	for _, listed := range reader.use.Outside {
		if strings.Contains(listed, outsideLine+":") {
			outsideListed = true
		}
		if strings.Contains(listed, surveyControlPath) {
			fmt.Printf("SURVEY %s CONTROL outside input listed: %s\n", label, listed)
		}
	}
	switch {
	case !planted:
		fmt.Printf("SURVEY %s CONTROL FAIL: the planted unresolved call is not counted\n", label)
		t.Errorf("%s: the planted unresolved call is not counted", label)
	case !program:
		fmt.Printf("SURVEY %s CONTROL FAIL: the planted unresolved os/exec program is not counted\n", label)
		t.Errorf("%s: the planted unresolved os/exec program is not counted", label)
	case !outsideWrite:
		fmt.Printf("SURVEY %s CONTROL FAIL: the UPDATE the planted outside program runs is not read as a write\n", label)
		t.Errorf("%s: the UPDATE the planted outside program runs is not read as a write", label)
	case !outsideListed:
		fmt.Printf("SURVEY %s CONTROL FAIL: the planted outside program is not listed\n", label)
		t.Errorf("%s: the planted outside program is not listed", label)
	case git:
		fmt.Printf("SURVEY %s CONTROL FAIL: the planted git run is counted\n", label)
		t.Errorf("%s: the planted git run is counted", label)
	case prose:
		fmt.Printf("SURVEY %s CONTROL FAIL: the planted prose string is counted\n", label)
		t.Errorf("%s: the planted prose string is counted", label)
	default:
		fmt.Printf("SURVEY %s CONTROL PASS: the planted call and program are counted, the outside program's UPDATE is a write and the program is listed, and the git run and the prose string are not\n", label)
	}
}
