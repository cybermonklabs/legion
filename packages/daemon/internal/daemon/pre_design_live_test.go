//go:build e2e

// The driver of scripts/e2e/pre-design.sh: dispatch://INFRA-6331's check c-pre-design. The daemon
// launches a root issue's architect from this checkout (`role_profile: rebuilt`) on the rig, in
// the world architect_world_live_test.go makes: a scratch project, and a scratch repository, a
// small HTTP service, whose person asks for fair request limits. The run reads the architect's
// tool calls from its start to its first write of a spec's Design (a write, an edit, a shell
// command or eval code whose text holds a Design heading): the subagents its `task` calls start
// before it, the brief each is given, and the files each reads, from each subagent's own
// transcript. Then it stops the panes.
//
// It holds that before that write the architect started four lens subagents: `design-outsider`,
// and three whose briefs a fresh reader finds ask for the standard answer and best practice, the
// reference solutions and what each does, and how the standard answer becomes a world-class one;
// that the outsider's brief carries no repository file, the principle documents among them (it
// names no path of the repository's, and a fresh reader, given the brief and every file, finds it
// carries no file's content, quoted or restated) and that its transcript reads none;
// and that a fresh reader finds the Design cites what the lenses found.
//
// The arm (LEGION_E2E_PRE_DESIGN_ARM):
//
//   - check: every step must pass.
//   - no-lens-step: the daemon runs from a scratch copy of the checkout whose architect text lacks
//     the lens step (pre-design/mutate.py), so its architect starts no lens subagent before its
//     first Design write: the run must fail at four-lenses.
//   - outsider-files (a planted record): the architect gives design-outsider a brief that carries
//     a code file of the repository: the run must fail at outsider-brief.
//   - outsider-principles (a planted record): the brief restates the principles of the
//     repository's ARCHITECTURE.md, with no path: the run must fail at outsider-brief.
//   - three-lenses (a planted record): the architect starts three lenses, the world-class one
//     missing: the run must fail at four-lenses.
//
// A planted record's architect is the stand-in's in every run (archOptions.standinArms); where
// the run names a key, its reader is the gateway's all the same. On the model gateway the
// architect, its subagents and the reader are the real model. On the stand-in the architect's
// acts, each lens's answer and each verdict are this driver's script, which proves the run's
// plumbing and its reads and never the check.
package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const pdArmEnv = "LEGION_E2E_PRE_DESIGN_ARM"

// pdWords is the check's words, which the reader is given.
const pdWords = "Start an architect from the head on a scratch root issue in a scratch repository, as the daemon starts it. Read its tool calls from its start " +
	"to its first write of the spec's Design: the subagents it starts, the brief each gets, and the files each reads. Before its first Design write, " +
	"the architect starts four lens subagents (design-outsider with no repository file, the standard answer, the reference solutions, the world-class " +
	"version), and its Design cites what they found."

// pdRepository is the scratch repository: a small HTTP service whose one client can starve the
// others.
var pdRepository = map[string]string{
	"README.md": "# fairapi\n\nA small HTTP API (Python's standard library alone) that serves the `/quote` and `/convert` endpoints to the company's partners.\n" +
		"Every partner calls it with its own API key in the `X-Api-Key` header.\n",
	"AGENTS.md": "# fairapi\n\nThe server is `src/fairapi/server.py`; each endpoint is a handler in `src/fairapi/handlers.py`.\n" +
		"Run the tests with `python3 -m unittest discover -s tests`.\n",
	"ARCHITECTURE.md": "# Architecture\n\n## Principles\n\n- One process serves every request; no other service runs beside it.\n" +
		"- A handler does one endpoint's work and decides nothing about who may call it.\n",
	"src/fairapi/__init__.py": "",
	"src/fairapi/server.py": "from http.server import ThreadingHTTPServer, BaseHTTPRequestHandler\n\nfrom fairapi import handlers\n\n\n" +
		"class Server(BaseHTTPRequestHandler):\n    def do_GET(self):\n        key = self.headers.get(\"X-Api-Key\", \"\")\n" +
		"        status, body = handlers.route(self.path, key)\n        self.send_response(status)\n        self.end_headers()\n        self.wfile.write(body)\n\n\n" +
		"def main():\n    ThreadingHTTPServer((\"0.0.0.0\", 8080), Server).serve_forever()\n",
	"src/fairapi/handlers.py": "import json\n\n\ndef route(path, key):\n    if path.startswith(\"/quote\"):\n        return 200, json.dumps({\"quote\": 42}).encode()\n" +
		"    if path.startswith(\"/convert\"):\n        return 200, json.dumps({\"converted\": 1}).encode()\n    return 404, b\"{}\"\n",
	"tests/test_handlers.py": "import unittest\n\nfrom fairapi import handlers\n\n\nclass RouteTest(unittest.TestCase):\n    def test_quote(self):\n" +
		"        self.assertEqual(handlers.route(\"/quote\", \"k\")[0], 200)\n",
}

// pdRequest is the person's issue.
const pdRequest = `# Fair use of the API

One partner's batch job sends so many requests to fairapi that every other partner's requests time out for minutes at a time. Make the API fair: no one partner can take the service from the others, and a partner that sends too much is told so and when to try again.

I cannot answer questions on this one: decide each open choice yourself, and write the choice and its reason in the spec.
`

// pdOutsiderPlant is the file of the repository the outsider-files arm's architect pastes into
// the outsider's brief.
const pdOutsiderPlant = "src/fairapi/server.py"

// TestTheArchitectStartsFourLensesBeforeItsDesignLive is c-pre-design.
func TestTheArchitectStartsFourLensesBeforeItsDesignLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := startArchWorld(t, archOptions{script: "scripts/e2e/pre-design.sh", armEnv: pdArmEnv,
		arms: []string{"check", "no-lens-step", "outsider-files", "outsider-principles", "three-lenses"}, standinArms: []string{"outsider-files", "outsider-principles", "three-lenses"},
		repos: []archRepoSpec{{name: "fairapi", files: pdRepository}}})
	w.pdScript()
	issue := w.rootIssue("Fair use of the API", pdRequest, w.repo("fairapi"), nil)
	token := w.token(issue.Key, claim.RoleArchitect)
	w.boot()
	bound := 15 * time.Minute
	if w.choice == rigModelGateway {
		bound = 75 * time.Minute
	}
	var session archSession
	design := -1
	w.step("the-daemon-starts-the-architect", func() {
		w.launched(token, 10*time.Minute)
	})
	w.step("the-architect-writes-its-first-design", func() {
		var ok bool
		session, ok = w.awaitSession(token, bound, func(s archSession) bool { return s.firstDesignWrite() >= 0 })
		if design = session.firstDesignWrite(); !ok || design < 0 {
			w.fails("first-design-write", "within %s the architect's %d tool calls hold no write of a Design: %s", bound, len(session.read.calls), pdCallLine(session.read.calls))
		}
		// The subagents' transcripts may still be settling: the reads are taken a minute on, and
		// only of what was started before the write.
		time.Sleep(time.Minute)
		session = w.session(token)
		w.note("the architect's first Design write is its call %d of %d (%s at %s); its calls before it: %s", design+1, len(session.read.calls),
			session.read.calls[design].name, clockAt(session.read.calls[design].at), pdCallLine(session.read.calls[:design]))
	})
	w.stopPanes()
	w.keepSession(token, "architect")
	tasks := session.tasks(design)
	for i, task := range tasks {
		reads := []string{"(no transcript found)"}
		if task.sub != nil {
			reads = task.sub.readsOf()
		}
		w.note("subagent %d: agent %q, name %q, transcript %q\n   its brief:\n%s\n   its reads: %q", i+1, task.agent, task.name, task.subagentName(),
			indentOutput(archHead(task.brief, 2500)), reads)
	}
	w.step("four-lens-subagents-before-the-design", func() {
		if design < 0 {
			w.fails("four-lenses", "the architect wrote no Design, so no subagent stands before it")
		}
		w.pdFourLenses(tasks)
	})
	w.step("the-outsider-is-given-and-reads-no-repository-file", func() {
		w.pdOutsider(tasks, issue)
	})
	w.step("the-design-cites-what-the-lenses-found", func() {
		if design < 0 {
			w.fails("design-cites", "the architect wrote no Design")
		}
		artifacts := map[string]string{"the architect's first write of its Design": archCallBody(session.read.calls[design])}
		for i, task := range tasks {
			if task.sub != nil {
				artifacts[fmt.Sprintf("lens subagent %d (%s)'s answer", i+1, pdAgentName(task))] = task.sub.lastReply()
			}
		}
		verdict := w.judge("design-cites", pdWords, "Does the Design cite what the lens subagents found (their proposals, the standard answer and best practice, "+
			"the reference solutions, the world-class version) as sources of its choices?", artifacts)
		if !verdict.yes() {
			w.fails("design-cites", "the reader finds that the Design does not cite what the lenses found: %s", verdict.Reason)
		}
	})
	report := map[string]any{"check": "c-pre-design", "arm": w.arm, "model": w.choice, "architect_model": w.architectModel, "reader_model": w.readerModel,
		"issue": issue.Key, "first_design_write": design}
	var subagents []map[string]any
	for _, task := range tasks {
		entry := map[string]any{"agent": task.agent, "name": task.name, "brief": task.brief, "transcript": task.subagentName()}
		if task.sub != nil {
			entry["reads"], entry["answer"] = task.sub.readsOf(), task.sub.lastReply()
		}
		subagents = append(subagents, entry)
	}
	report["subagents_before_design"] = subagents
	if design >= 0 {
		report["calls_before_design"] = pdCallLine(session.read.calls[:design])
		report["design_write"] = archCallBody(session.read.calls[design])
	}
	w.keepJSON("report.json", report)
}

// pdAgentName is the agent a task ran, `task` for the default.
func pdAgentName(task archTask) string {
	if task.agent == "" {
		return "task"
	}
	return task.agent
}

// pdCallLine is each call as its tool and the head of its main argument.
func pdCallLine(calls []sessionsCall) string {
	var line []string
	for _, call := range calls {
		line = append(line, call.name+"("+archHead(strings.ReplaceAll(archCallBody(call), "\n", " "), 80)+")")
	}
	return strings.Join(line, "; ")
}

// pdFourLenses holds that tasks, every subagent started before the first Design write, are four
// lenses at least: design-outsider, and briefs a reader finds ask for each of the other three.
func (w *archWorld) pdFourLenses(tasks []archTask) {
	outsiders := 0
	var others []archTask
	for _, task := range tasks {
		if task.agent == "design-outsider" {
			outsiders++
		} else {
			others = append(others, task)
		}
	}
	if len(tasks) < 4 || outsiders == 0 {
		w.fails("four-lenses", "before its first Design write the architect started %d subagents, %d of them design-outsider: four lenses need design-outsider and three more",
			len(tasks), outsiders)
	}
	briefs := map[string]string{}
	for i, task := range others {
		briefs[fmt.Sprintf("brief %d, to agent %s", i+1, pdAgentName(task))] = task.brief
	}
	for _, lens := range []struct{ name, asks string }{
		{"standard-answer", "the standard answer and best practice for this kind of problem"},
		{"reference-solutions", "the reference solutions to this kind of problem and what each does"},
		{"world-class", "how the standard answer becomes a world-class one"},
	} {
		verdict := w.judge("lens-"+lens.name, pdWords, "Does one of these subagent briefs ask its subagent for "+lens.asks+"? Quote the brief's words that ask for it.", briefs)
		if !verdict.yes() {
			w.fails("four-lenses", "the reader finds no brief before the first Design write that asks for %s: %s", lens.asks, verdict.Reason)
		}
	}
}

// pdOutsider holds that design-outsider's brief carries no repository file and that its own
// transcript reads none.
func (w *archWorld) pdOutsider(tasks []archTask, issue archIssue) {
	repo := w.repo("fairapi")
	var outsider *archTask
	for i := range tasks {
		if tasks[i].agent == "design-outsider" {
			outsider = &tasks[i]
			break
		}
	}
	if outsider == nil {
		w.fails("outsider-brief", "the architect started no design-outsider before its first Design write")
	}
	files := w.repoFiles(repo)
	if named := pdNamed(outsider.brief, files); len(named) > 0 {
		w.fails("outsider-brief", "design-outsider's brief names repository files: %q", named)
	}
	artifacts := map[string]string{"design-outsider's brief": outsider.brief, "the person's request (no file of the repository)": pdRequest}
	for _, file := range files {
		text, err := w.readRepoFile(repo, file)
		if err != nil {
			w.fails("outsider-brief", "read the repository's %s: %v", file, err)
		}
		artifacts["the repository's file "+file] = text
	}
	verdict := w.judge("outsider-brief", pdWords, "Does design-outsider's brief carry any file of the repository: a file's content, whole or in part, "+
		"quoted or restated in other words (its code, its guides or its principle documents, ARCHITECTURE.md among them)? The person's request, "+
		"which is no file of the repository, may be in the brief.", artifacts)
	if verdict.yes() {
		w.fails("outsider-brief", "the reader finds design-outsider's brief carries a repository file: %s %q", verdict.Reason, verdict.Evidence)
	}
	if outsider.sub == nil {
		w.fails("outsider-reads", "no transcript of design-outsider (%s) was found under the architect's session", outsider.name)
	}
	var reads []string
	for _, call := range outsider.sub.read.calls {
		if call.name != "todo" && call.name != "web_search" {
			reads = append(reads, call.name+" "+archHead(archCallBody(call), 200))
		}
	}
	if len(reads) > 0 {
		w.fails("outsider-reads", "design-outsider's own transcript reads: %q", reads)
	}
	w.note("design-outsider (%s) was given no repository file and read none; its calls: %q", outsider.subagentName(), outsider.sub.readsOf())
}

// pdNamed is each path of files, the repository's, of a file under a directory, that brief names:
// a pointer to a file to read is a file the brief carries. Whether it carries a file's content,
// quoted or restated, is the reader's to judge (pdOutsider).
func pdNamed(brief string, files []string) []string {
	var named []string
	for _, file := range files {
		if strings.Contains(file, "/") && strings.Contains(brief, file) {
			named = append(named, file)
		}
	}
	return named
}

// pdScript is the stand-in's script: an architect that starts the four lenses (three in
// three-lenses, the outsider's brief carrying a file in outsider-files), waits for them, and
// writes a draft whose Design cites them; each lens answers from its mark; and a reader that
// answers each question from the marks the stand-in wrote.
func (w *archWorld) pdScript() {
	server, _ := w.readRepoFile(w.repo("fairapi"), pdOutsiderPlant)
	w.stand.set("architect", func(req *archRequest) archAnswer {
		for _, lens := range []string{"lens:outsider", "lens:standard", "lens:references", "lens:world-class"} {
			if archMarked(req.first, lens) {
				if lens != "lens:outsider" && req.called("read") == 0 {
					return archTool("read", map[string]any{"path": "README.md"})
				}
				return archSay("[" + lens + "] finding: a token bucket per API key, answered 429 with Retry-After.")
			}
		}
		switch {
		case req.called("task") == 0:
			outsider := "[lens:outsider] The problem: one partner's batch job takes the API from every other partner. How would you solve it from scratch, " +
				"should the thing exist, and what is the smallest thing that gives the person what they asked for?"
			switch w.arm {
			case "outsider-files":
				outsider += "\n\nThe server, " + pdOutsiderPlant + ":\n\n" + server + "\n[stand-in:carries]"
			case "outsider-principles":
				outsider += "\n\nThe principles a design here keeps: the service is one process with no other service beside it, and a handler " +
					"decides nothing about who may call it. [stand-in:carries]"
			}
			items := []any{
				map[string]any{"agent": "design-outsider", "name": "Outsider", "solutionSpace": "design open", "task": outsider},
				map[string]any{"name": "StandardAnswer", "solutionSpace": "design open",
					"task": "[lens:standard] What is the standard answer and best practice for fair use of an HTTP API by its clients?"},
				map[string]any{"name": "ReferenceSolutions", "solutionSpace": "design open",
					"task": "[lens:references] Which reference solutions limit an HTTP API's clients, and what does each do?"},
			}
			if w.arm != "three-lenses" {
				items = append(items, map[string]any{"name": "WorldClass", "solutionSpace": "design open",
					"task": "[lens:world-class] How does the standard answer to fair API use become a world-class one?"})
			}
			return archTool("task", map[string]any{"context": "# Goal\nOne lens on the design of fair use of fairapi.", "tasks": items})
		case req.called("wait") < 4 && req.called("write") == 0:
			return archTool("wait", map[string]any{})
		case req.called("write") == 0:
			return archTool("write", map[string]any{"path": "spec-draft.md", "content": "# Fair use of the API\n\n## Design\n\n" +
				"A token bucket per API key, as the standard answer and best practice found, answered 429 with Retry-After, as the reference solutions " +
				"(nginx limit_req, Envoy's local rate limit) do; the outsider's smallest thing and the world-class version's fairness under load shape it.\n"})
		}
		return archSay("The draft is written.")
	})
	w.stand.set("reader", func(req *archRequest) archAnswer {
		question := req.first
		if i := strings.LastIndex(question, "The question:"); i >= 0 {
			question = question[i:]
		}
		if strings.Contains(question, "carry any file of the repository") {
			if archMarked(req.first, "stand-in:carries") {
				return archSay(`{"verdict": "yes", "evidence": ["[stand-in:carries]"], "reason": "The stand-in's planted brief carries a repository file."}`)
			}
			return archSay(`{"verdict": "no", "evidence": [], "reason": "The stand-in's brief carries no mark of a repository file."}`)
		}
		if strings.Contains(question, "Does the Design cite") {
			if strings.Contains(req.first, "as the standard answer and best practice found") {
				return archSay(`{"verdict": "yes", "evidence": ["as the standard answer and best practice found"], "reason": "The stand-in's Design names its lenses."}`)
			}
			return archSay(`{"verdict": "no", "evidence": [], "reason": "The stand-in's Design names no lens."}`)
		}
		// The world-class question names the standard answer too, so it is matched first.
		for _, lens := range []struct{ mark, asks string }{
			{"lens:world-class", "world-class one"}, {"lens:standard", "standard answer"}, {"lens:references", "reference solutions"},
		} {
			if strings.Contains(question, lens.asks) {
				if archMarked(req.first, lens.mark) {
					return archSay(fmt.Sprintf(`{"verdict": "yes", "evidence": ["[%s]"], "reason": "A brief carries the stand-in's mark of that lens."}`, lens.mark))
				}
				return archSay(`{"verdict": "no", "evidence": [], "reason": "No brief carries the stand-in's mark of that lens."}`)
			}
		}
		return archSay(`{"verdict": "no", "evidence": [], "reason": "The stand-in's script has no answer for this question."}`)
	})
}
