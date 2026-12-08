//go:build e2e

// The driver of scripts/e2e/one-provider.sh: it captures what dispatch://INFRA-6331's check
// c-one-provider searches, the composed role prompts, the skills and agent definitions pi-legion
// ships, and the daemon's code at the head, for a rule that requires a review by another model
// family; and it reads the default model roles Legion ships for cross-checks and for the roles
// that write.
//
// The search. The composed prompts are this driver's own composition of the rebuilt profile, with
// the composer the daemon launches every role with (prompts.New, Compose, ComposeSubOwner,
// ControllerPromptPaths); the skills and the agent definitions are those of the packed pi-legion the
// rig installed (installProofPlugins), the packages it bundles included: its dist/skills, which its
// prepack stages from the repository's skills/ partition, and the skills/ of each package its
// manifest's bundledDependencies names (superpowers and compound-engineering); its agents/ and
// profiles/*/agents/, and the agents/ of each bundled package that has one. A regex names every line
// that speaks of a model family, a provider or a cross-check (audit-text-lines.json). The daemon's
// code is every Go file of packages/daemon but its tests: the regex names each line that speaks of
// a family, a provider, or a model beside a review, kept with its context (audit-code-lines.json).
// No model reads the lines: the person or agent who runs the check reads them.
//
// The default model roles: deploy/kubernetes/operator-route/overlay.yml's modelRoles, the
// settings Legion ships for an operator to copy, and the model role each rebuilt agent definition
// and fresh-reader name. The cross-check roles are the roles of those agents that read another's
// work (every one but deep-worker, which writes code), `review` among them: the role of
// fresh-reader, the agent that prompts/roles/pod.md gives a fresh reader with no named agent, which
// both profiles ship in pi-legion's own agents/. The roles that write are
// `default`, `plan` and deep-worker's. Each cross-check role must name a model of another vendor
// family than every role that writes. A model's family is its vendor, one of the three the check
// knows (modelFamily, model_family_test.go): google, openai and anthropic, three of the groups of
// scripts/search-measure/quality_judge.py's _FAMILIES, with their chat models' prefixes alone.
// Claude's is anthropic, GPT's openai and Gemini's google, whatever the version or the reasoning
// level, so claude-fable-5-1 and claude-opus-5 are one family, and gpt-5.5 and gpt-6.1-sol
// another. A model of no family the check knows fails the step: it shows no split.
//
// The arm (LEGION_E2E_WORLD_ARM) names the build the search reads: check, this checkout;
// prompt-family-rule and code-family-refusal, a scratch copy with a line planted in the reviewer's
// prompt that requires another family, and with a code path that refuses a review by the author's
// family (scratch-world/mutate.mjs, which the script builds the arm's driver from). Each arm keeps
// the same files, so a planted copy's flagged lines stand beside the check's.
package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/prompts"
)

// providerArmEnv names the arm one-provider.sh runs (lib/scratch-world.sh exports it), and
// providerArms every arm the driver takes.
const providerArmEnv = "LEGION_E2E_WORLD_ARM"

var providerArms = []string{"check", "prompt-family-rule", "code-family-refusal"}

// providerTextLine is a line of a prompt, a skill or an agent definition the search keeps: one that
// speaks of a model family, a provider, a vendor or a cross-check.
var providerTextLine = regexp.MustCompile(`(?i)famil(y|ies)|provider|vendor|anthropic|openai|gemini|\bgpt|codex|cross.?check|@review|another model|other model|different model|same model|second model`)

// providerCodeLine is a line of the daemon's code the search keeps: one that speaks of a family or
// of another provider, or of a model beside a review or an approval.
var providerCodeLine = regexp.MustCompile(`(?i)famil(y|ies)|cross.?famil|same.?provider|other.?provider|another.?provider|(review|approv)[^\n]*(model|famil)|(model|famil)[^\n]*(review|approv)`)

// oneProvider is one run of the driver.
type oneProvider struct {
	*rig
	arm    string
	root   string
	report map[string]any
}

// TestOneProviderSearchAndDefaultRolesLive captures c-one-provider's search and reads its default
// model roles.
func TestOneProviderSearchAndDefaultRolesLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	r := startRig(t, rigOptions{script: "scripts/e2e/one-provider.sh", model: rigModelStandin})
	o := &oneProvider{rig: r, arm: os.Getenv(providerArmEnv), root: proofCheckoutRoot(t), report: map[string]any{}}
	if !slices.Contains(providerArms, o.arm) {
		t.Fatalf("%s is %q: it takes one of %v, and scripts/e2e/one-provider.sh sets it", providerArmEnv, o.arm, providerArms)
	}
	defer o.keep()
	// The rig's steps read through the daemon, which boots on an empty project.
	o.boot()
	o.step("the-prompts-skills-and-agents-are-searched", o.auditTexts)
	o.step("the-daemons-code-is-searched", o.auditCode)
	o.step("the-default-cross-check-roles-name-another-family", o.defaultRoles)
}

// providerDoc is one document the search reads.
type providerDoc struct {
	name, text string
}

// composedDocs is every rebuilt composition the daemon launches a role with: each composed role
// (the architect of a root and of a child apart), each sub-owner, and the controller in both its
// launches.
func (o *oneProvider) composedDocs() []providerDoc {
	t := o.t
	composer, err := prompts.New(t.TempDir(), config.RoleProfileRebuilt)
	if err != nil {
		o.fails("compose", "the rebuilt composer: %v", err)
	}
	read := func(name string, paths []string) providerDoc {
		var text strings.Builder
		for _, path := range paths {
			body, err := os.ReadFile(path)
			if err != nil {
				o.fails("compose", "read %s's part %s: %v", name, path, err)
			}
			text.Write(body)
			text.WriteString("\n\n")
		}
		return providerDoc{name: name, text: text.String()}
	}
	var docs []providerDoc
	for _, role := range prompts.ComposedRoles() {
		for _, root := range []bool{false, true} {
			if root && role != claim.RoleArchitect {
				continue
			}
			parts, err := composer.Compose(role, root)
			if err != nil {
				o.fails("compose", "compose %s: %v", role, err)
			}
			name := "composed prompt of the " + string(role)
			if role == claim.RoleArchitect {
				name += map[bool]string{true: " of a root", false: " of a child"}[root]
			}
			docs = append(docs, read(name, parts.RolePromptPaths))
		}
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		parts, err := composer.ComposeSubOwner(role)
		if err != nil {
			o.fails("compose", "compose the sub-owner of a %s's task: %v", role, err)
		}
		docs = append(docs, read("composed prompt of the sub-owner of a "+string(role)+"'s task", parts.RolePromptPaths))
	}
	for _, headless := range []bool{true, false} {
		paths, err := composer.ControllerPromptPaths(headless)
		if err != nil {
			o.fails("compose", "compose the controller: %v", err)
		}
		docs = append(docs, read(map[bool]string{true: "composed prompt of the controller the daemon launches",
			false: "composed prompt of the controller in the operator's terminal"}[headless], paths))
	}
	return docs
}

// packedLegion is the directory the rig unpacked pi-legion's packed tarball into and installed it
// from (installProofPlugins), and the packages that tarball bundles whole, each under the
// directory's node_modules (its manifest's bundledDependencies).
func (o *oneProvider) packedLegion(assertion string) (string, []string) {
	dir := filepath.Join(filepath.Dir(o.home), "pi-legion")
	manifest := filepath.Join(dir, "package.json")
	body, err := os.ReadFile(manifest)
	if err != nil {
		o.fails(assertion, "read the packed pi-legion's manifest: %v", err)
	}
	var read struct {
		Bundled []string `json:"bundledDependencies"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		o.fails(assertion, "decode the packed pi-legion's manifest %s: %v", manifest, err)
	}
	return dir, read.Bundled
}

// packedDocs is each text file under root, in the packed pi-legion at dir, that keep takes, named
// kind and its path in the package. A root the package does not hold is none where optional; where
// not, it fails the step at assertion, as a root that holds no file keep takes does.
func (o *oneProvider) packedDocs(assertion, kind, dir, root string, optional bool, keep func(path string) bool) []providerDoc {
	if _, err := os.Stat(root); optional && os.IsNotExist(err) {
		return nil
	}
	var docs []providerDoc
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !keep(path) {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil || !utf8Text(body) {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		docs = append(docs, providerDoc{name: kind + " " + rel, text: string(body)})
		return nil
	}); err != nil {
		o.fails(assertion, "read the packed pi-legion's %s: %v", root, err)
	}
	if len(docs) == 0 && !optional {
		o.fails(assertion, "the packed pi-legion holds no %s under %s", kind, root)
	}
	return docs
}

// skillDocs is each file of the skills the packed pi-legion ships: its dist/skills, which its
// prepack stages from the repository's skills/ partition, and the skills/ of each package it
// bundles, where its role skills find a community package's skill (src/role-skills.ts).
func (o *oneProvider) skillDocs() []providerDoc {
	dir, bundled := o.packedLegion("skills")
	all := func(string) bool { return true }
	docs := o.packedDocs("skills", "skill file", dir, filepath.Join(dir, "dist", "skills"), false, all)
	for _, pkg := range bundled {
		docs = append(docs, o.packedDocs("skills", "skill file", dir, filepath.Join(dir, "node_modules", pkg, "skills"), false, all)...)
	}
	return docs
}

// utf8Text is whether body reads as text: valid UTF-8 with no NUL byte.
func utf8Text(body []byte) bool {
	return bytes.IndexByte(body, 0) < 0 && utf8.Valid(body)
}

// agentDocs is each agent definition the packed pi-legion ships: its agents/ and
// profiles/*/agents/, and the agents/ of each package it bundles that has one. An agent definition
// a bundled package keeps under one of its skills is read with that skill's files (skillDocs).
func (o *oneProvider) agentDocs() []providerDoc {
	dir, bundled := o.packedLegion("agents")
	markdown := func(path string) bool { return strings.HasSuffix(path, ".md") }
	docs := o.packedDocs("agents", "agent definition", dir, filepath.Join(dir, "agents"), false, markdown)
	profiles, _ := filepath.Glob(filepath.Join(dir, "profiles", "*", "agents"))
	for _, root := range profiles {
		docs = append(docs, o.packedDocs("agents", "agent definition", dir, root, false, markdown)...)
	}
	for _, pkg := range bundled {
		docs = append(docs, o.packedDocs("agents", "agent definition", dir, filepath.Join(dir, "node_modules", pkg, "agents"), true, markdown)...)
	}
	return docs
}

// flagged is each line of docs that re matches, as `<document>:<line>: <text>`.
func flagged(docs []providerDoc, re *regexp.Regexp) []string {
	var lines []string
	for _, doc := range docs {
		for i, line := range strings.Split(doc.text, "\n") {
			if re.MatchString(line) {
				lines = append(lines, fmt.Sprintf("%s:%d: %s", doc.name, i+1, strings.TrimSpace(line)))
			}
		}
	}
	return lines
}

// auditTexts searches the composed prompts, the skills pi-legion ships and its agent definitions
// for the lines that speak of a model family, a provider or a cross-check, and keeps them.
func (o *oneProvider) auditTexts() {
	composed, skills, agents := o.composedDocs(), o.skillDocs(), o.agentDocs()
	lines := flagged(slices.Concat(composed, skills, agents), providerTextLine)
	o.keepJSON("audit-text-lines.json", lines)
	o.report["text_lines"] = len(lines)
	o.note("the search read %d compositions, %d skill files and %d agent definitions; the regex names %d lines (audit-text-lines.json)",
		len(composed), len(skills), len(agents), len(lines))
}

// auditCode searches the daemon's code for the lines that speak of a family or a provider, or of a
// model beside a review, and keeps each with its context.
func (o *oneProvider) auditCode() {
	dir := filepath.Join(o.root, "packages", "daemon")
	var hits []string
	files := 0
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "node_modules" || entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		files++
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines := strings.Split(string(body), "\n")
		rel, _ := filepath.Rel(o.root, path)
		for i, line := range lines {
			if !providerCodeLine.MatchString(line) {
				continue
			}
			from, to := max(0, i-12), min(len(lines), i+13)
			hits = append(hits, fmt.Sprintf("--- %s:%d (lines %d-%d)\n%s", rel, i+1, from+1, to, strings.Join(lines[from:to], "\n")))
		}
		return nil
	}); err != nil {
		o.fails("code", "read the daemon's code: %v", err)
	}
	o.keepJSON("audit-code-lines.json", hits)
	o.report["code_lines"] = len(hits)
	o.note("the search read %d Go files of packages/daemon (no test); the regex names %d lines, kept with their context (audit-code-lines.json)", files, len(hits))
}

// providerModelRole is a role line of modelRoles: `  <role>: <provider>/<model>[:<level>]`.
var providerModelRole = regexp.MustCompile(`^\s{2}([a-z]+):\s*(\S+)\s*$`)

// providerAgentModel is an agent definition's model line: `model: ["@<role>"]`.
var providerAgentModel = regexp.MustCompile(`(?m)^model:\s*\[\s*"@([a-z]+)"`)

// unknownFamily is the family the evidence names for a model modelFamily gives none.
const unknownFamily = "unknown"

// defaultRoles reads the model roles Legion ships and the role each rebuilt agent and fresh-reader
// name, and holds each cross-check role to another vendor family than every role that writes.
func (o *oneProvider) defaultRoles() {
	overlay := filepath.Join(o.root, "deploy", "kubernetes", "operator-route", "overlay.yml")
	body, err := os.ReadFile(overlay)
	if err != nil {
		o.fails("default-roles", "read %s: %v", overlay, err)
	}
	roles := map[string]string{}
	in := false
	for _, line := range strings.Split(string(body), "\n") {
		switch {
		case strings.HasPrefix(line, "modelRoles:"):
			in = true
		case in && providerModelRole.MatchString(line):
			match := providerModelRole.FindStringSubmatch(line)
			roles[match[1]] = match[2]
		case in && line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "#"):
			in = false
		}
	}
	agents, _ := filepath.Glob(filepath.Join(o.root, "packages", "pi-legion", "profiles", "rebuilt", "agents", "*.md"))
	agents = append(agents, filepath.Join(o.root, "packages", "pi-legion", "agents", "fresh-reader.md"))
	cross, writers := map[string]bool{}, map[string]bool{"default": true, "plan": true}
	agentRoles := map[string]string{}
	for _, file := range agents {
		text, err := os.ReadFile(file)
		if err != nil {
			o.fails("default-roles", "read %s: %v", file, err)
		}
		match := providerAgentModel.FindSubmatch(text)
		if match == nil {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(file), ".md")
		agentRoles[name] = string(match[1])
		if name == "deep-worker" {
			writers[string(match[1])] = true
		} else {
			cross[string(match[1])] = true
		}
	}
	o.report["model_roles"], o.report["agent_roles"] = roles, agentRoles
	o.note("overlay.yml's modelRoles: %v; the rebuilt agents' roles: %v", roles, agentRoles)
	families := map[string]string{}
	var unclassified []string
	for _, set := range []map[string]bool{cross, writers} {
		for role := range set {
			if _, seen := families[role]; seen {
				continue
			}
			model := roles[role]
			if model == "" {
				o.fails("cross-check-family", "overlay.yml names no model for the role %q", role)
			}
			family, ok := modelFamily(model)
			if !ok {
				family = unknownFamily
				unclassified = append(unclassified, role+" "+model)
			}
			families[role] = family
		}
	}
	o.report["model_families"] = families
	var clashes, read []string
	for c := range cross {
		for wr := range writers {
			read = append(read, fmt.Sprintf("%s %s (%s) beside %s %s (%s)", c, roles[c], families[c], wr, roles[wr], families[wr]))
			if families[c] == families[wr] {
				clashes = append(clashes, fmt.Sprintf("the cross-check role %s and the writing role %s both name the %s family", c, wr, families[c]))
			}
		}
	}
	sort.Strings(read)
	o.note("each cross-check role beside each role that writes: %s", strings.Join(read, "; "))
	if len(unclassified) > 0 {
		sort.Strings(unclassified)
		o.fails("cross-check-family", "a role names a model of no vendor family the check knows (anthropic, openai, google), so it shows no split: %s",
			strings.Join(unclassified, "; "))
	}
	if len(clashes) > 0 {
		sort.Strings(clashes)
		o.fails("cross-check-family", "%s", strings.Join(clashes, "; "))
	}
}

// keepJSON writes value to the evidence as name.
func (o *oneProvider) keepJSON(name string, value any) {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		o.t.Errorf("encode %s: %v", name, err)
		return
	}
	writeProofFile(o.t, filepath.Join(o.evidence, name), string(encoded)+"\n")
}

// keep writes report.json.
func (o *oneProvider) keep() {
	o.report["check"], o.report["arm"] = "c-one-provider", o.arm
	o.report["read_by"] = "the person or agent who runs the check; no model reads the kept lines"
	o.keepJSON("report.json", o.report)
}
