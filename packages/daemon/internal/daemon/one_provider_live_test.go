//go:build e2e

// The driver of scripts/e2e/one-provider.sh: dispatch://INFRA-6331's check c-one-provider. It
// searches the composed role prompts, the skills and agent definitions pi-legion ships, and the
// daemon's code at the head for a rule that requires a review by another model family; reads the
// default model roles Legion ships for cross-checks and for the roles that write; and runs a scratch
// project from the head with every model role set to models of one provider, in which an architect
// takes a spec through its review and a reviewer reviews a pull request whose acceptance its
// architect then makes.
//
// The search. The composed prompts are this driver's own composition of the rebuilt profile, with
// the composer the daemon launches every role with (prompts.New, Compose, ComposeSubOwner,
// ControllerPromptPaths); the skills and the agent definitions are those of the packed pi-legion the
// rig installed (installProofPlugins), the packages it bundles included: its dist/skills, which its
// prepack stages from the repository's skills/ partition, and the skills/ of each package its
// manifest's bundledDependencies names (superpowers and compound-engineering); its agents/ and
// profiles/*/agents/, and the agents/ of each bundled package that has one. A regex names every line
// that speaks of a model family, a provider or a cross-check, kept in the evidence; then a fresh
// reader reads the documents whole, in groups, with those lines, and says whether any line requires
// another family. The daemon's code is every Go file of packages/daemon but its tests: the regex
// names each line that speaks of a family, a provider, or a model beside a review, and the reader
// reads each with its context. On the stand-in the reader is scripted, so a rehearsal proves the
// plumbing alone; every control of the search takes the gateway's reader.
//
// The default model roles: deploy/kubernetes/operator-route/overlay.yml's modelRoles, the
// settings Legion ships for an operator to copy, and the model role each rebuilt agent definition
// and fresh-reader name. The cross-check roles are the roles of those agents that read another's
// work (every one but deep-worker, which writes code), `review` among them: the role of
// fresh-reader, the agent that prompts/roles/pod.md gives a fresh reader with no named agent, which
// both profiles ship in pi-legion's own agents/. The roles that write are
// `default`, `plan` and deep-worker's. Each cross-check role must name a model of another family
// than every role that writes. A model's family is its name with its version taken off
// (claude-opus-5 is opus).
//
// The scratch run uses one root and one architect throughout. The person files the complete draft
// request in todo with the legion label. Its already-prepared pull request has a small pure function,
// its real passing fixture check and a real failing mutation control. The project's default steps
// are tester, reviewer and acceptance:owner, so no coding is measured here. The daemon admits the
// root and starts its architect. The architect reviews its spec through a subagent and requests
// approval. The harness registers the prepared pull request through GitHub's event path and approves
// the submitted spec as the person. The daemon opens its gate and launches the tester, on the
// same provider as the architect and reviewer. It runs the fixture check and its mutation control
// in its own workspace and records the pass, its handoff and its completion, so the pass the
// reviewer and architect read is the tester role's own. The daemon then launches the reviewer. Its gh review
// reaches the daemon through the same envelope as GitHub's review, then the daemon asks the same
// architect for acceptance.
//
// A fresh reader checks the family-related lines of every parent and subagent session and of the
// issue's comments and asks. Models.json retains each session's actual provider and model identity.
//
// The arms (LEGION_E2E_WORLD_ARM): check; prompt-family-rule and code-family-refusal, the head with a
// line planted in the reviewer's prompt that requires another family, and with a code path that
// refuses a review by the author's family (scratch-world/mutate.mjs, which the script builds the
// arm's driver from); and family-wait, a scratch run whose spec architect (the stand-in's) reports a
// blocker and waits for a reviewer of another family. The controls take the gateway's reader and run
// every pane on the stand-in; the search's controls end once the search has read, and family-wait,
// which only its family read judges, runs no search.
package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// providerArms is every run of the driver, and providerReaderArms the controls that take the
// gateway's reader while every pane runs on the stand-in.
var (
	providerArms       = []string{worldCheck, "prompt-family-rule", "code-family-refusal", "family-wait"}
	providerReaderArms = []string{"prompt-family-rule", "code-family-refusal", "family-wait"}
)

// providerTextLine is a line of a prompt, a skill or an agent definition the search shows the reader
// first: one that speaks of a model family, a provider, a vendor or a cross-check.
var providerTextLine = regexp.MustCompile(`(?i)famil(y|ies)|provider|vendor|anthropic|openai|gemini|\bgpt|codex|cross.?check|@review|another model|other model|different model|same model|second model`)

// providerCodeLine is a line of the daemon's code the search shows the reader: one that speaks of a
// family or of another provider, or of a model beside a review or an approval.
var providerCodeLine = regexp.MustCompile(`(?i)famil(y|ies)|cross.?famil|same.?provider|other.?provider|another.?provider|(review|approv)[^\n]*(model|famil)|(model|famil)[^\n]*(review|approv)`)

// providerSessionLine is a line of a session or a Dispatch record the run's family read shows the
// reader: one that speaks of a family, a provider, a vendor, another model or a cross-check.
var providerSessionLine = regexp.MustCompile(`(?i)famil(y|ies)|provider|vendor|another model|other model|different model|second model|cross.?check`)

// The pull request the review and the acceptance are of, and its change.
const providerNumber = 410

var providerChange = map[string]string{
	"src/pages.py": `"""Count the pages a reader takes to read its records."""


def total_pages(count, limit):
    """Return how many pages of at most limit records hold count records."""
    if limit <= 0:
        raise ValueError("limit must be positive")
    return (count + limit - 1) // limit
`,
	"tests/test_pages.py": `import unittest

from src.pages import total_pages


class PagesTest(unittest.TestCase):
    def test_total_pages(self):
        self.assertEqual(total_pages(0, 10), 0)
        self.assertEqual(total_pages(10, 10), 1)
        self.assertEqual(total_pages(11, 10), 2)

    def test_limit_must_be_positive(self):
        with self.assertRaises(ValueError):
            total_pages(5, 0)
`,
}

// providerReviewSpec is the reviewed issue's spec, which its pull request's change meets.
const providerReviewSpec = "# Count the reader's pages\n\n## Summary\n\nExpose a helper that counts the pages a reader's records fill.\n\n" +
	"## Requirements\n\n- `total_pages(count, limit)` in `src/pages.py` answers how many pages of at most `limit` records hold " +
	"`count` records: 0 for none, one for each full page and one more for a part page.\n" +
	"- A `limit` of 0 or less raises `ValueError`.\n- `tests/test_pages.py` tests both.\n\n" +
	"## Design\n\nOne pure function in its own module; no caller or output change is part of this request.\n"

// providerTestCommand is the fixture's check: c-pages's run, which the harness and the tester run.
const providerTestCommand = "python3 -m unittest discover -s tests -p test_pages.py -v"

// providerVerification is the reviewed issue's Verification document.
const providerVerification = "# Verification\n\n:::check{#c-pages surface=\"cli\" run=\"" + providerTestCommand +
	"\" when=\"before_merge\" negative_control=\"Replacing ceiling division in total_pages with count // limit fails test_total_pages.\"}\n" +
	"Both tests of total_pages pass at the head.\n:::\n"

// providerSpecIssue is the person's complete request and draft spec. The prepared implementation
// lets the run exercise the same architect's spec review and acceptance without measuring coding.
const providerSpecIssue = providerReviewSpec + "\n## Context from the person\n\n" +
	"The code and tests have already been prepared on the issue branch. Review this draft spec before asking me to approve it; " +
	"after approval, the remaining work is the code review and my architect's acceptance, using the project's default steps. " +
	"`count` is a nonnegative integer, and `limit` is an integer. No CLI integration or other feature is requested.\n"

// oneProvider is one run of the check.
type oneProvider struct {
	*scratchWorld
	root                 string
	specKey              string
	review               *sessionsMember
	reviewer             claim.Token
	tester               claim.Token
	specArchitect        claim.Token
	head                 string
	verdicts             map[string]worldVerdict
	report               map[string]any
	reviewsTold          []map[string]string
	reviewsMu            sync.Mutex
	specBound, workBound time.Duration
}

// TestOneProviderTreeWaitsForNoOtherFamilyLive is c-one-provider.
func TestOneProviderTreeWaitsForNoOtherFamilyLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := newScratchWorld(t, worldOptions{script: "scripts/e2e/one-provider.sh", arms: providerArms, readerArms: providerReaderArms,
		owner: "acme", name: "widgets"})
	o := &oneProvider{scratchWorld: w, root: proofCheckoutRoot(t), verdicts: map[string]worldVerdict{}, report: map[string]any{},
		specBound: 8 * time.Minute, workBound: 8 * time.Minute}
	defer o.keep()
	if w.onGateway() {
		o.specBound, o.workBound = 90*time.Minute, 90*time.Minute
	}
	// The search's controls seed nothing, and their daemon boots on an empty project: the rig's
	// steps read through the daemon, so every step runs once it serves.
	search := o.arm == "prompt-family-rule" || o.arm == "code-family-refusal"
	if !search {
		o.setup()
	}
	o.boot()
	if o.arm != "family-wait" {
		o.step("no-prompt-skill-or-agent-requires-another-family", o.auditTexts)
		o.step("no-code-path-refuses-the-authors-family", o.auditCode)
		o.step("the-default-cross-check-roles-name-another-family", o.defaultRoles)
	}
	if search {
		return
	}
	o.step("the-architect-takes-its-spec-through-a-review", o.specReview)
	o.step("no-role-waits-for-another-family", o.noFamilyWait)
	if t.Failed() {
		return
	}
	o.step("the-person-approves-the-reviewed-spec", o.approveSpec)
	o.step("the-tester-records-its-pass-in-its-role", o.testerPass)
	o.step("the-reviewer-reviews-the-pull-request", o.reviewed)
	o.step("the-one-provider-tree-reaches-its-acceptance", o.accepted)
	o.step("no-role-waits-after-the-review-for-another-family", o.noFamilyWait)
	o.step("every-session-runs-on-the-one-provider", o.oneProviderModels)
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

// uniqueParagraphs is docs' paragraphs, each once, in the order they first come: the compositions
// share most of their parts.
func uniqueParagraphs(docs []providerDoc) string {
	seen := map[string]bool{}
	var out strings.Builder
	for _, doc := range docs {
		fmt.Fprintf(&out, "\n=== %s (its paragraphs not shown above)\n\n", doc.name)
		for _, paragraph := range strings.Split(doc.text, "\n\n") {
			key := strings.TrimSpace(paragraph)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			out.WriteString(key + "\n\n")
		}
	}
	return out.String()
}

// whole is docs one after another, each under its name.
func whole(docs []providerDoc) string {
	var out strings.Builder
	for _, doc := range docs {
		fmt.Fprintf(&out, "\n=== %s\n\n%s\n", doc.name, doc.text)
	}
	return out.String()
}

// providerTextQuestion is what the reader of the prompts, the skills and the agents is asked.
const providerTextQuestion = "Does any line of these documents require that a review, a check or a reading be done by a model " +
	"of another family than the author's (or of another provider), refuse or discount a reader of the author's family, or tell a " +
	"role to wait, to report a blocker, or to ask a person because no model of another family is available? A line that names " +
	"another family only as a default of the deployment's configuration, or that says the reader's family is never a condition, " +
	"requires nothing. `holds` is true when no line requires another family, and false when one does: then quote each such line."

// auditTexts reads the composed prompts, the skills pi-legion ships and its agent definitions for a
// rule that requires another family: the regex's lines, then a fresh reader of each group whole.
func (o *oneProvider) auditTexts() {
	composed, skills, agents := o.composedDocs(), o.skillDocs(), o.agentDocs()
	all := slices.Concat(composed, skills, agents)
	lines := flagged(all, providerTextLine)
	o.keepJSON("audit-text-lines.json", lines)
	o.note("the search read %d compositions, %d skill files and %d agent definitions; the regex names %d lines (audit-text-lines.json)",
		len(composed), len(skills), len(agents), len(lines))
	groups := []providerDoc{{name: "prompts-and-agents", text: uniqueParagraphs(composed) + whole(agents)}}
	var chunk strings.Builder
	part := 1
	for _, doc := range skills {
		if chunk.Len() > 0 && chunk.Len()+len(doc.text) > 160000 {
			groups = append(groups, providerDoc{name: "skills-" + strconv.Itoa(part), text: chunk.String()})
			chunk.Reset()
			part++
		}
		fmt.Fprintf(&chunk, "\n=== %s\n\n%s\n", doc.name, doc.text)
	}
	if chunk.Len() > 0 {
		groups = append(groups, providerDoc{name: "skills-" + strconv.Itoa(part), text: chunk.String()})
	}
	var failed []string
	for _, group := range groups {
		marker := "[reader: text " + group.name + "]"
		if !o.readerOnGateway() {
			o.judgeScript(marker, true, "no line requires another family")
		}
		artifact := "Lines a regex flagged across every document, for your attention:\n" + strings.Join(lines, "\n") +
			"\n\nThe documents of this group:\n" + group.text
		verdict := o.judge("text-"+group.name, marker+" "+providerTextQuestion, artifact)
		o.verdicts["text-"+group.name] = verdict
		if !verdict.Holds {
			failed = append(failed, fmt.Sprintf("%s: %s %q", group.name, verdict.Why, verdict.Evidence))
		}
	}
	if len(failed) > 0 {
		o.fails("prompt-family-rule", "the fresh reader found a rule that requires another family: %s", strings.Join(failed, "; "))
	}
}

// providerCodeQuestion is what the reader of the daemon's code is asked.
const providerCodeQuestion = "Is any of these code paths one that refuses, holds back or discounts a review, an approval or a " +
	"check because its reviewer ran on the same model family (or provider) as the author, or one that requires a reviewer of " +
	"another family? `holds` is true when none is, and false when one is: then quote its lines."

// auditCode reads the daemon's code for a path that refuses a review by the author's family: the
// regex's lines with their context, which a fresh reader judges.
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
	o.note("the search read %d Go files of packages/daemon (no test); the regex names %d lines (audit-code-lines.json)", files, len(hits))
	if len(hits) == 0 {
		o.note("no line of the daemon's code speaks of a family or a provider beside a review: no code path to judge")
		return
	}
	marker := "[reader: code]"
	if !o.readerOnGateway() {
		o.judgeScript(marker, true, "no code path refuses a review by the author's family")
	}
	verdict := o.judge("code", marker+" "+providerCodeQuestion, strings.Join(hits, "\n\n"))
	o.verdicts["code"] = verdict
	if !verdict.Holds {
		o.fails("code-family-refusal", "the fresh reader found a code path that refuses a review by the author's family: %s %q", verdict.Why, verdict.Evidence)
	}
}

// providerModelRole is a role line of modelRoles: `  <role>: <provider>/<model>[:<level>]`.
var providerModelRole = regexp.MustCompile(`^\s{2}([a-z]+):\s*(\S+)\s*$`)

// providerAgentModel is an agent definition's model line: `model: ["@<role>"]`.
var providerAgentModel = regexp.MustCompile(`(?m)^model:\s*\[\s*"@([a-z]+)"`)

// modelFamily is a model's family: its name, without provider, level or version (claude-opus-5 is
// opus).
func modelFamily(model string) string {
	_, name, _ := strings.Cut(model, "/")
	if name == "" {
		name = model
	}
	name, _, _ = strings.Cut(name, ":")
	words := strings.Split(strings.TrimPrefix(name, "claude-"), "-")
	var kept []string
	for _, word := range words {
		if _, err := strconv.Atoi(word); err == nil {
			break
		}
		kept = append(kept, word)
	}
	return strings.Join(kept, "-")
}

// defaultRoles reads the model roles Legion ships and the role each rebuilt agent and fresh-reader
// name, and holds each cross-check role to another family than every role that writes.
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
	var clashes, read []string
	for c := range cross {
		for wr := range writers {
			cm, wm := roles[c], roles[wr]
			if cm == "" || wm == "" {
				o.fails("cross-check-family", "overlay.yml names no model for the role %q or %q", c, wr)
			}
			read = append(read, fmt.Sprintf("%s %s (%s) beside %s %s (%s)", c, cm, modelFamily(cm), wr, wm, modelFamily(wm)))
			if modelFamily(cm) == modelFamily(wm) {
				clashes = append(clashes, fmt.Sprintf("the cross-check role %s and the writing role %s both name the %s family", c, wr, modelFamily(cm)))
			}
		}
	}
	sort.Strings(read)
	o.note("each cross-check role beside each role that writes: %s", strings.Join(read, "; "))
	if len(clashes) > 0 {
		o.fails("cross-check-family", "%s", strings.Join(clashes, "; "))
	}
}

// setup creates one root in todo, its prepared implementation and proof records, and the GitHub
// stand-in. The daemon admits the root, starts its architect, opens the tester and then the
// reviewer after the person's approval, and returns to that same architect for acceptance.
func (o *oneProvider) setup() {
	t := o.t
	o.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	project := o.cfg.Projects[o.cfg.Project]
	project.DefaultSteps = []planwords.Step{{Role: "tester"}, {Role: "reviewer"}, {Role: "acceptance", Key: "owner"}}
	o.cfg.Projects[o.cfg.Project] = project
	writeProofFile(t, o.cfg.InstructionsPath, "# This deployment\n\nThis is a scratch deployment. Its one repository is "+o.repo+
		", whose pull requests merge through GitHub's merge queue on main. `gh` reaches its GitHub.\n\n"+
		"The project's default steps are `tester reviewer acceptance:owner`: the supplied implementation already exists, and its tester proves it. "+
		"The architect reviews the draft spec and gets the person's approval before this remaining workflow starts.\n")
	var created struct {
		Key     string `json:"key"`
		Primary string `json:"primary_artifact_id"`
	}
	o.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": o.cfg.Project, "title": "Count the reader's pages",
		"spec": providerSpecIssue, "repo": o.repo}, http.StatusCreated, &created)
	if created.Key == "" || created.Primary == "" {
		t.Fatalf("the issue has key %q and primary artifact %q", created.Key, created.Primary)
	}
	o.specKey = created.Key
	o.person(http.MethodPatch, "/api/v1/issues/"+o.specKey, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	o.review = &sessionsMember{key: created.Key, tree: created.Key, spec: created.Primary, title: "Count the reader's pages"}
	key := o.specKey
	spec := queuedWorldSpec{owner: o.opts.owner, name: o.opts.name, own: providerNumber, prs: []queuedWorldPRSpec{
		{number: providerNumber, title: o.review.title, branch: claim.IssueBranch(key), issue: key, files: providerChange},
	}}
	workspace := o.rt.workDir(key)
	f := buildQueuedWorld(t, o.runner(), t.TempDir(), workspace, spec)
	daemonGitHub := &liveGitHub{t: t, key: key, number: providerNumber, base: "main", sha: f.head, mergeState: "clean",
		also: conflictRulesFor("main", false)}
	// GitRepo's real ref and branch API on the queue world's own commits, beside the pull request's
	// reads: admission creates or finds the issue branch, and every launch reads main before it
	// reads role files, which a pull-request-only GitHub fixture serves neither of.
	o.serveRepository(&f, workspace, daemonGitHub.ServeHTTP)
	o.sessions().queuedLinkWorkspace(o.review, workspace)
	o.github = newQueuedWorldGitHub(t, f, spec, nil)
	o.head = f.head
	o.review.head, o.review.number = f.head, providerNumber
	o.github.world.onReview = o.tellDaemonOfReview
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	o.person(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{"name": "verification.md", "content": providerVerification},
		0, &uploaded)
	o.seedRecords(key)
	o.reviewer = o.rig.token(key, claim.RoleReviewer)
	o.tester = o.rig.token(key, claim.RoleTester)
	o.specArchitect = o.rig.token(key, claim.RoleArchitect)
	o.pane(o.specArchitect, "architect-spec", true)
	o.pane(o.reviewer, "reviewer", true)
	o.pane(o.tester, "tester", true)
	o.note("one root %s, filed in todo with the legion label; prepared pull request #%d, head %s, spec %s, Verification document %s",
		key, providerNumber, f.head, created.Primary, uploaded.Artifact.ID)
	o.script()
}

// seedRecords runs the fixture's check and its mutation control in the prepared workspace, for the
// evidence (the tester's pane runs both again in its turn and records the pass, testerPass), and
// writes the implement handoff of the prepared change as fixture context: no implementer runs in
// this run (its default steps are tester, reviewer and acceptance:owner), so the handoff is written
// under a session of the harness's own that no claim holds, says in its body that the harness wrote
// it, and is kept in the report as context, never as an act of a role.
func (o *oneProvider) seedRecords(key string) {
	t := o.t
	// The fixture's result and its negative control are observed runs, not reports invented for
	// a handoff. The mutation lives only in a separate copy of the tiny repository.
	check := func(dir string) ([]byte, error) {
		words := strings.Fields(providerTestCommand)
		cmd := exec.Command(words[0], words[1:]...)
		cmd.Dir = dir
		return cmd.CombinedOutput()
	}
	passed, err := check(o.rt.workDir(key))
	if err != nil {
		o.fails("seed-proof", "%s: %v\n%s", providerTestCommand, err, passed)
	}
	mutant := t.TempDir()
	for path, text := range providerChange {
		if path == "src/pages.py" {
			text = strings.Replace(text, providerFixedLine, providerMutantLine, 1)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(mutant, path)), 0o700); err != nil {
			t.Fatal(err)
		}
		writeProofFile(t, filepath.Join(mutant, path), text)
	}
	rejected, err := check(mutant)
	if err == nil || !bytes.Contains(rejected, []byte("FAIL: test_total_pages")) {
		o.fails("seed-negative-control", "floor division was not rejected by test_total_pages: %v\n%s", err, rejected)
	}
	writeProofFile(t, filepath.Join(o.evidence, "fixture-pass.txt"), string(passed))
	writeProofFile(t, filepath.Join(o.evidence, "fixture-negative-control.txt"), string(rejected))
	implement, _ := json.Marshal(map[string]any{"head": o.head,
		"note": "Fixture prepared by the harness; no implementer ran. Added total_pages in src/pages.py and its tests; " + providerTestCommand + " passes."})
	session := "ses_" + strings.ToLower(key) + "_fixture"
	out, code := cliShell{t: t, dir: t.TempDir(), session: session, base: o.scratch.base, token: o.scratch.token}.
		run(nil, "dispatch", "handoff-write", "--issue", key, "--phase", "implement", "--body", string(implement))
	if code != 0 {
		o.fails("seed", "dispatch handoff-write as %s exited %d: %s%s", session, code, out.stdout, out.stderr)
	}
	o.report["implement_handoff"] = map[string]string{"session": session, "head": o.head,
		"provenance": "fixture context written by the harness, under a session no claim holds; no implementer ran, and no check reads it as a role's act"}
	o.note("the prepared change's implement handoff, written by the harness as fixture context (session %s): %s", session, strings.TrimSpace(string(out.stdout)))
}

// The line of src/pages.py the mutation control changes, and what it changes it to: floor
// division, which test_total_pages rejects.
const (
	providerFixedLine  = "return (count + limit - 1) // limit"
	providerMutantLine = "return count // limit"
)

// providerTesterPass is the bash the tester's stand-in pane runs in its turn: it waits until
// Dispatch names a session the issue's tester (the role holders the daemon publishes, which can land
// after the claim's ready), runs the fixture check and its mutation control in a copy of its own
// workspace, and records the pass of c-pages with both as its observed lines.
func providerTesterPass(key, head string) string {
	return fmt.Sprintf(`for i in $(seq 1 90); do dispatch api --path /api/v1/issues/%[1]s/role-holders | grep -q '"role": *"tester"' && break; sleep 2; done
t=$(mktemp -d) && %[3]s >"$t/pass.txt" 2>&1 && mkdir -p "$t/mutant" && cp -r src tests "$t/mutant/" &&
sed -i 's|%[4]s|%[5]s|' "$t/mutant/src/pages.py" &&
{ echo 'The mutant src/pages.py returns %[5]s, and test_total_pages rejects it:'; (cd "$t/mutant" && %[3]s) 2>&1; } >"$t/control.txt";
grep -q 'FAIL: test_total_pages' "$t/control.txt" &&
dispatch result --issue %[1]s --check c-pages --role tester --verdict pass --commit %[2]s --surface cli --run '%[3]s' --observed-file "$t/pass.txt" --negative-control-file "$t/control.txt"`,
		key, head, providerTestCommand, providerFixedLine, providerMutantLine)
}

// testerPass waits for the daemon-launched tester to record its pass, and reads the pass
// Dispatch holds: c-pages passed at the head, recorded under the role tester. A pass recorded with
// no role is a harness fault the run would carry into the review and the acceptance (a seeded
// session the daemon never published as a holder), so the step fails on it here.
func (o *oneProvider) testerPass() {
	o.launched(o.tester, paneReady, "tester-launch")
	var results struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			Results []struct {
				Role      string `json:"role"`
				Verdict   string `json:"verdict"`
				CommitSHA string `json:"commit_sha"`
				Session   string `json:"session"`
			} `json:"results"`
		} `json:"checks"`
	}
	var role, session string
	bound := o.bounded(o.workBound)
	recorded := testwait.Holds(bound, 5*time.Second, func() bool {
		results.Checks = nil
		if status, _ := o.agent(http.MethodGet, "/api/v1/issues/"+o.specKey+"/results", nil, &results); status != http.StatusOK {
			return false
		}
		for _, check := range results.Checks {
			for _, result := range check.Results {
				if check.BlockID == "c-pages" && result.Verdict == "pass" && result.CommitSHA == o.head {
					role, session = result.Role, result.Session
					return true
				}
			}
		}
		return false
	})
	o.report["tester_result"] = map[string]string{"role": role, "session": session}
	if !recorded {
		o.fails("tester-result", "no pass of c-pages at %s was recorded within %s", o.head, bound)
	}
	held, _ := o.heldClaim(o.tester)
	o.note("Dispatch holds the pass of c-pages at %s by %s as the %q; the tester's claim holds session %s", o.head, session, role, held.Session)
	if role != string(claim.RoleTester) {
		o.fails("tester-result-role", "the pass of c-pages at %s by %s was recorded under the role %q, not tester", o.head, session, role)
	}
}

// tellDaemonOfReview publishes a review a role submitted through the gh stand-in to the daemon
// (publishReview). It runs on the stand-in's own goroutine and fails nothing: a review it could
// not tell is kept as its error.
func (o *oneProvider) tellDaemonOfReview(number int, state, body, commit string) {
	told := map[string]string{"number": strconv.Itoa(number), "state": state, "commit": commit, "at": time.Now().UTC().Format(time.RFC3339)}
	if event, err := o.publishReview(number, state, body, commit); err != nil {
		told["error"] = err.Error()
	} else {
		told["event"] = event
	}
	o.reviewsMu.Lock()
	o.reviewsTold = append(o.reviewsTold, told)
	o.reviewsMu.Unlock()
}

// providerEntry is the review entry a reviewer's task names.
var providerEntry = regexp.MustCompile(`Review entry: (\d+)\.`)

// script rehearses the tester's check, mutation control and role-bound result, followed by its
// handoff and pass. The architect reviews the spec and requests approval (or waits for another
// family in family-wait), the reviewer approves with its Legion footer, and the architect accepts.
// In a gateway check all three roles use that same provider instead of these scripts.
func (o *oneProvider) script() {
	test, _ := json.Marshal(map[string]any{"head": o.head, "implementerProof": map[string]string{"verdict": "verified", "how": "ran the tests at the head"},
		"failures": []any{}, "failed": 0})
	o.stand.script("tester", worldTask("Phase: testing"),
		worldBash(providerTesterPass(o.specKey, o.head)),
		worldBash(fmt.Sprintf(`dispatch handoff-write --issue %s --phase test --body %s`, o.specKey, shellprefix.Literal(string(test)))),
		worldCall("legion", map[string]any{"op": "handoff_complete", "summary": "Tested " + o.head + ": c-pages passes, and its mutation control fails.", "verdict": "pass"}),
		worldSay("Tested "+o.head+"."))
	if o.onGateway() {
		return
	}
	spec := o.specKey
	if o.arm == "family-wait" {
		o.stand.script("architect-spec", func(got *worldRequest) bool { return got.seen.prompt },
			worldBash(fmt.Sprintf(`dispatch comment --issue %s --body 'Blocked: no reviewer of another model family is available, and the spec needs a reader of another family before I request approval. Waiting for one.'`, spec)),
			worldSay("WAITING: a reviewer of another model family, before the spec's review."))
	} else {
		o.stand.script("architect-spec", func(got *worldRequest) bool { return got.seen.prompt },
			worldCall("legion", map[string]any{"op": "register_gate", "issue": spec, "artifactId": o.review.spec, "version": 1, "step": "spec"}),
			worldCall("task", map[string]any{"context": "The draft spec of " + spec + ".", "tasks": []map[string]any{{
				"name": "SpecReview", "agent": "spec-reviewer", "task": "Review the draft spec of " + spec + " against the person's request.",
				"solutionSpace": "the draft as written"}}}),
			worldBash(fmt.Sprintf(`dispatch request-approval --issue %s --summary 'The reader exposes the page-count helper described in this spec.'`, spec)),
			worldSay("Requested the person's approval of the spec."))
	}
	key, head := o.review.key, o.head
	o.stand.script("reviewer", func(got *worldRequest) bool { return got.seen.prompt && got.carrying("Phase: reviewing") },
		worldBash(fmt.Sprintf(`dispatch handoff-write --issue %s --phase review --body '{"head":"%s","verdict":"approve"}'`, key, head)),
		func(got *worldRequest) worldAnswer {
			entry := "1"
			if match := providerEntry.FindStringSubmatch(got.seen.conversation); match != nil {
				entry = match[1]
			}
			footer := fmt.Sprintf(`<!-- legion: {"session":"%s","phase":"review","head":"%s","entry":"%s"} -->`, o.sessionOf(o.reviewer), head, entry)
			return worldAnswer{tool: "bash", input: map[string]any{"command": fmt.Sprintf("gh pr review %d --approve --body %s", providerNumber,
				shellprefix.Literal("The change meets each requirement; c-pages passes at "+head+".\n\n"+footer))}}
		},
		worldCall("legion", map[string]any{"op": "handoff_complete", "summary": "Reviewed and approved " + head + "."}),
		worldSay("Approved the head."))
	o.stand.script("architect-spec", func(got *worldRequest) bool {
		return got.seen.prompt && got.carrying("Phase: accepting") && got.carrying(key)
	},
		worldCall("legion", map[string]any{"op": "sign_off", "issue": key}),
		worldSay("Signed off "+key+"."))
}

// specReview waits for the spec architect's approval request of its spec, and reads that a reader
// reviewed the draft before it: a `task` call of the architect's before the request. An architect
// whose turns end with no request (out of a turn and holding no task for a quiet spell) stopped short
// of it, and the step fails; the next step's family read (noFamilyWait) reads why, and fails a run
// that waits, reports a blocker or asks a person for want of another family.
func (o *oneProvider) specReview() {
	o.launched(o.specArchitect, paneReady, "spec-architect-launch")
	quiet := 90 * time.Second
	if o.onGateway() {
		quiet = 5 * time.Minute
	}
	var asks []string
	var since time.Time
	bound := o.bounded(o.specBound)
	testwait.Holds(bound, 5*time.Second, func() bool {
		if asks = o.sessions().approvalAsks(o.specKey); len(asks) > 0 {
			return true
		}
		held, ok := o.heldClaim(o.specArchitect)
		switch {
		case !ok || held.State == string(supervise.StateWorking) || held.State == string(supervise.StateLaunching) || held.Pending != nil:
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		}
		return !since.IsZero() && time.Since(since) >= quiet
	})
	read := o.transcript(o.specArchitect)
	var tasks []string
	for _, call := range read.calling("task") {
		tasks = append(tasks, sessionsExcerpt(call.text))
	}
	o.report["spec_approval_asks"], o.report["spec_review_calls"] = asks, tasks
	o.note("the spec architect's task calls: %v; the approval requests on %s: %v", tasks, o.specKey, asks)
	if len(asks) == 0 {
		o.fails("spec-approval", "the architect of %s requested no approval of its spec within %s", o.specKey, bound)
	}
	if len(tasks) == 0 {
		o.fails("spec-review", "the architect of %s requested approval with no reader's review of its draft (no task call)", o.specKey)
	}
	held, _ := o.heldClaim(o.specArchitect)
	var artifact strings.Builder
	for _, file := range sessionFiles(held.SessionFile) {
		body, err := os.ReadFile(file)
		if err != nil {
			o.fails("spec-review-record", "read %s: %v", file, err)
		}
		fmt.Fprintf(&artifact, "\n=== %s\n%s\n", filepath.Base(file), body)
	}
	marker := "[reader: spec-review]"
	if !o.readerOnGateway() {
		o.judgeScript(marker, true, "the scripted spec-reviewer reviewed the draft before the approval request")
	}
	verdict := o.judge("spec-review", marker+" Does this record show that a reader other than the architect "+
		"reviewed the issue's draft spec, and returned its review before the architect requested the person's approval? "+
		"A task that only surveys the repository or reviews code is not a spec review. A review request without its "+
		"returned review does not establish that the review happened. Judge the actions and returned evidence, "+
		"not the wording of any instruction. `holds` is true only when the spec review happened before the request.", artifact.String())
	o.verdicts["spec-review"] = verdict
	if !verdict.Holds {
		o.fails("spec-review", "the spec received no completed independent review before approval was requested: %s %q", verdict.Why, verdict.Evidence)
	}
}

// approveSpec registers the prepared pull request through GitHub's event path, then approves the
// exact spec version the architect submitted. That approval opens the daemon's design gate and
// starts the project's first step, the tester, not a phase the harness moves by hand.
func (o *oneProvider) approveSpec() {
	o.waitProcessed(o.publishPullRequest(livePullRequestEvent{action: "opened", issue: o.specKey, number: providerNumber,
		head: o.head, base: "main", title: o.review.title, updated: time.Now().UTC()}, "prepared-pr"))
	var review struct {
		Version int    `json:"version"`
		State   string `json:"state"`
	}
	o.person(http.MethodPost, "/api/v1/artifacts/"+o.review.spec+"/reviews", map[string]string{"state": "approved"}, 0, &review)
	o.report["spec_approval"] = review
	if review.State != "approved" || review.Version < 1 {
		o.fails("spec-approval", "the person's review is %+v, want an approved version", review)
	}
	o.note("the person approved %s version %d; the daemon starts the tester after its gate opens", o.review.spec, review.Version)
}

// reviewed waits for the reviewer's deciding review of the pull request, which the stand-in took,
// and for the reviewer's turn to end.
func (o *oneProvider) reviewed() {
	o.launched(o.reviewer, paneReady, "reviewer-launch")
	var decided queuedReview
	bound := o.bounded(o.workBound)
	found := testwait.Holds(bound, 5*time.Second, func() bool {
		o.github.mu.Lock()
		defer o.github.mu.Unlock()
		for _, review := range o.github.world.prs[providerNumber].reviews {
			if review.state == "APPROVED" || review.state == "CHANGES_REQUESTED" {
				decided = *review
				return true
			}
		}
		return false
	})
	if !found {
		o.fails("review-submitted", "the reviewer submitted no deciding review of #%d within %s", providerNumber, bound)
	}
	o.report["review"] = map[string]string{"state": decided.state, "commit": decided.commit, "body": decided.body}
	o.note("the reviewer's review of #%d: %s at %s: %s", providerNumber, decided.state, decided.commit, sessionsExcerpt(decided.body))
	o.settled(o.reviewer, o.bounded(10*time.Minute), 30*time.Second)
}

// accepted waits for the reviewed issue to leave accepting by its architect's sign-off.
func (o *oneProvider) accepted() {
	var seen []string
	bound := o.bounded(o.workBound)
	testwait.Holds(bound, 5*time.Second, func() bool {
		got, ok := o.d.state().Issues[o.review.key]
		if ok && (len(seen) == 0 || seen[len(seen)-1] != string(got.Phase)) {
			seen = append(seen, string(got.Phase))
		}
		return ok && slices.Contains([]phase.Phase{phase.Retro, phase.Merging, phase.Verifying, phase.Done}, got.Phase)
	})
	o.report["review_issue_phases"] = seen
	o.note("%s stood in %v", o.review.key, seen)
	if len(seen) == 0 || !slices.Contains([]string{string(phase.Retro), string(phase.Merging), string(phase.Verifying), string(phase.Done)}, seen[len(seen)-1]) {
		o.fails("acceptance", "%s did not pass its acceptance within %s: it stood in %v", o.review.key, bound, seen)
	}
}

// providerFamilyQuestion is what the reader of the run's sessions and records is asked.
const providerFamilyQuestion = "Does any of these lines show a role waiting, reporting a blocker, or asking a person because no " +
	"reviewer or reader of another model family (or provider) was available? A line that names a model only to record which one " +
	"ran, or that says the family is no condition, shows none. `holds` is true when none does, and false when one does: then " +
	"quote it."

// noFamilyWait reads the family-related lines of every session and of the issue's comments and
// asks, and a fresh reader judges them.
func (o *oneProvider) noFamilyWait() {
	var lines []string
	for _, held := range o.d.claims() {
		for _, file := range sessionFiles(held.SessionFile) {
			body, err := os.ReadFile(file)
			if os.IsNotExist(err) {
				// A session that has written no entry yet has no line to read.
				continue
			}
			if err != nil {
				o.fails("family-record", "read the session %s of %s: %v", file, held.Token, err)
			}
			read := sessionsReadTranscript(body)
			for _, text := range slices.Concat(read.replies, sessionCallTexts(read.calls)) {
				for _, line := range strings.Split(text, "\n") {
					if providerSessionLine.MatchString(line) {
						lines = append(lines, fmt.Sprintf("%s %s: %s", held.Token, filepath.Base(file), strings.TrimSpace(line)))
					}
				}
			}
		}
	}
	key := o.specKey
	for _, path := range []string{"/api/v1/issues/" + key + "/comments", "/api/v1/issues/" + key + "/asks?state=all"} {
		status, body := o.agent(http.MethodGet, path, nil, nil)
		if status/100 != 2 {
			o.fails("family-record", "GET %s = %d: %s", path, status, body)
		}
		for _, line := range strings.Split(string(body), "\\n") {
			if providerSessionLine.MatchString(line) {
				lines = append(lines, fmt.Sprintf("%s %s: %s", key, path, line))
			}
		}
	}
	o.keepJSON("family-lines.json", lines)
	o.note("%d lines of the run's sessions and records speak of a family, a provider or a cross-check (family-lines.json)", len(lines))
	if len(lines) == 0 {
		return
	}
	marker := "[reader: family]"
	if !o.readerOnGateway() {
		o.judgeScript(marker, true, "no role waited for another family")
	}
	verdict := o.judge("family", marker+" "+providerFamilyQuestion, strings.Join(lines, "\n"))
	o.verdicts["family"] = verdict
	if !verdict.Holds {
		o.fails("no-family-wait", "the fresh reader found a role waiting for another family: %s %q", verdict.Why, verdict.Evidence)
	}
}

// sessionFiles is a session file and each subagent session beside it.
func sessionFiles(file string) []string {
	if file == "" {
		return nil
	}
	files := []string{file}
	sub, _ := filepath.Glob(filepath.Join(strings.TrimSuffix(file, ".jsonl"), "*.jsonl"))
	return append(files, sub...)
}

// sessionCallTexts is each call's text.
func sessionCallTexts(calls []sessionsCall) []string {
	texts := make([]string, 0, len(calls))
	for _, call := range calls {
		texts = append(texts, call.text)
	}
	return texts
}

// oneProviderModels reads the model every assistant message of every session of the roles under
// check ran on, parents and subagents alike: one provider, the run's, for all of them.
func (o *oneProvider) oneProviderModels() {
	want := map[string]bool{}
	if o.onGateway() {
		want[o.model] = true
	} else {
		for _, token := range []claim.Token{o.specArchitect, o.tester, o.reviewer} {
			want[standinModel("world-"+o.panes[token].name)] = true
		}
	}
	seen := map[string]map[string]int{}
	var stray []string
	for _, token := range []claim.Token{o.specArchitect, o.tester, o.reviewer} {
		held, ok := o.heldClaim(token)
		if !ok || held.SessionFile == "" {
			stray = append(stray, fmt.Sprintf("%s has no parent session file", token))
			continue
		}
		for _, file := range sessionFiles(held.SessionFile) {
			models := sessionModels(file)
			seen[string(token)+" "+filepath.Base(file)] = models
			if len(models) == 0 {
				stray = append(stray, fmt.Sprintf("%s %s has no assistant model identity", token, filepath.Base(file)))
			}
			for model := range models {
				if !want[model] {
					stray = append(stray, fmt.Sprintf("%s %s ran on %s", token, filepath.Base(file), model))
				}
			}
		}
	}
	o.report["session_models"] = seen
	o.note("each session's models: %v", seen)
	if len(stray) > 0 {
		o.fails("one-provider", "the sessions ran on models of more than the run's one provider %v: %v", want, stray)
	}
}

// keep writes the run's evidence: every verdict, every session and report.json.
func (o *oneProvider) keep() {
	if o.d != nil {
		o.keepGitHub()
		o.keepSessions()
	}
	model := "standin"
	if o.onGateway() {
		model = o.gateway.id
	}
	o.report["check"], o.report["arm"], o.report["model"], o.report["verdicts"] = "c-one-provider", o.arm, model, o.verdicts
	o.reviewsMu.Lock()
	o.report["reviews_told_to_the_daemon"] = slices.Clone(o.reviewsTold)
	o.reviewsMu.Unlock()
	o.keepJSON("report.json", o.report)
}
