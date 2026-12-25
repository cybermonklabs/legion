package main

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

type policy struct {
	set          *tables.Set
	fsys         fs.FS
	modulePath   string
	claims       []tables.ModuleClaim
	dirClaims    map[string]string
	importable   map[string]bool
	testOnly     map[string]bool
	moduleNotes  map[string]bool
	libNotes     map[string]bool
	wireFamilies []string
	eventsFiles  map[string]bool
	closures     map[string][]string
	fileModules  map[string]fileModuleAnswer
}

type fileModuleAnswer struct {
	module string
	err    error
}

func newPolicy(set *tables.Set, fsys fs.FS, modulePath string) (*policy, error) {
	claims := set.ModuleClaims()
	p := &policy{set: set, fsys: fsys, modulePath: modulePath, claims: claims, dirClaims: directoryClaims(claims),
		importable: map[string]bool{}, testOnly: map[string]bool{}, moduleNotes: map[string]bool{},
		libNotes: map[string]bool{}, eventsFiles: map[string]bool{},
		closures: map[string][]string{}, fileModules: map[string]fileModuleAnswer{}}
	for _, c := range claims {
		if c.Kind == tables.DirectoryClaim && c.Path == tables.WireRoot+"/"+c.Module {
			p.wireFamilies = append(p.wireFamilies, c.Path+"/")
		}
		if c.Path == tables.WireRoot+"/events/"+c.Module+".go" {
			p.eventsFiles[c.Path] = true
		}
	}
	pkgs, err := set.TreePackages()
	if err != nil {
		return nil, err
	}
	for _, pkg := range pkgs {
		if slices.ContainsFunc(pkg.Files, tables.IsNonTestGo) {
			p.importable[pkg.Dir] = true
		} else {
			p.testOnly[pkg.Dir] = true
		}
	}
	for _, m := range set.Modules {
		p.moduleNotes["dispatch-"+m.ID] = true
	}
	for _, m := range set.Modules {
		if m.ID != "lib" {
			continue
		}
		for _, note := range m.DependsOn {
			if p.moduleNotes[note] {
				continue
			}
			for _, claim := range set.NotePaths(note) {
				p.libNotes[path.Clean(claim)] = true
			}
		}
	}
	return p, nil
}

func (p *policy) Refusals(file, imp string) ([]string, error) {
	owner, err := p.fileModule(file)
	if err != nil || owner == "" {
		return nil, err
	}
	dir := path.Dir(file)
	target, own := p.packageDir(imp)
	var refused []string
	if contract := p.contractModule(dir); contract != "" && contract == owner {
		if !p.contractAllows(owner, imp, target, own) {
			refused = append(refused, contractPrefix+owner)
		}
	} else {
		if p.orderRefuses(owner, imp, target, own) {
			refused = append(refused, orderPrefix+owner)
		}
		if owner == "lib" && own && !p.libMayImport(target) {
			refused = append(refused, libEnvoyRule)
		}
	}
	if op := p.usecase(dir); op != "" && (pgx(imp) || own && target != dir && p.usecase(target) != "") {
		refused = append(refused, usecasePrefix+op)
	}
	if p.inWireRule(file) && !p.wireAllows(imp) {
		refused = append(refused, wireRule)
	}
	if own && cipherPackage(target) {
		refused = append(refused, cipherRule)
	}
	if own && p.importable[target] && tables.IsTestSupport(target) && !tables.IsTestSupport(dir) {
		refused = append(refused, testSupportRule)
	}
	slices.Sort(refused)
	return refused, nil
}

type refusalExplanation struct {
	module, note, why, fix string
	ownership              error
}

func (p *policy) explainRefusal(file, rule, imp string) refusalExplanation {
	module, err := p.fileModule(file)
	if err != nil {
		return refusalExplanation{ownership: err}
	}
	if module == "" {
		return refusalExplanation{ownership: fmt.Errorf("no module holds the file: no claim of a module note covers it")}
	}
	note := tables.ArchitectureDir + "/dispatch-" + module + ".md"
	why, fix := p.refusalReason(rule, module, note, imp)
	return refusalExplanation{module: module, note: note, why: why, fix: fix}
}

func (p *policy) refusalReason(rule, module, note, imp string) (why, fix string) {
	const remove = "remove the import, or move the code that needs it"
	switch {
	case strings.HasPrefix(rule, orderPrefix):
		target, own := p.packageDir(imp)
		if module == "lib" && (pgx(imp) || netHTTP(imp)) {
			return "lib imports neither pgx nor net/http", remove + " out of lib"
		}
		if !p.orderRefuses(module, imp, target, own) {
			return "the import is denied by this rule's import list", remove
		}
		held := p.holder(target)
		edge := "dispatch-" + held
		why := fmt.Sprintf("its depends_on does not reach %s, which holds the imported package", edge)
		move := fmt.Sprintf("%s into %s", remove, edge)
		if p.reachedByAnother(held, module) {
			move += " or into a module whose depends_on reaches it"
		}
		if len(p.set.DependencyProblems()) > 0 {
			return why + ", and the current depends_on order is invalid; repair that order before adding a dependency", move
		}
		if problems := p.set.EdgeProblems(module, held); len(problems) > 0 {
			messages := make([]string, 0, len(problems))
			for _, problem := range problems {
				messages = append(messages, problem.Message)
			}
			return fmt.Sprintf("%s; adding %s to depends_on would break the module order: %s", why, edge, strings.Join(messages, "; ")), move
		}
		return why, fmt.Sprintf("%s; or add %s to depends_on in %s", move, edge, note)
	case rule == libEnvoyRule:
		target, own := p.packageDir(imp)
		if !own || p.libMayImport(target) {
			return "the import is denied by this rule's import list", remove
		}
		if !p.importable[target] {
			source := "has no Go source package in the Envoy module"
			if p.testOnly[target] {
				source = "has only test Go files"
			}
			why := fmt.Sprintf("%s %s, but lib imports only packages with a non-test Go source file", target, source)
			if held := p.holder(target); held != "" {
				why += "; dispatch-" + held + " holds the imported package, but that does not make it importable"
			}
			return why, remove + " out of lib"
		}
		why := fmt.Sprintf("lib imports only Envoy packages with non-test Go source; a module must hold the package, it must be internal/contracts, or a non-module note in lib's depends_on must claim its exact path; no module holds %s and no allowed exact note claim covers it", target)
		claimer := p.set.NoteClaiming(target)
		if claimer == "" || p.moduleNotes[claimer] {
			return why, fmt.Sprintf("%s out of lib, since no note claims %s by its own path", remove, target)
		}
		if len(p.set.DependencyProblems()) > 0 {
			return why + ", and the current depends_on order is invalid; repair that order before adding a dependency", remove + " out of lib"
		}
		return why, fmt.Sprintf("%s out of lib; or add %s to depends_on in %s, since that note claims %s by its own path", remove, claimer, note, target)
	case strings.HasPrefix(rule, contractPrefix):
		return "a contract package imports only the standard library but net/http, routing, model, the packages of lib and the wire families of its module's closure",
			remove + " out of the contract package"
	case strings.HasPrefix(rule, usecasePrefix):
		return "a use case imports neither pgx nor another use case", remove + " out of the use case"
	case rule == wireRule:
		return "a wire family imports only the standard library but net/http, and dispatchwire", remove + " out of the wire family"
	case rule == cipherRule:
		return "Dispatch imports only the published packages of Cipher, never internal/cipher or internal/ciphertoken",
			"import the published package of Cipher that serves it, or remove the import"
	case rule == testSupportRule:
		return "only a test imports a package of test support",
			"move the import into a _test.go file, or move the code that needs it into a package of test support"
	default:
		return "the import is denied by this rule's import list", remove
	}
}

func (p *policy) Rules() []string {
	held := map[string]bool{}
	support := false
	for dir := range p.importable {
		held[p.holder(dir)] = true
		support = support || tables.IsTestSupport(dir)
	}
	var names []string
	for _, m := range p.set.Modules {
		if !held[m.ID] && !claimsSourceFile(p.fsys, p.claims, m.ID) {
			continue
		}
		if m.ID == "lib" || slices.ContainsFunc(p.set.Modules, func(n tables.Module) bool {
			return n.ID != m.ID && held[n.ID] && !slices.Contains(p.closure(m.ID), n.ID)
		}) {
			names = append(names, orderPrefix+m.ID)
		}
		if m.ID == "lib" {
			names = append(names, libEnvoyRule)
		}
	}
	for dir := range p.importable {
		if m := p.contractModule(dir); m != "" {
			names = append(names, contractPrefix+m)
		}
		if op := p.usecase(dir); op != "" {
			names = append(names, usecasePrefix+op)
		}
	}
	wire := len(p.wireFamilies) > 0 || len(p.eventsFiles) > 0
	code := false
	for _, c := range p.claims {
		if _, ok := tables.EnvoyRel(c.Path); ok && (c.Kind == tables.DirectoryClaim || tables.IsNonTestGo(c.Path)) {
			code = true
		}
	}
	if wire {
		names = append(names, wireRule)
	}
	if code {
		names = append(names, cipherRule)
		if support {
			names = append(names, testSupportRule)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (p *policy) fileModule(file string) (string, error) {
	answer, ok := p.fileModules[file]
	if !ok {
		held := true
		if rest, below := strings.CutPrefix(path.Dir(file), tables.WireRoot+"/"); below {
			top, _, _ := strings.Cut(rest, "/")
			_, claimed := p.dirClaims[tables.WireRoot+"/"+top]
			held = claimed || p.claimsFile(file)
		}
		if held {
			answer.module, answer.err = p.set.ModuleOf(file)
		}
		p.fileModules[file] = answer
	}
	return answer.module, answer.err
}

func (p *policy) claimsFile(file string) bool {
	return slices.ContainsFunc(p.claims, func(c tables.ModuleClaim) bool {
		switch c.Kind {
		case tables.FileClaim:
			return c.Path == file
		case tables.GlobClaim:
			matched, _ := path.Match(c.Path, file)
			return matched
		}
		return false
	})
}

func (p *policy) holder(dir string) string { return packageHolder(p.set, p.dirClaims, dir) }

func packageHolder(set *tables.Set, dirClaims map[string]string, dir string) string {
	if rest, ok := strings.CutPrefix(dir, tables.WireRoot+"/"); ok {
		top, _, _ := strings.Cut(rest, "/")
		if _, claimed := dirClaims[tables.WireRoot+"/"+top]; !claimed {
			return ""
		}
	}
	return set.PackageModule(dir)
}

func directoryClaims(claims []tables.ModuleClaim) map[string]string {
	modules := map[string]string{}
	for _, c := range claims {
		if c.Kind == tables.DirectoryClaim {
			modules[c.Path] = c.Module
		}
	}
	return modules
}

func (p *policy) packageDir(imp string) (string, bool) {
	if imp == p.modulePath {
		return tables.EnvoyTree, true
	}
	rel, ok := strings.CutPrefix(imp, p.modulePath+"/")
	return tables.EnvoyTree + "/" + rel, ok
}

func (p *policy) closure(m string) []string {
	closure, ok := p.closures[m]
	if !ok {
		closure = p.set.Closure(m)
		p.closures[m] = closure
	}
	return closure
}

func (p *policy) reachedByAnother(held, importer string) bool {
	return slices.ContainsFunc(p.set.Modules, func(m tables.Module) bool {
		return m.ID != held && m.ID != importer && slices.Contains(p.closure(m.ID), held)
	})
}

func (p *policy) orderRefuses(owner, imp, target string, own bool) bool {
	if owner == "lib" && (pgx(imp) || netHTTP(imp)) {
		return true
	}
	if !own || !p.importable[target] {
		return false
	}
	held := p.holder(target)
	return held != "" && held != owner && !slices.Contains(p.closure(owner), held)
}

func (p *policy) libMayImport(target string) bool {
	return p.importable[target] && (p.holder(target) != "" || target == contractsDir || p.libNotes[target])
}

func (p *policy) contractModule(dir string) string {
	if path.Base(dir) != "contract" || !p.importable[dir] {
		return ""
	}
	if m, ok := p.dirClaims[path.Dir(dir)]; ok && p.holder(dir) == m {
		return m
	}
	return ""
}

func (p *policy) contractAllows(m, imp, target string, own bool) bool {
	switch {
	case netHTTP(imp) || pgx(imp):
		return false
	case standard(imp), imp == p.modulePath+"/internal/dispatch/platform/routing", imp == p.modulePath+"/internal/dispatch/model":
		return true
	case !own || !p.importable[target]:
		return false
	}
	held := p.holder(target)
	if held == "lib" {
		return true
	}
	return (held == m || slices.Contains(p.closure(m), held)) && under(target, tables.WireRoot+"/"+held)
}

func (p *policy) usecase(dir string) string {
	if !p.importable[dir] || p.holder(dir) != "usecases" {
		return ""
	}
	for _, c := range p.claims {
		if below, ok := strings.CutPrefix(dir, c.Path+"/"); ok && c.Module == "usecases" && c.Kind == tables.DirectoryClaim {
			return strings.ReplaceAll(below, "/", "-")
		}
	}
	return ""
}

func (p *policy) inWireRule(file string) bool {
	return p.eventsFiles[file] || slices.ContainsFunc(p.wireFamilies, func(prefix string) bool {
		return strings.HasPrefix(file, prefix)
	})
}

func (p *policy) wireAllows(imp string) bool {
	root := p.modulePath + "/dispatchwire"
	return !netHTTP(imp) && (standard(imp) || imp == root || strings.HasPrefix(imp, root+"/"))
}

func standard(imp string) bool {
	first, _, _ := strings.Cut(imp, "/")
	return !strings.Contains(first, ".")
}

func pgx(imp string) bool { return strings.HasPrefix(imp, "github.com/jackc/pgx/") }

func netHTTP(imp string) bool { return imp == "net/http" || strings.HasPrefix(imp, "net/http/") }

func cipherPackage(dir string) bool {
	return under(dir, tables.EnvoyTree+"/internal/cipher") || under(dir, tables.EnvoyTree+"/internal/ciphertoken")
}
