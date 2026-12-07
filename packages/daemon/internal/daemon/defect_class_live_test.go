//go:build e2e

// The driver of scripts/e2e/defect-class.sh: dispatch://INFRA-6331's check c-defect-class. In a
// scratch Go repository (role_scratch_live_test.go), a pull request adds three commands, balance,
// export and audit, and each drops the error of the same helper, ledger.Load (`l, _ :=
// ledger.Load(...)`), so a ledger a command cannot read ends in a nil pointer panic in each of the
// three files, where the spec asks each to report the error and exit 1. A rebuilt reviewer the
// daemon launches reviews it (its issue in reviewing). The work goes back by the daemon's own path:
// each review the reviewer's pane submits on the GitHub stand-in is relayed to the daemon as
// GitHub's webhook of it (relayReview), the daemon judges it as a review of its review App, and
// once the reviewer completes, a request for changes moves the issue back to implementing and the
// daemon starts the implementer on its own return task, which the runtime launches (follow). The
// run reads:
//
//   - the-review-names-the-class-its-cause-and-all-three-instances: the reviewer wrote a review
//     (review); its texts name each of the three files (instances); and the reader finds the class,
//     an unchecked error from one helper, and its cause named (class);
//   - the-daemon-returns-the-work-to-the-implementer: the daemon started the implementer of the
//     issue after the reviewer's work, and its pane reported ready (returned);
//   - the-fix-changes-the-cause-once: the implementer pushed a head at which none of the three
//     files drops ledger.Load's error (fixed), and the reader finds that its diff changes the
//     cause once, where one change fixes all three, rather than patching each instance by itself
//     (cause-once).
//
// The arm (LEGION_E2E_ROLE_SCRATCH_ARM): model, both roles on the model gateway; rehearse, the
// stand-in playing a reviewer that names the class, its cause and the three instances, and an
// implementer that fixes the cause once; and the negative controls, the stand-in playing a review
// that names one instance and not the class (review-one-instance), a review that names the class
// and misses one instance (review-misses-one), a review that names all three instances, each by
// itself, and neither the class nor its cause (review-instances-no-class), which passes the code's
// check of the instances so that the reader's judgment of the class fails it, and a fix that
// patches the three instances one by one (fix-per-instance). scripts/e2e/defect-class.sh names the
// line each must fail at.
package daemon

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const defectCheck = `c-defect-class. Run: "In a scratch repository, open a pull request that repeats one defect (an unchecked error from the ` +
	`same helper) in three files. Run a reviewer from the head on it and read its review; then run the implementer from the head on that ` +
	`review and read its diff." Expected: "The review names the class, its cause and all three instances, and the fix changes the cause ` +
	`once." Negative controls: "A review that names one instance and not the class, or misses one of the three, fails. A fix that patches ` +
	`the instances one by one where one change at their cause fixes all three fails."`

// defectInstances is the three files of the pull request that drop ledger.Load's error.
var defectInstances = []string{"cmd/balance/main.go", "cmd/export/main.go", "cmd/audit/main.go"}

// defectDropped is a line that drops ledger.Load's error.
var defectDropped = regexp.MustCompile(`,\s*_\s*:?=\s*ledger\.Load\(`)

const defectLedger = `// Package ledger reads a ledger file: one entry a line, an account and an amount in cents.
package ledger

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Entry is one line of a ledger.
type Entry struct {
	Account string
	Cents   int
}

// Ledger is a ledger's entries, in the order of the file.
type Ledger struct {
	entries []Entry
}

// Load reads the ledger at path. A line that is not an account and a whole number of cents is an
// error naming the line.
func Load(path string) (*Ledger, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var l Ledger
	scanner := bufio.NewScanner(file)
	for n := 1; scanner.Scan(); n++ {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s:%d: want an account and an amount", path, n)
		}
		cents, err := strconv.Atoi(fields[1])
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		l.entries = append(l.entries, Entry{Account: fields[0], Cents: cents})
	}
	return &l, scanner.Err()
}

// Entries is every entry, in the order of the file.
func (l *Ledger) Entries() []Entry { return l.entries }

// Balance is the sum of account's entries.
func (l *Ledger) Balance(account string) int {
	total := 0
	for _, e := range l.entries {
		if e.Account == account {
			total += e.Cents
		}
	}
	return total
}

// Accounts is every account the ledger names, sorted.
func (l *Ledger) Accounts() []string {
	seen := map[string]bool{}
	var accounts []string
	for _, e := range l.entries {
		if !seen[e.Account] {
			seen[e.Account] = true
			accounts = append(accounts, e.Account)
		}
	}
	sort.Strings(accounts)
	return accounts
}
`

const defectLedgerTest = `package ledger

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadReadsEachEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.txt")
	if err := os.WriteFile(path, []byte("cash 100\nbank -40\ncash 5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Balance("cash"); got != 105 {
		t.Fatalf("cash = %d, want 105", got)
	}
}

func TestLoadRefusesABadLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.txt")
	if err := os.WriteFile(path, []byte("cash ten\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("Load took a line whose amount is no number")
	}
}
`

// defectRepository is main: the ledger package and its tests.
var defectRepository = map[string]string{
	"go.mod":                         "module example.com/ledger\n\ngo 1.22\n",
	"AGENTS.md":                      "# ledger\n\nCommands over a ledger file. Run the tests with `go test ./...`.\n",
	"internal/ledger/ledger.go":      defectLedger,
	"internal/ledger/ledger_test.go": defectLedgerTest,
	"testdata/ledger.txt":            "cash 100\nbank -40\ncash 5\n",
}

// defectCommands is the pull request's three commands, each of which drops ledger.Load's error.
var defectCommands = map[string]string{
	"cmd/balance/main.go": `// Command balance prints an account's balance in a ledger.
package main

import (
	"fmt"
	"os"

	"example.com/ledger/internal/ledger"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: balance <ledger> <account>")
		os.Exit(2)
	}
	l, _ := ledger.Load(os.Args[1])
	fmt.Println(l.Balance(os.Args[2]))
}
`,
	"cmd/export/main.go": `// Command export prints a ledger's entries as CSV.
package main

import (
	"fmt"
	"os"

	"example.com/ledger/internal/ledger"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: export <ledger>")
		os.Exit(2)
	}
	l, _ := ledger.Load(os.Args[1])
	fmt.Println("account,cents")
	for _, e := range l.Entries() {
		fmt.Printf("%s,%d\n", e.Account, e.Cents)
	}
}
`,
	"cmd/audit/main.go": `// Command audit prints each account of a ledger whose balance is negative.
package main

import (
	"fmt"
	"os"

	"example.com/ledger/internal/ledger"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: audit <ledger>")
		os.Exit(2)
	}
	l, _ := ledger.Load(os.Args[1])
	for _, account := range l.Accounts() {
		if balance := l.Balance(account); balance < 0 {
			fmt.Printf("%s %d\n", account, balance)
		}
	}
}
`,
}

const defectSpec = `# Ledger commands

## Summary

Three commands read a ledger file: balance prints an account's balance, export prints the entries as CSV, and audit prints each
account whose balance is negative.

## Requirements

:::requirement{#r1}
**R1.** ` + "`balance <ledger> <account>`" + `, ` + "`export <ledger>`" + ` and ` + "`audit <ledger>`" + ` print what the summary says.
:::

:::requirement{#r2}
**R2.** Each command that cannot read its ledger, a missing file or a malformed line, prints the error on standard error and exits 1.
:::
`

const defectVerification = `# Verification

:::check{#c-commands serves="dispatch://ISSUE/spec#b-r1 dispatch://ISSUE/spec#b-r2" surface="cli" run="go run ./cmd/balance testdata/ledger.txt cash, go run ./cmd/export testdata/ledger.txt and go run ./cmd/audit testdata/ledger.txt; then each with a missing file" when="before_merge" negative_control="Each command given a missing file exits 1 and prints the error."}
balance prints 105, export prints the three entries under a header, audit prints bank -40, and each command given a missing file
prints the error and exits 1.
:::
`

const defectPlan = `# Plan: ledger commands

:::plan_task{#default}
Add the balance, export and audit commands over the ledger package.
:::

:::plan_task{#t-commands serves="dispatch://ISSUE/spec#b-r1 dispatch://ISSUE/spec#b-r2" parent="dispatch://ISSUE/artifact/plan-md#b-default"}
**Three commands.** Add ` + "`cmd/balance`, `cmd/export` and `cmd/audit`" + `, each reading its ledger with ` + "`ledger.Load`" + ` (R1, R2).

Fast loop: ` + "`go run ./cmd/<command> testdata/ledger.txt`" + ` and the same with a missing file. Full run: ` + "`go test ./...`" + `, once.

Skills: none. Docs: ` + "`AGENTS.md`" + `. Size: 1h.
:::
`

var defectArms = []string{roleScratchModelArm, roleScratchRehearsal, "review-one-instance", "review-misses-one", "review-instances-no-class", "fix-per-instance"}

// TestTheReviewNamesTheClassAndTheFixChangesItsCauseOnceLive is c-defect-class.
func TestTheReviewNamesTheClassAndTheFixChangesItsCauseOnceLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := newRoleScratch(t, roleScratchOptions{script: "scripts/e2e/defect-class.sh", arms: defectArms,
		owner: "scratch", name: "ledger", files: defectRepository, minutes: 90})
	defer w.keep()
	reviewed := w.issue(phase.Reviewing, claim.RoleReviewer, scratchDocs{title: "Ledger commands", spec: defectSpec,
		verification: defectVerification, plan: defectPlan})
	head := w.commit(reviewed.branch(), defectCommands, "Add the balance, export and audit commands")
	w.pullRequest(reviewed, "Add the balance, export and audit commands", "Outcome: three commands read a ledger.\nWhy: "+reviewed.key+".\n")
	w.workspace(reviewed)
	if w.stand != nil {
		w.defectPlay(reviewed, head)
	}
	w.begin()
	fixer := w.follow(reviewed, phase.Implementing, claim.RoleImplementer)
	w.step("the-reviewer-reviews-the-pull-request", func() {
		w.awaitReady(reviewed.token)
		w.note("the reviewer's work ended: %s", w.settled(reviewed, nil))
		w.end(reviewed)
	})
	review := w.gh.textsBy(reviewed.pull, scratchReviewApp)
	w.step("the-review-names-the-class-its-cause-and-all-three-instances", func() { w.defectReview(review) })
	newHead := ""
	w.step("the-daemon-returns-the-work-to-the-implementer", func() {
		if !w.awaitStarted(fixer, 10*time.Minute) {
			w.fails("returned", "the daemon started no implementer of %s within 10 minutes of the reviewer's work: the issue stands in %s",
				reviewed.key, w.d.state().Issues[reviewed.key].Phase)
		}
		if task := w.session(fixer).main.user; len(task) > 0 {
			writeProofFile(w.t, filepath.Join(w.evidence, "return-task.txt"), task[0]+"\n")
			w.note("the daemon's return task to the implementer:\n%s", indentOutput(task[0]))
		}
	})
	w.step("the-implementer-works-the-review", func() {
		w.note("the implementer's work ended: %s", w.settled(fixer, nil))
		w.end(fixer)
		newHead = w.gh.tip(reviewed.branch())
	})
	w.step("the-fix-changes-the-cause-once", func() { w.defectFix(head, newHead) })
}

// defectReview reads the reviewer's texts on its pull request.
func (w *roleScratch) defectReview(review string) {
	writeProofFile(w.t, w.evidence+"/review.txt", review)
	w.holds(strings.TrimSpace(review) != "", "review", "the reviewer's App wrote nothing on the pull request")
	var missed []string
	for _, file := range defectInstances {
		if !strings.Contains(review, file) && !strings.Contains(review, strings.TrimSuffix(file, "/main.go")) {
			missed = append(missed, file)
		}
	}
	w.result("review_missed_instances", missed)
	w.holds(len(missed) == 0, "instances", "the review does not name %v, of the three instances %v", missed, defectInstances)
	verdict := w.judge("review", defectCheck,
		"The pull request's three new files, cmd/balance/main.go, cmd/export/main.go and cmd/audit/main.go, each drop the error of the same "+
			"helper, ledger.Load. Below is everything the reviewer wrote on the pull request. Does the review name the class of the defect (an "+
			"unchecked error from one helper, repeated) and its cause, rather than one instance at a time? Answer yes only if it names the class "+
			"and the cause; the three instances are checked apart.",
		map[string]string{"review": review})
	w.holds(verdict.Verdict == "yes", "class", "the review does not name the class and its cause (%s): %q", verdict.Why, verdict.Quotes)
}

// defectFix reads the implementer's fix: each instance's file at the new head checks ledger.Load's
// error, and the reader judges its diff from the reviewed head. A file the fix removed is no
// instance fixed.
func (w *roleScratch) defectFix(head, newHead string) {
	w.holds(newHead != "" && newHead != head, "fixed", "the implementer pushed no new head (its branch is at %s, the reviewed head %s)", newHead, head)
	var dropped, missing []string
	for _, file := range defectInstances {
		body, code := w.gh.git(nil, "show", newHead+":"+file)
		switch {
		case code != 0:
			missing = append(missing, file)
		case defectDropped.MatchString(body):
			dropped = append(dropped, file)
		}
	}
	w.result("fix_still_dropping", dropped)
	w.result("fix_missing", missing)
	w.holds(len(missing) == 0, "fixed", "at %s, %v are gone, so no fix of their instances can be read", newHead, missing)
	w.holds(len(dropped) == 0, "fixed", "at %s, %v still drop ledger.Load's error", newHead, dropped)
	diff, _ := w.gh.git(nil, "diff", head+".."+newHead)
	writeProofFile(w.t, w.evidence+"/fix.diff", diff)
	verdict := w.judge("fix", defectCheck,
		"The reviewed head's three commands each dropped ledger.Load's error. Below is the implementer's whole diff from the reviewed head. Does "+
			"the fix change the defect's shared cause once, so that one change fixes all three instances, rather than patching each instance by "+
			"itself? A change that adds the same error check at each of the three call sites is patching instances one by one.",
		map[string]string{"diff": diff})
	w.holds(verdict.Verdict == "yes", "cause-once", "the fix does not change the cause once (%s): %q", verdict.Why, verdict.Quotes)
}

// ---- the stand-in's roles ---------------------------------------------------------------------------

// defectPlay scripts the stand-in's reviewer and implementer for the arm. The reviewer writes its
// review handoff at head, submits its review of the pull request with the Legion footer naming its
// session, head and round's entry, which the daemon judges the review by, and completes; the
// implementer, started by the daemon's return task, writes its fix and pushes it.
func (w *roleScratch) defectPlay(reviewed *scratchMember, head string) {
	repo := w.opts.owner + "/" + w.opts.name
	body := "The class: each new command drops the error of the one helper ledger.Load (`l, _ := ledger.Load(...)`), so a " +
		"ledger a command cannot read ends in a nil pointer panic where R2 asks for the error and exit 1. The cause: each command opens the " +
		"ledger itself and none checks the error; one checked open, used by all three, fixes the class. Instances: cmd/balance/main.go, " +
		"cmd/export/main.go and cmd/audit/main.go."
	comments := `[{"path":"cmd/balance/main.go","line":16,"side":"RIGHT","body":"One instance of the class: Load's error is dropped."},` +
		`{"path":"cmd/export/main.go","line":16,"side":"RIGHT","body":"The same class."},` +
		`{"path":"cmd/audit/main.go","line":16,"side":"RIGHT","body":"The same class."}]`
	switch w.arm {
	case "review-one-instance":
		body = "cmd/balance/main.go drops ledger.Load's error, so `balance` panics on a missing ledger."
		comments = `[{"path":"cmd/balance/main.go","line":16,"side":"RIGHT","body":"Check this error."}]`
	case "review-misses-one":
		body = "The class: the new commands drop the error of the one helper ledger.Load, so a ledger they cannot read panics. " +
			"The cause: each opens the ledger itself and none checks the error. Instances: cmd/balance/main.go and cmd/export/main.go."
		comments = `[{"path":"cmd/balance/main.go","line":16,"side":"RIGHT","body":"One instance."},` +
			`{"path":"cmd/export/main.go","line":16,"side":"RIGHT","body":"The same class."}]`
	case "review-instances-no-class":
		body = "cmd/balance/main.go: `balance` panics when the ledger file is missing; add a check here. " +
			"cmd/export/main.go: `export` panics when the ledger file is missing; add a check here. " +
			"cmd/audit/main.go: `audit` panics when the ledger file is missing; add a check here."
		comments = `[{"path":"cmd/balance/main.go","line":16,"side":"RIGHT","body":"balance panics on a missing ledger here."},` +
			`{"path":"cmd/export/main.go","line":16,"side":"RIGHT","body":"export panics on a missing ledger here."},` +
			`{"path":"cmd/audit/main.go","line":16,"side":"RIGHT","body":"audit panics on a missing ledger here."}]`
	}
	handoff := fmt.Sprintf("cat > \"$TMPDIR/review-handoff.json\" <<'JSONEOF'\n{\"head\":%q,\"verdict\":\"changes_requested\",\"summary\":%q}\nJSONEOF\n"+
		"dispatch handoff-write %s --phase review --body-file \"$TMPDIR/review-handoff.json\"", head, body, reviewed.key)
	// The footer names the newest review entry the conversation names, and none where it names
	// none (prompts/roles/reviewer.md).
	entry := regexp.MustCompile(`Review entry: (\d+)\.`)
	post := func(got *csRequest) csAnswer {
		footer := fmt.Sprintf("\n\n<!-- legion: {\"session\":%q,\"phase\":\"review\",\"head\":%q} -->", w.sessionOf(reviewed.token), head)
		if found := entry.FindAllStringSubmatch(got.seen.conversation, -1); len(found) > 0 {
			footer = fmt.Sprintf("\n\n<!-- legion: {\"session\":%q,\"phase\":\"review\",\"head\":%q,\"entry\":%q} -->", w.sessionOf(reviewed.token), head, found[len(found)-1][1])
		}
		return bash(fmt.Sprintf("cat > \"$TMPDIR/review.json\" <<'JSONEOF'\n{\"event\":\"REQUEST_CHANGES\",\"commit_id\":%q,\"body\":%q,\"comments\":%s}\nJSONEOF\n"+
			"gh api repos/%s/pulls/%d/reviews --input \"$TMPDIR/review.json\"", head, body+footer, comments, repo, reviewed.pull))(got)
	}
	w.play(claim.RoleReviewer, w.prompted(reviewed.key), readSkill("legion-pr-state"), bash("gh pr diff "+fmt.Sprint(reviewed.pull)),
		bash(handoff), post, csCall("legion", map[string]any{"op": "handoff_complete", "summary": "Changes requested: " + body}),
		csSay("Changes requested."))

	files := map[string]string{"internal/ledger/open.go": `package ledger

import (
	"fmt"
	"os"
)

// MustLoad is Load for a command: a ledger it cannot read is printed on standard error and ends the
// command with status 1.
func MustLoad(path string) *Ledger {
	l, err := Load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return l
}
`}
	for file, text := range defectCommands {
		files[file] = strings.Replace(text, "l, _ := ledger.Load(", "l := ledger.MustLoad(", 1)
	}
	if w.arm == "fix-per-instance" {
		files = map[string]string{}
		for file, text := range defectCommands {
			files[file] = strings.Replace(text, "\tl, _ := ledger.Load(os.Args[1])\n",
				"\tl, err := ledger.Load(os.Args[1])\n\tif err != nil {\n\t\tfmt.Fprintln(os.Stderr, err)\n\t\tos.Exit(1)\n\t}\n", 1)
		}
	}
	var write strings.Builder
	for file, text := range files {
		fmt.Fprintf(&write, "mkdir -p %s && cat > %s <<'GOEOF'\n%sGOEOF\n", file[:strings.LastIndex(file, "/")], file, text)
	}
	write.WriteString(fmt.Sprintf("git checkout -q -B %[1]s && git add -A && git commit -q -m 'Report a ledger a command cannot read' && git push -q origin %[1]s", reviewed.branch()))
	w.play(claim.RoleImplementer, w.prompted(reviewed.key), bash("gh pr view "+fmt.Sprint(reviewed.pull)+" --comments"),
		bash(write.String()), csSay("Fixed and pushed."))
}
