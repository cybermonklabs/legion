//go:build cgo

package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

// partTarget is an expression, by its text, inside a function of a file whose path ends in file.
type partTarget struct{ file, fn, expr string }

// partTargets are the expressions whose values make the program and the sh argument of the
// os/exec call at internal/capabilities/image.go:487 at PR 1s's head, and the values they read.
var partTargets = []partTarget{
	{"internal/capabilities/image.go", "Image.launch", "img.Launch"},
	{"internal/capabilities/image.go", "Image.launch", `"exec " + img.Launch + " " + args`},
	{"internal/capabilities/image.go", "envValue", "env[i]"},
	{"internal/capabilities/image.go", "envValue", "env"},
	{"internal/capabilities/image.go", "browser", "img.WorkDir"},
	{"internal/capabilities/image.go", "browser", "path"},
	{"internal/omplaunch/omplaunch.go", "ResolveInvocation", "invocation"},
	{"internal/omplaunch/omplaunch.go", "ResolveInvocation", "match"},
	{"internal/omplaunch/omplaunch.go", "ResolveInvocation", "mise"},
	{"internal/omplaunch/omplaunch.go", "ResolveInvocation", "omp"},
	{"internal/omplaunch/omplaunch.go", "configuredPath", "configured"},
	{"internal/omplaunch/omplaunch.go", "resolveMiseOmp", "install"},
	{"internal/omplaunch/omplaunch.go", "WithPrefix", "prefix"},
	{"internal/runtime/shellprefix/shellprefix.go", "Command", "argv"},
	{"internal/runtime/shellprefix/shellprefix.go", "Command", "words"},
	{"internal/daemon/bootgate.go", "gateEnvironment", "env"},
	{"internal/daemon/bootgate.go", "gateEnvironment", "block.PaneEnv"},
	{"internal/daemon/bootgate.go", "gateEnvironment", "block.PiConfigFiles"},
	{"internal/daemon/bootgate.go", "gateEnvironment", "pairs"},
	{"internal/daemon/bootgate.go", "gateEnvironment", "value"},
	{"internal/daemon/bootgate.go", "environPairs", "env[name]"},
	{"internal/daemon/bootgate.go", "environPairs", "name"},
	{"internal/shim/config.go", "ReadProviderEnv", "name"},
	{"internal/shim/config.go", "ReadProviderEnv", "body"},
	{"internal/runtime/tmux/environment.go", "PaneUserEnvironment", "environ"},
	{"internal/podsafety/podsafety.go", "Apply", "pair"},
	{"cmd/legion/probe_image.go", "runProbeImage", "omp"},
	{"cmd/legion/probe_image.go", "runProbeImage", "workDir"},
	{"cmd/legion/probe_image.go", "checkRoleOverlays", "entry.files"},
	{"internal/capabilities/overlays.go", "Image.withOverlays", "list"},
	{"internal/daemon/daemon_tmux.go", "checkPaneRoleOverlays", "value.Files"},
}

// TestPR1sParts2 is a scratch run for INFRA-10310 PR 1 (not for merge): it scans PR 1s's head and
// prints the refusals of the os/exec calls in internal/capabilities, then each value of each
// expression of partTargets with the place that makes it.
func TestPR1sParts2(t *testing.T) {
	t.Chdir("../../../..")
	go func() {
		for i, at := range []time.Duration{4 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
			time.Sleep(time.Until(debugStarted.Add(at)))
			f, err := os.Create(fmt.Sprintf("/tmp/cpu%d.prof", i+1))
			if err != nil {
				fmt.Printf("PROFERR %v\n", err)
				return
			}
			if err := pprof.StartCPUProfile(f); err != nil {
				fmt.Printf("PROFERR %v\n", err)
				return
			}
			time.Sleep(45 * time.Second)
			buf := make([]byte, 1<<24)
			n := runtime.Stack(buf, true)
			for _, block := range strings.Split(string(buf[:n]), "\n\n") {
				if strings.Contains(block, "TestPR1sParts2") {
					for _, line := range strings.Split(block, "\n") {
						fmt.Printf("STACK%d %s\n", i+1, line)
					}
				}
			}
			pprof.StopCPUProfile()
			f.Close()
			os.WriteFile(fmt.Sprintf("/tmp/cpu%d.done", i+1), nil, 0o644)
			runtime.GC()
			if h, err := os.Create(fmt.Sprintf("/tmp/heap%d.prof", i+1)); err == nil {
				_ = pprof.Lookup("heap").WriteTo(h, 0)
				h.Close()
				os.WriteFile(fmt.Sprintf("/tmp/heap%d.done", i+1), nil, 0o644)
			}
		}
	}()
	go func() {
		for {
			time.Sleep(10 * time.Second)
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			fmt.Printf("MEM round=%d heap=%dMiB sys=%dMiB gc=%d goroutines=%d at %v\n", debugRoundNow.Load(), m.HeapAlloc>>20, m.Sys>>20, m.NumGC, runtime.NumGoroutine(), time.Since(debugStarted).Round(time.Second))
		}
	}()
	ref := "0c57b675965561b91e42ff321f980efc17e5c50f"
	sources, err := releaseSources(ref)
	if err != nil {
		t.Fatal(err)
	}
	code, err := shippedSources(sources)
	if err != nil {
		t.Fatal(err)
	}
	s := code.summary
	fmt.Printf("SHIPPED2 %s mains=%d packages=%d images=%q mainlist=%v\n", ref[:8], len(s.Mains), s.Packages, s.Images, s.Mains)
	data := map[string]string{}
	for _, file := range code.embedded {
		data[file.path] = file.text
	}
	flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("SCAN_DONE at %v\n", time.Since(debugStarted).Round(time.Second))
	maxTexts, maxAt := 0, ""
	for _, sink := range flow.sinks {
		texts := 0
		for o := range sink.values {
			if o.kind == textOrigin || o.kind == baseOrigin {
				texts++
			}
			if stringsOnly(o) || o.kind == unknownOrigin && o.text == pastUnknowns {
				fmt.Printf("BOUNDSINK exec=%v kind=%s at=%s reason=%q from=%s\n", sink.exec, sink.kind, flow.program.position(sink.pos), o.text, flow.program.position(o.pos))
			}
		}
		if !sink.exec && texts > maxTexts {
			maxTexts, maxAt = texts, flow.program.position(sink.pos)
		}
	}
	fmt.Printf("SINKTEXTS max=%d at=%s sinks=%d\n", maxTexts, maxAt, len(flow.sinks))
	fmt.Printf("BOUND2 %s sinks=%d bounded=%q\n", ref[:8], len(flow.sinks), flow.bounded)
	for _, sink := range flow.sinks {
		at := flow.program.position(sink.pos)
		if !sink.exec || !strings.Contains(at, "internal/capabilities/") {
			continue
		}
		for _, o := range sink.values.sorted() {
			kind := partKinds[o.kind]
			if kind == "" {
				kind = fmt.Sprint(o.kind)
			}
			fmt.Printf("VALUE2 sink=%s kind=%s text=%q at=%s\n", at, kind, o.text, flow.program.position(o.pos))
		}
	}
	for _, target := range partTargets {
		found := 0
		for _, pkg := range flow.program.packages {
			for _, file := range pkg.files {
				name := flow.program.fileset.Position(file.Pos()).Filename
				if !strings.HasSuffix(name, target.file) {
					continue
				}
				for _, decl := range file.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok || fn.Body == nil {
						continue
					}
					fnName := fn.Name.Name
					if fn.Recv != nil && len(fn.Recv.List) > 0 {
						fnName = strings.TrimPrefix(types.ExprString(fn.Recv.List[0].Type), "*") + "." + fnName
					}
					if fnName != target.fn {
						continue
					}
					seen := map[string]bool{}
					ast.Inspect(fn.Body, func(n ast.Node) bool {
						expr, ok := n.(ast.Expr)
						if !ok || types.ExprString(expr) != target.expr {
							return true
						}
						found++
						for _, o := range flow.eval(expr, nil).sorted() {
							kind := partKinds[o.kind]
							if kind == "" {
								kind = fmt.Sprint(o.kind)
							}
							where, fnAt, line := "nopos", "-", "-"
							if o.pos.IsValid() {
								where, fnAt, line = flow.program.position(o.pos), partFunc(flow, o.pos), partLine(flow, code.files, o.pos)
							}
							text := o.text
							if len(text) > 200 {
								text = text[:200] + "..."
							}
							key := kind + text + where
							if seen[key] {
								continue
							}
							seen[key] = true
							fmt.Printf("TARGET %s %s %q kind=%s text=%q at=%s func=%s line=%q\n", target.file, target.fn, target.expr, kind, text, where, fnAt, line)
						}
						return false
					})
				}
			}
		}
		fmt.Printf("TARGET_DONE %s %s %q found=%d\n", target.file, target.fn, target.expr, found)
		os.Stdout.Sync()
	}
	// ESCAPE: each escaping expression whose lists reach a list of interest; UNKNOWNWRITE: the
	// writes whose base holds an unknown value, which mark every escaping list.
	interest := []string{"podsafety/podsafety.go:", "daemon/bootgate.go:11", "shim/config.go:", "capabilities/overlays.go:", "cmd/legion/probe_image.go:", "capabilities/image.go:"}
	interesting := func(at string) bool {
		for _, s := range interest {
			if strings.Contains(at, s) {
				return true
			}
		}
		return false
	}
	shown := 0
	for _, e := range flow.escaping {
		for o := range flow.reachable(flow.eval(e, nil)) {
			at := flow.program.position(o.node.Pos())
			if interesting(at) && shown < 200 {
				shown++
				fmt.Printf("ESCAPE expr=%s at=%s list=%s line=%q\n", types.ExprString(e), flow.program.position(e.Pos()), at, partLine(flow, code.files, o.node.Pos()))
			}
		}
	}
	unknowns := 0
	for _, w := range flow.writes {
		if w.fresh {
			continue
		}
		values := flow.eval(w.base, nil)
		if w.deep {
			values = flow.reachable(values)
		}
		for _, o := range values.sorted() {
			if o.kind == unknownOrigin && unknowns < 40 {
				unknowns++
				fmt.Printf("UNKNOWNWRITE at=%s base=%s why=%q whyat=%s line=%q\n", flow.program.position(w.pos), types.ExprString(w.base), o.text, flow.program.position(o.pos), partLine(flow, code.files, w.pos))
				break
			}
		}
	}
	fmt.Printf("ESCAPES_DONE shown=%d unknownwrites=%d\n", shown, unknowns)
}
