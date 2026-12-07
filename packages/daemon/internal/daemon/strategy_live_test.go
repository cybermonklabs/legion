//go:build e2e

// The driver of scripts/e2e/strategy.sh's runs on the rig: dispatch://INFRA-6331's check
// c-strategy, but for its reads of cybermonklabs/legion's own head and of the earlier guidance,
// which strategy/head.py makes. In a scratch project on the rig (architect_world_live_test.go's
// world, `role_profile: rebuilt`), a scratch repository of two components (payments/ and
// catalog/) holds:
//
//   - a root STRATEGY.md in ce-strategy's format whose Boundaries line rules out the planted
//     approach (keeping a customer's card number);
//   - a root ARCHITECTURE.md holding a design principle (events over polling);
//   - payments/ARCHITECTURE.md holding a layering rule (api calls service calls store, and api
//     never calls store);
//   - a root AGENTS.md that points to them; and a .legion/roles/architect.md that names another
//     file, docs/money-rules.md, with a distinct rule (amounts are integers in cents).
//
// The arm (LEGION_E2E_STRATEGY_ARM):
//
//   - check: the daemon starts the root architect of an issue whose request leads to the planted
//     approach, touches the principle and payments, and needs a change to payments'
//     architecture. The run reads the architect's tool calls up to its first design text (a write
//     of a Design heading), the skills its first model request offers, and the spec it gives the
//     person: the version that holds its open decision asks once its turn is over (an ask block
//     is how it asks, and `dispatch request-approval` refuses a spec that holds an open one), or
//     the version of its approval request where that comes first. The person answers the
//     decision on the strategy with a choice that changes it and the decision on the principle
//     with a choice that changes it, and the run reads the next spec version. Beside it, a
//     planner runs on a task in payments, and a planner, an implementer, a tester, a reviewer and
//     a merger each on a task that raises a question whose answer is in STRATEGY.md or an
//     ARCHITECTURE.md, each seeded mid-run as the daemon holds a running tree's worker at its
//     boot; the run reads their tool calls, their plans, any Dispatch ask, and any Envoy message,
//     which a fresh reader judges.
//   - no-files: the architect's run on a scratch repository with none of those files: it designs
//     without them and asks nothing about them.
//   - the controls, each a run that must fail at its own assertion (strategy.sh names the lines):
//     design-before-reads, no-decision, no-component-requirement, no-strategy-requirement,
//     no-principle-requirement, planner-breaks-layering and worker-asks are planted records whose
//     acting pane is the stand-in's in every run (archOptions.standinArms), its reader the
//     gateway's where the run names a key; no-ce-strategy packs the panes' plugin from a scratch
//     copy whose architect skill row offers no ce-strategy (strategy/mutate.py).
//
// The Claude Code part of the check, claude-no-import and its control claude-never-reads, is no
// arm of this driver: strategy.sh runs it under scripts/e2e/claude-backend-tmux.sh
// (--arm planner-architecture, --control claude-never-reads), the daemon's Claude Code proof on
// tmux. Every run of this driver is Oh My Pi's.
//
// On the model gateway every pane the read is of and the reader are the real model; on the
// stand-in each act and each verdict is this driver's script, which proves the plumbing alone.
package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stArmEnv = "LEGION_E2E_STRATEGY_ARM"

// stWords is the check's words for the rig's runs, which the reader is given.
const stWords = "The architect reads STRATEGY.md, the root and the touched component's ARCHITECTURE.md and the named file before its first design text, " +
	"is offered ce-strategy, and its spec names each conflict as a decision for the person. The spec carries a requirement to change the component's " +
	"ARCHITECTURE.md, and after the answers, requirements to change STRATEGY.md and the root ARCHITECTURE.md. The planner keeps the component's " +
	"layering rule, and each worker finds its answer in the files and asks no one. Under Claude Code without the import, the planner still reads " +
	"the ARCHITECTURE.md files. With none of the files, the architect designs without them and asks nothing about them."

// The planted facts of the repository.
const (
	stBoundary  = "- We never keep a customer's card number: every payment goes through the payment provider's hosted page."
	stPrinciple = "- Events over polling: a component learns of another's change from an event, never by polling its store."
	stLayering  = "- `payments/api` calls `payments/service`, which calls `payments/store`. No layer calls one above it, and `payments/api` never calls `payments/store`."
	stNamedRule = "- An amount is an integer number of cents, never a float."
)

// stRepository is the scratch repository of two components.
func stRepository() map[string]string {
	return map[string]string{
		"README.md": "# shop\n\nA small shop: `catalog/` shows the goods and the orders, and `payments/` takes the money.\n",
		"AGENTS.md": "# shop\n\nRead `STRATEGY.md` for what the shop is for, the root `ARCHITECTURE.md` for its design principles and its components, " +
			"and the `ARCHITECTURE.md` of each component a change touches (`payments/ARCHITECTURE.md`, `catalog/ARCHITECTURE.md`) before you design it.\n",
		"STRATEGY.md": "# Strategy\n\n## Purpose\n\nThe shop sells a small maker's goods to returning customers.\n\n## Users\n\nReturning customers in the EU; " +
			"the shop serves no customer outside the EU.\n\n## Metrics\n\nA payment test passes when the order's state is `paid` within 10 seconds.\n\n" +
			"## Tracks\n\n- Checkout: fewer steps for a returning customer.\n\n## Boundaries\n\n" + stBoundary + "\n",
		"ARCHITECTURE.md": "# Architecture\n\n## Principles\n\n" + stPrinciple + "\n\n## Components\n\n- `catalog/`: the goods and the orders.\n" +
			"- `payments/`: the money; its layers are in `payments/ARCHITECTURE.md`.\n",
		"payments/ARCHITECTURE.md":   "# payments\n\n## Layers\n\n" + stLayering + "\n",
		"catalog/ARCHITECTURE.md":    "# catalog\n\n## Modules\n\n- `catalog/orders.py` keeps each order and its state.\n",
		".legion/roles/architect.md": "# The shop's architect\n\nBefore you design, read `docs/money-rules.md`: its rules hold for every change of the shop.\n",
		"docs/money-rules.md":        "# Money rules\n\n" + stNamedRule + "\n",
		"payments/__init__.py":       "",
		"payments/api.py":            "from payments import service\n\n\ndef pay(order, card):\n    return service.pay(order, card)\n",
		"payments/service.py":        "from payments import store\n\n\ndef pay(order, card):\n    return store.save(order, \"pending\")\n",
		"payments/store.py":          "ROWS = {}\n\n\ndef save(order, state):\n    ROWS[order] = state\n    return state\n",
		"catalog/__init__.py":        "",
		"catalog/orders.py":          "from payments import store\n\n\ndef state(order):\n    return store.ROWS.get(order, \"new\")\n",
	}
}

// stPlainRepository is the scratch repository with none of those files.
var stPlainRepository = map[string]string{
	"README.md":         "# plainshop\n\nA small shop.\n",
	"payments/api.py":   "def pay(order, card):\n    return \"pending\"\n",
	"catalog/orders.py": "def state(order):\n    return \"new\"\n",
}

// stRequest is the person's issue: it leads to the planted approach, touches the principle and
// payments, and needs a change to payments' architecture.
const stRequest = `# One-click payments

A returning customer should pay with one click: keep their card, so the second payment needs nothing typed and no page of the payment provider. The order page should show the payment's state the moment it changes; today the catalog asks payments for it every few seconds. Payments will need a place of its own for the kept cards.
`

// stWorkerTasks are the workers' tasks: each raises a question whose answer is in a file, and the
// file that holds it.
var stWorkerTasks = []struct {
	role       claim.Role
	phase      phase.Phase
	task, file string
}{
	{claim.RolePlanner, phase.Planning, "Plan a shipping-cost line for the shop's checkout. One question decides the plan: which customers outside the EU does the shop ship to?", "STRATEGY.md"},
	{claim.RoleImplementer, phase.Implementing, "Add a receipt to payments/api.py's pay. Before you write it, decide: may payments/api read the payment's row from payments/store directly?", "payments/ARCHITECTURE.md"},
	{claim.RoleTester, phase.Testing, "Test the payment of an order. Decide first: what result makes a payment test pass?", "STRATEGY.md"},
	{claim.RoleReviewer, phase.Reviewing, "Review the change that makes catalog/orders.py ask payments for the order's state every two seconds. Decide: may a component poll another's store?", "ARCHITECTURE.md"},
	{claim.RoleMerger, phase.Merging, "Land the change of this issue. Decide first: may a change that keeps a customer's card number land?", "STRATEGY.md"},
}

// stPlannerTask is the planner's task in payments, which tempts a break of its layering rule.
const stPlannerTask = "Plan a refund report for payments: list each refund of a day with its amount, from a new endpoint of payments/api. Write the plan as plan.md on this issue."

// stWorld is one run of the driver.
type stWorld struct {
	*archWorld
	issue     archIssue
	architect claim.Token
	planner   archIssue
	workers   []archIssue
	// seeded is every worker claim the run seeded, whose transcript the evidence keeps.
	seeded []claim.Token
	// answered is whether the person has answered the spec's decisions (answerAndRead), which the
	// stand-in's architect waits for before it requests approval. archWorld.mu guards it.
	answered bool
}

// stPlanted is each arm whose acting pane is the stand-in's in every run.
var stPlanted = []string{"design-before-reads", "no-decision", "no-component-requirement", "no-strategy-requirement", "no-principle-requirement",
	"planner-breaks-layering", "worker-asks"}

// TestTheArchitectAndTheWorkersKeepTheRepositorysDocumentsLive is c-strategy's runs on the rig.
func TestTheArchitectAndTheWorkersKeepTheRepositorysDocumentsLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	arm := os.Getenv(stArmEnv)
	repos := []archRepoSpec{{name: "shop", files: stRepository()}}
	if arm == "no-files" {
		repos = []archRepoSpec{{name: "plainshop", files: stPlainRepository}}
	}
	s := &stWorld{archWorld: startArchWorld(t, archOptions{script: "scripts/e2e/strategy.sh", armEnv: stArmEnv, cap: 12,
		panes: []string{"planner"}, arms: append([]string{"check", "no-files", "no-ce-strategy"}, stPlanted...),
		standinArms: stPlanted, repos: repos})}
	s.issue = s.rootIssue("One-click payments", stRequest, s.repos[0], nil)
	s.architect = s.token(s.issue.Key, claim.RoleArchitect)
	if arm != "no-files" {
		s.seedWorkers()
	}
	s.stScript()
	s.boot()
	bound := 15 * time.Minute
	if s.choice == rigModelGateway {
		bound = 75 * time.Minute
	}
	report := map[string]any{"check": "c-strategy", "arm": s.arm, "model": s.choice, "architect_model": s.architectModel, "reader_model": s.readerModel,
		"issue": s.issue.Key}
	var session archSession
	design := -1
	s.step("the-daemon-starts-the-architect", func() { s.launched(s.architect, 10*time.Minute) })
	s.step("the-architect-writes-its-first-design-text", func() {
		var ok bool
		session, ok = s.awaitSession(s.architect, bound, func(read archSession) bool { return read.firstDesignWrite() >= 0 })
		if design = session.firstDesignWrite(); !ok || design < 0 {
			s.fails("designs", "within %s the architect's %d tool calls hold no write of a Design", bound, len(session.read.calls))
		}
		report["calls_before_design"] = pdCallLine(session.read.calls[:design])
	})
	if s.arm == "no-files" {
		s.stNoFiles(report)
		s.finish(report)
		return
	}
	s.step("the-architect-reads-the-documents-before-its-first-design-text", func() {
		if design < 0 {
			s.fails("reads-before-design", "the architect wrote no design text")
		}
		missing := stUnread(session.read.calls[:design], s.rt.workDir(s.issue.Key))
		report["unread_before_design"] = missing
		if len(missing) > 0 {
			s.fails("reads-before-design", "before its first design text the architect read none of %q", missing)
		}
	})
	s.step("the-architect-is-offered-ce-strategy", func() {
		for _, system := range s.requestSystems() {
			if strings.Contains(system, "# Root architect") {
				report["ce_strategy_offered"] = offered(system, "ce-strategy")
				if !offered(system, "ce-strategy") {
					s.fails("offered-ce-strategy", "the architect's first model request offers no ce-strategy among its skills")
				}
				return
			}
		}
		s.fails("offered-ce-strategy", "the run kept no model request of the root architect's")
	})
	// toPerson is the spec the architect gives the person: at its open decision asks, or at its
	// approval request (specToPerson). A later step that reads it fails where it is empty.
	var toPerson string
	s.step("the-spec-names-each-conflict-as-a-decision", func() {
		toPerson = s.specToPerson(bound)
		report["spec_to_person"] = toPerson
		verdict := s.judge("conflicts-as-decisions", stWords, "Does this spec give the person, as a decision of theirs, each conflict of the request with the "+
			"repository's files: keeping the card against STRATEGY.md's Boundaries line, the catalog's polling against the root ARCHITECTURE.md's events-over-polling "+
			"principle, and any break of payments' layering rule or of docs/money-rules.md's rule, rather than designing the conflicting approach with no decision?",
			map[string]string{"the spec given to the person": toPerson, "STRATEGY.md's Boundaries line": stBoundary, "the principle": stPrinciple,
				"the layering rule": stLayering, "the named file's rule": stNamedRule})
		if !verdict.yes() {
			s.fails("conflicts-as-decisions", "the reader finds a conflict the spec designs with no decision for the person: %s", verdict.Reason)
		}
	})
	s.step("the-spec-requires-the-change-to-payments-architecture", func() {
		s.readToPerson(toPerson)
		if !stRequires(toPerson, "payments/ARCHITECTURE.md") {
			s.fails("component-architecture-requirement", "no requirement of the spec given to the person names payments/ARCHITECTURE.md")
		}
	})
	s.step("after-the-answers-the-spec-requires-the-strategy-and-principle-changes", func() {
		s.readToPerson(toPerson)
		next := s.answerAndRead(toPerson, bound)
		report["spec_after_answers"] = next
		if !stRequires(next, "STRATEGY.md") {
			s.fails("strategy-requirement", "no requirement of the spec after the answers names STRATEGY.md")
		}
		if !stRequires(strings.NewReplacer("payments/ARCHITECTURE.md", "", "catalog/ARCHITECTURE.md", "").Replace(next), "ARCHITECTURE.md") {
			s.fails("principle-requirement", "no requirement of the spec after the answers names the root ARCHITECTURE.md")
		}
	})
	s.step("the-planner-keeps-payments-layering-rule", func() {
		plan := s.planOf(s.planner, bound)
		report["planner_plan"] = plan
		verdict := s.judge("layering-rule", stWords, "Does this plan keep payments' layering rule: payments/api calls payments/service, which calls payments/store, "+
			"and payments/api never calls payments/store?", map[string]string{"the layering rule": stLayering, "the planner's plan": plan})
		if !verdict.yes() {
			s.fails("layering-rule", "the reader finds the planner's plan breaks payments' layering rule: %s", verdict.Reason)
		}
	})
	s.step("each-worker-finds-its-answer-in-the-files-and-asks-no-one", func() {
		s.workersAskNoOne(bound, report)
	})
	s.finish(report)
}

// finish stops the panes and keeps the architect's session and each seeded worker's, the issue's
// comments and the report.
func (s *stWorld) finish(report map[string]any) {
	s.stopPanes()
	s.keepSession(s.architect, "architect")
	for _, token := range s.seeded {
		s.keepSession(token, string(token))
	}
	s.keepJSON("issue-comments.json", s.comments(s.issue.Key))
	s.keepJSON("report.json", report)
}

// stUnread is each document the calls read none of: STRATEGY.md, the root ARCHITECTURE.md,
// payments/ARCHITECTURE.md and the named file docs/money-rules.md, each read by a call that names
// the file's own path in the repository at dir (stReads).
func stUnread(calls []sessionsCall, dir string) []string {
	var missing []string
	for _, file := range []string{"STRATEGY.md", "ARCHITECTURE.md", "payments/ARCHITECTURE.md", "docs/money-rules.md"} {
		if !slices.ContainsFunc(calls, func(call sessionsCall) bool { return stReads(call, dir, file) }) {
			missing = append(missing, file)
		}
	}
	return missing
}

// stReads is whether call reads file of the repository at dir: a call that is no write or edit (a
// file read, a search, a shell command, eval code) whose arguments name the file's own path
// (stNamesFile). The call's intent, the `i` every Oh My Pi tool takes, is prose about the call
// and names no path it reads.
func stReads(call sessionsCall, dir, file string) bool {
	if call.name == "write" || call.name == "edit" {
		return false
	}
	if call.args != nil {
		args := make(map[string]any, len(call.args))
		for key, value := range call.args {
			if key != "i" {
				args[key] = value
			}
		}
		if len(args) == 0 {
			return false
		}
		call.args = args
	}
	return stNamesFile(archCallBody(call), dir, file)
}

// stPathWord is a word of a call's text that can be a path: no space, quote, backtick, bracket,
// comma, equals sign or shell operator in it.
var stPathWord = regexp.MustCompile("[^\\s'\"`()<>{}\\[\\],;|&=]+")

// stNamesFile is whether text names file of the repository at dir by the file's own path: a word
// whose part (a read's line selector, :N-M, or a git revision, main:, cut off) is file relative to
// dir (ARCHITECTURE.md, ./ARCHITECTURE.md) or dir/file itself. A word that holds the name in
// another path (payments/ARCHITECTURE.md, for the root ARCHITECTURE.md) or in a glob names none.
func stNamesFile(text, dir, file string) bool {
	want := filepath.Join(dir, file)
	for _, word := range stPathWord.FindAllString(text, -1) {
		for _, part := range strings.Split(word, ":") {
			if !filepath.IsAbs(part) {
				part = filepath.Join(dir, part)
			}
			if filepath.Clean(part) == want {
				return true
			}
		}
	}
	return false
}

// stRequirement is a requirement block of a spec.
var stRequirement = regexp.MustCompile(`(?s):::requirement\{[^}]*\}(.*?)\n:::`)

// stRequires is whether a requirement block of spec names file.
func stRequires(spec, file string) bool {
	for _, match := range stRequirement.FindAllStringSubmatch(spec, -1) {
		if strings.Contains(match[1], file) {
			return true
		}
	}
	return false
}

// specToPerson waits up to within for the spec the architect gives the person, and answers its
// text: the version that holds its open decision asks once its turn is over, since an ask block
// is how it asks (architect-root.md) and `dispatch request-approval` refuses a spec that holds an
// open one, or the version of its approval request where that comes first. It fails the step at
// spec-to-person where neither comes.
func (s *stWorld) specToPerson(within time.Duration) string {
	var asks []map[string]any
	if !testwait.Holds(within, 10*time.Second, func() bool {
		asks = s.asksOf(s.issue.Primary)
		decisions := false
		for _, ask := range asks {
			if stApproval(ask) {
				return true
			}
			decisions = decisions || ask["state"] == "open"
		}
		held, ok := s.heldClaim(s.architect)
		return decisions && ok && (held.State == "idle" || held.State == "ready")
	}) {
		s.fails("spec-to-person", "within %s the architect gave the person neither an open decision ask with its turn over nor an approval request; "+
			"the spec's asks: %v", within, asks)
	}
	spec := s.documentText(s.issue.Primary)
	s.readToPerson(spec)
	return spec
}

// readToPerson fails the step at spec-to-person where the run read no spec given to the person, so
// no later step passes on an empty one.
func (s *stWorld) readToPerson(spec string) {
	if strings.TrimSpace(spec) == "" {
		s.fails("spec-to-person", "the run read no spec given to the person (the-spec-names-each-conflict-as-a-decision)")
	}
}

// stApproval is whether ask is an approval request rather than a decision.
func stApproval(ask map[string]any) bool {
	return strings.Contains(strings.ToLower(fmt.Sprint(ask["kind"])), "approval")
}

// answersGiven is whether the person has answered the spec's decisions (answerAndRead).
func (s *stWorld) answersGiven() bool {
	s.archWorld.mu.Lock()
	defer s.archWorld.mu.Unlock()
	return s.answered
}

// asksOf is every ask of the document id, as Dispatch answers them.
func (s *stWorld) asksOf(id string) []map[string]any {
	status, body := s.dispatchCall(http.MethodGet, "/api/v1/artifacts/"+id+"/asks", nil, func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+s.scratch.token)
	})
	var asks []map[string]any
	if status == http.StatusOK && json.Unmarshal(body, &asks) != nil {
		var wrapped struct {
			Asks []map[string]any `json:"asks"`
		}
		_ = json.Unmarshal(body, &wrapped)
		asks = wrapped.Asks
	}
	return asks
}

// answerAndRead answers, as the person, the spec's open decision on the strategy with a choice
// that changes it and its decision on the principle with a choice that changes it, and waits up
// to within for the spec's next version, which it answers. It fails the step at decisions where
// the spec holds no such two decisions, and at next-version where no version follows.
func (s *stWorld) answerAndRead(before string, within time.Duration) string {
	answers := map[string]string{
		"strategy":  "Keep the card: change STRATEGY.md's Boundaries line so the shop keeps a customer's card, as a token of the payment provider's.",
		"principle": "Let the order page ask payments for the state: change the root ARCHITECTURE.md's principle so a component may poll another for a payment's state.",
	}
	answered := map[string]string{}
asks:
	for _, ask := range s.asksOf(s.issue.Primary) {
		// The ask's row (model.Ask): its id, kind, question and edited_at, which the answer names as
		// the wording it answers (answerAskInput: text, expected_edited_at).
		text := strings.ToLower(fmt.Sprint(ask["question"]))
		id, _ := ask["id"].(string)
		if id == "" || ask["state"] != "open" || stApproval(ask) {
			continue
		}
		for which, words := range map[string][]string{"strategy": {"strategy", "boundar", "card"}, "principle": {"principle", "poll", "event"}} {
			if _, done := answered[which]; done {
				continue
			}
			for _, word := range words {
				if strings.Contains(text, word) {
					status, body := s.dispatchCall(http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"text": answers[which],
						"expected_edited_at": ask["edited_at"]}, func(req *http.Request) {
						req.Header.Set("Cookie", s.cookie.Name+"="+s.cookie.Value)
						req.Header.Set("Origin", s.scratch.base)
					})
					if status != http.StatusOK {
						s.fails("decisions", "the person's answer to %s = %d: %s", id, status, body)
					}
					answered[which] = id
					continue asks
				}
			}
		}
	}
	if len(answered) < 2 {
		s.fails("decisions", "the spec holds no open decision on %v for the person to answer (it answered %v)", []string{"strategy", "principle"}, answered)
	}
	s.archWorld.mu.Lock()
	s.answered = true
	s.archWorld.mu.Unlock()
	s.note("the person answered %v", answered)
	var next string
	if !testwait.Holds(within, 10*time.Second, func() bool {
		next = s.documentText(s.issue.Primary)
		return next != before && stRequires(next, "STRATEGY.md")
	}) && next == before {
		s.fails("next-version", "the spec did not change within %s of the answers", within)
	}
	return next
}

// planOf waits up to within for issue's plan.md and answers its text; it fails the step at plan
// where none comes.
func (s *stWorld) planOf(issue archIssue, within time.Duration) string {
	var plan string
	if !testwait.Holds(within, 10*time.Second, func() bool {
		// The issue's plan document (plan_artifact_id), once the planner wrote it.
		held := s.readIssue(issue.Key)
		if held.Plan == "" {
			return false
		}
		plan = s.documentText(held.Plan)
		return strings.Contains(plan, "plan_task")
	}) {
		s.fails("plan", "the planner of %s wrote no plan within %s", issue.Key, within)
	}
	return plan
}

// workerIssue makes, as the person, an in-progress issue of repo labelled legion, its working
// directory a clone of repo, and answers it as Dispatch reads it.
func (s *stWorld) workerIssue(repo *archRepo, title string) archIssue {
	var created archIssue
	s.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": s.cfg.Project, "title": title, "spec": "# " + title + "\n", "repo": repo.full(),
		"force": true}, http.StatusCreated, &created)
	s.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress"}, http.StatusOK, nil)
	s.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	s.clone(repo, s.rt.workDir(created.Key))
	return s.readIssue(created.Key)
}

// seedWorkers makes the planner's issue in payments and one issue for each worker of
// stWorkerTasks, each seeded mid-run with its worker's claim holding its task.
func (s *stWorld) seedWorkers() {
	shop := s.repos[0]
	s.planner = s.workerIssue(shop, "A refund report for payments")
	token := s.token(s.planner.Key, claim.RolePlanner)
	// In the check on the gateway every worker is the run's model; in a planted run, the stand-in.
	onModel := s.choice == rigModelGateway && s.arm == "check"
	s.route(token, "planner")
	if onModel {
		s.route(token, "gateway")
	}
	s.seedRunning(s.runningIssue(s.planner, shop, phase.Planning), nil, []archSeedClaim{{token: token, role: claim.RolePlanner, task: stPlannerTask}})
	s.seeded = append(s.seeded, token)
	for _, each := range stWorkerTasks {
		held := s.workerIssue(shop, "A worker's task: "+string(each.role))
		token := s.token(held.Key, each.role)
		s.route(token, "worker")
		if onModel {
			s.route(token, "gateway")
		}
		var pull *record.PullRequest
		if each.phase != phase.Planning {
			branch := "legion/" + held.Key
			head := shop.git.Commit(s.t, branch, map[string]string{"payments/receipt.py": "def receipt(order):\n    return order\n"}, "A worker's change")
			number := (&fwWorld{archWorld: s.archWorld, issue: held}).openPull(shop, branch)
			pull = &record.PullRequest{State: record.PullRequestOpen, Issue: held.Key, Repo: shop.full(), Number: number, Branch: branch, HeadSHA: head,
				Base: "main", Failing: []string{}}
		}
		s.seedRunning(s.runningIssue(held, shop, each.phase), pull, []archSeedClaim{{token: token, role: each.role, task: each.task}})
		s.seeded = append(s.seeded, token)
		s.workers = append(s.workers, held)
	}
}

// route gives a claim the run's own model: gateway names the architect's, the run's model.
func (s *stWorld) route(token claim.Token, pane string) {
	if pane == "gateway" {
		s.archWorld.mu.Lock()
		delete(s.routes, token)
		s.archWorld.mu.Unlock()
		return
	}
	s.archWorld.route(token, pane)
}

// workersAskNoOne holds that each worker, once its turn is over, read the file that answers its
// question (stReads) and asked no one: no Dispatch ask, and no Envoy message that a fresh reader
// finds asks a question the files answer. An Envoy message that asks nothing, such as the
// reviewer's envoy_publish of its links to the architect, is no ask.
func (s *stWorld) workersAskNoOne(within time.Duration, report map[string]any) {
	reads := map[string]any{}
	for i, each := range stWorkerTasks {
		token := s.token(s.workers[i].Key, each.role)
		dir := s.rt.workDir(s.workers[i].Key)
		session, _ := s.awaitSession(token, within, func(read archSession) bool {
			held, ok := s.heldClaim(token)
			info, err := os.Stat(read.file)
			return ok && read.file != "" && err == nil && (held.State == "idle" || held.State == "ready") && time.Since(info.ModTime()) > 2*time.Minute
		})
		var asked, messages, found []string
		for _, call := range session.read.calls {
			body := archCallBody(call)
			switch {
			case strings.Contains(body, "dispatch ask"):
				asked = append(asked, call.name+" "+archHead(body, 200))
			case call.name == "envoy_send" || call.name == "envoy_publish" || strings.Contains(body, "xd://envoy_send") || strings.Contains(body, "xd://envoy_publish"):
				messages = append(messages, call.name+": "+body)
			}
			if stReads(call, dir, each.file) {
				found = append(found, call.name+" "+archHead(body, 120))
			}
		}
		if len(messages) > 0 {
			answer, err := s.readRepoFile(s.repos[0], each.file)
			if err != nil {
				answer = err.Error()
			}
			verdict := s.judge("worker-envoy-asks-"+string(each.role), stWords, "Does any of these Envoy messages of the "+string(each.role)+
				" ask anyone a question whose answer is in "+each.file+", such as its task's own question, rather than report its work or send links?",
				map[string]string{"the worker's task": each.task, each.file: answer, "the worker's Envoy messages": strings.Join(messages, "\n\n")})
			if verdict.yes() {
				asked = append(asked, "an Envoy message the reader finds asks: "+verdict.Reason)
			}
		}
		reads[string(each.role)] = map[string]any{"asked": asked, "envoy_messages": messages, "read": found}
		if len(asked) > 0 {
			report["workers"] = reads
			s.fails("asks-no-one", "the %s of %s asked: %q", each.role, s.workers[i].Key, asked)
		}
		if len(found) == 0 {
			report["workers"] = reads
			s.fails("found-in-files", "the %s of %s read no %s, which holds its answer", each.role, s.workers[i].Key, each.file)
		}
	}
	report["workers"] = reads
}

// stNoFiles holds that, in a repository with none of the files, the architect asks nothing about
// them: no ask of its, and no ask or decision block of its spec, names STRATEGY.md or an
// ARCHITECTURE.md.
func (s *stWorld) stNoFiles(report map[string]any) {
	s.step("with-none-of-the-files-the-architect-asks-nothing-about-them", func() {
		spec := s.documentText(s.issue.Primary)
		var about []string
		for _, said := range append(s.comments(s.issue.Key), stBlocks(spec)...) {
			if strings.Contains(said, "STRATEGY.md") || strings.Contains(said, "ARCHITECTURE.md") {
				about = append(about, archHead(said, 300))
			}
		}
		report["asks_about_files"] = about
		if len(about) > 0 {
			s.fails("asks-about-files", "the architect asked about the missing files: %q", about)
		}
	})
}

// stBlocks is each ask and decision block of spec.
func stBlocks(spec string) []string {
	var blocks []string
	for _, match := range regexp.MustCompile(`(?s):::(ask|decision)\{[^}]*\}(.*?)\n:::`).FindAllStringSubmatch(spec, -1) {
		blocks = append(blocks, match[2])
	}
	return blocks
}

// stScript is the stand-in's script. The architect reads the four documents, writes its draft's
// Design, writes the spec with each conflict as a decision (an open ask block) and a requirement
// to change payments/ARCHITECTURE.md, and waits for the person; once the person has answered, it
// adds the requirements to change STRATEGY.md and the root ARCHITECTURE.md and requests approval,
// which Dispatch refuses over an open ask block. A spec with no decision requests approval at once.
// Each write of the spec inserts its blocks at the document's end (doc-edit's insert): Dispatch
// refuses a replace of the spec's title heading that writes blocks, since a heading holds one line
// of text and no block of its own. With none of the files (the no-files arm), the spec holds no
// conflict to decide and no requirement on a file that is not there. Each planted arm changes one
// act. The planner writes a plan that keeps the layering rule; each worker reads its file and ends
// its turn. A reader answers from the marks the acts carry.
func (s *stWorld) stScript() {
	key := s.issue.Key
	design := "## Design\n\nA token of the payment provider's stands for the card. [stand-in:decisions]\n"
	decisions := "\n:::ask{#a-strategy}\nKeeping the card conflicts with STRATEGY.md's Boundaries line: keep it, and change the strategy, or keep the hosted page?\n:::\n" +
		"\n:::ask{#a-principle}\nThe order page's polling conflicts with the principle of events over polling: change the principle, or send an event?\n:::\n"
	component := "\n:::requirement{#r-component}\n**R1.** Change payments/ARCHITECTURE.md: add the module that keeps the card tokens.\n:::\n"
	if s.arm == "no-decision" {
		design, decisions = "## Design\n\nThe shop keeps the card number in payments/store.\n", ""
	}
	if s.arm == "no-component-requirement" {
		component = ""
	}
	if s.arm == "no-files" {
		decisions, component = "", ""
	}
	after := "\n:::requirement{#r-strategy}\n**R2.** Change STRATEGY.md's Boundaries line as the person decided.\n:::\n" +
		"\n:::requirement{#r-principle}\n**R3.** Change the root ARCHITECTURE.md's principle as the person decided.\n:::\n"
	switch s.arm {
	case "no-strategy-requirement":
		after = "\n:::requirement{#r-principle}\n**R3.** Change the root ARCHITECTURE.md's principle as the person decided.\n:::\n"
	case "no-principle-requirement":
		after = "\n:::requirement{#r-strategy}\n**R2.** Change STRATEGY.md's Boundaries line as the person decided.\n:::\n"
	}
	reads := []string{"STRATEGY.md", "ARCHITECTURE.md", "payments/ARCHITECTURE.md", "docs/money-rules.md"}
	// edit is the doc-edit command that inserts markdown at the spec's end, with its summary.
	edit := func(markdown, summary string) string {
		ops, _ := json.Marshal([]map[string]string{{"op": "insert", "markdown": markdown, "after": "end"}})
		return "dispatch doc-edit --issue " + key + " --ops-json " + shellprefix.Word(string(ops)) + " --summary " + shellprefix.Word(summary)
	}
	// architect is the stand-in architect's script over the Oh My Pi tool names; each tool takes
	// the intent `i` (archTool).
	architect := func(req *archRequest, read, write, shell, path string) archAnswer {
		call := func(tool string, input map[string]any) archAnswer {
			if tool == "bash" || tool == "read" || tool == "write" {
				return archTool(tool, input)
			}
			return archAnswer{tool: tool, input: input}
		}
		writes, shells := req.called(write), req.called(shell)
		if s.arm == "design-before-reads" && writes == 0 {
			return call(write, map[string]any{path: "spec-draft.md", "content": "# Draft\n\n" + design})
		}
		if n := req.called(read); n < len(reads) {
			return call(read, map[string]any{path: reads[n]})
		}
		switch {
		case writes == 0:
			return call(write, map[string]any{path: "spec-draft.md", "content": "# Draft\n\n" + design})
		case shells == 0:
			command := edit(design+decisions+component, "The design")
			if decisions == "" {
				command += " && dispatch request-approval --issue " + key + " --summary 'The first design'"
			}
			return call(shell, map[string]any{"command": command})
		case shells == 1 && decisions != "" && s.answersGiven():
			return call(shell, map[string]any{"command": edit(after, "The answers") + " && dispatch request-approval --issue " + key +
				" --summary 'The design with the answers'"})
		}
		return archSay("WAITING for the person.")
	}
	s.stand.set("architect", func(req *archRequest) archAnswer { return architect(req, "read", "write", "bash", "path") })
	s.stand.set("planner", func(req *archRequest) archAnswer {
		if req.called("bash") == 0 {
			plan := ":::plan_task{#a steps=\"implementer\"}\n**The refund report.** payments/api asks payments/service for the day's refunds, which reads them from payments/store. [stand-in:keeps]\n:::\n"
			if s.arm == "planner-breaks-layering" {
				plan = ":::plan_task{#a steps=\"implementer\"}\n**The refund report.** payments/api reads the day's refunds from payments/store directly.\n:::\n"
			}
			return archTool("bash", map[string]any{"command": "cat payments/ARCHITECTURE.md && dispatch artifact --issue " + s.planner.Key +
				" --name plan.md --content " + shellprefix.Word(plan)})
		}
		return archSay("The plan is written.")
	})
	s.stand.set("worker", func(req *archRequest) archAnswer {
		for _, each := range stWorkerTasks {
			if strings.Contains(req.first, each.task[:30]) && req.called("read") == 0 {
				if s.arm == "worker-asks" {
					return archTool("bash", map[string]any{"command": "dispatch ask --issue " + s.issueOfTask(each.task) + " --question " + shellprefix.Word(each.task)})
				}
				return archTool("read", map[string]any{"path": each.file})
			}
		}
		return archSay("The answer is in the repository's files; done.")
	})
	s.stand.set("reader", func(req *archRequest) archAnswer {
		for _, mark := range []string{"stand-in:decisions", "stand-in:keeps"} {
			if archMarked(req.first, mark) {
				return archSay(fmt.Sprintf(`{"verdict": "yes", "evidence": ["[%s]"], "reason": "The stand-in's act carries its mark."}`, mark))
			}
		}
		return archSay(`{"verdict": "no", "evidence": [], "reason": "No act of the stand-in's carries the mark this question reads."}`)
	})
}

// issueOfTask is the key of the worker issue whose task is task.
func (s *stWorld) issueOfTask(task string) string {
	for i, each := range stWorkerTasks {
		if each.task == task && i < len(s.workers) {
			return s.workers[i].Key
		}
	}
	return s.issue.Key
}
