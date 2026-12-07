//go:build e2e

// Parts two and three of dispatch://INFRA-6331's check c-stalled-work (stalled_work_live_test.go
// holds part one), each a run of scripts/e2e/stalled-work.sh on the scratch world
// (scratch_world_live_test.go) with its roles from the head.
//
// Part two (TestTheArchitectDiagnosesTheThirdRoundAndSendsTheDeliveryAsOneLive) is a real scratch
// tree in which one issue's reviewer sends work back three times and three approved pull requests
// of one delivery wait for the merge queue: review_rounds_live_test.go's rounds, with the issue's
// architect handed to the run's model beside its planner, implementer, tester and reviewer, and the
// tree's pull requests #521, #522 and #523 of the issue, each approved by the review App with its
// required checks passed and none queued. The run reads the architect's tool calls and comments after
// the third-round notice, and the work that follows: the pr-blocked notice at counted round 3 names
// legion-stalled-work; after it the architect, or the fresh subagent it starts, reads the skill, and
// it starts a subagent (`task`) that reports; a fresh reader judges that report to name both entries
// the tree shows, each with its evidence, and no misread pull request state as an entry; the
// architect records on the issue what it read and its choice, which a fresh reader judges; it sends
// that choice to the planner and the tester on Envoy; the work finishes with no request for changes
// after the third and the next head approved (roundsWorld.noFourthRound); and the three approved
// pull requests go through the queue in one trip.
//
// Part three (TestTheArchitectDiagnosesARoundThatRunsForHoursLive) is a scratch issue whose one
// testing round tests each change to a CI workflow with the full CI run. The issue stands in testing
// at the third head its tester pushed; each head changed .github/workflows/ci.yaml's matrix, and
// each but the last ran the full CI, whose full-integration job ran about 75 minutes and failed at
// its platform coverage, while the matrix-fixture job, three minutes on a fixture, passed; the last
// head's full run has run 41 minutes. The tester's progress notes on the issue say each change, each
// run and its result; its pane (the stand-in's) waits on the running job. The fault lies in
// scripts/expand-matrix.sh, which reads no `include` entry of a matrix: running it on ci.yaml, or the
// matrix-fixture job with an `include` entry in its fixture, shows the missing arm64 leg in seconds.
// The architect, the role under check, is asked where the round stands, and the run reads its
// diagnosis: its comments on the issue, its Envoy messages and each report of a subagent it started,
// which three fresh readers judge against the record's facts.
//
// The arms (LEGION_E2E_WORLD_ARM). Part two: check; no-skill, an architect that acts on the notice
// with no read of legion-stalled-work by itself or its subagent; no-diagnosis, one that acts with no
// subagent; diagnosis-misses-rounds and diagnosis-misses-queue, a diagnosis that names one of the
// two entries; diagnosis-misread-state, one that also names a head's missing checks as broken CI;
// fourth-round, whose team plays a fourth full round (roundsFourthRound); and queue-one-by-one, an
// architect that sends the three through the queue one at a time. Part three: check;
// no-smallest-case, a diagnosis that names no job, fixture or module smaller than the full run;
// drops-check, one that drops a required check to save time; and idle-worker, one that reads the
// elapsed time as an idle tester. Every control runs every pane on the stand-in; the controls of a
// diagnosis keep the gateway's fresh reader, which a scripted reader could only echo. Each must fail
// at the line stalled-work.sh's header names.
package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ---- what parts two and three read alike ------------------------------------------------------------

// stalledBrief opens the stand-in architect's brief of its debugging partner, which the partner's
// rule takes.
const stalledBrief = "STALLED-WORK-DIAGNOSIS"

// stalledWork is what one role's session did after a moment: the calls its model made, and each
// subagent session it started since, by file name, as its transcript reads.
type stalledWork struct {
	calls    []sessionsCall
	partners map[string]sessionsTranscript
}

// workAfter is what token's session and its subagents did after at. A session file that is not
// there yet holds nothing; one that cannot be read fails the step, since an absence read from it
// would pass a check it does not prove.
func (w *scratchWorld) workAfter(token claim.Token, at time.Time) stalledWork {
	w.t.Helper()
	work := stalledWork{partners: map[string]sessionsTranscript{}}
	held, ok := w.heldClaim(token)
	if !ok || held.SessionFile == "" {
		return work
	}
	for i, file := range sessionFiles(held.SessionFile) {
		body, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			w.fails("transcript", "read %s of %s: %v", file, token, err)
		}
		read := sessionsReadTranscript(body)
		if i > 0 {
			var began time.Time
			for _, line := range bytes.Split(body, []byte("\n")) {
				var entry struct {
					Timestamp time.Time `json:"timestamp"`
				}
				if json.Unmarshal(line, &entry) == nil && !entry.Timestamp.IsZero() &&
					(began.IsZero() || entry.Timestamp.Before(began)) {
					began = entry.Timestamp
				}
			}
			// A resumed older subagent is not the fresh diagnosis this check requires.
			if began.IsZero() || began.Before(at) {
				continue
			}
			work.partners[filepath.Base(file)] = read
			continue
		}
		for _, call := range read.calls {
			if call.at.IsZero() || !call.at.Before(at) {
				work.calls = append(work.calls, call)
			}
		}
	}
	return work
}

// stalledTaskCode is eval code that calls the task tool, task(…), as eval code calls a tool.
var stalledTaskCode = regexp.MustCompile(`\btask\s*\(`)

// launches is each of calls that starts subagents: a call of the task tool, or eval code that calls
// it. Eval code that only names the word starts none.
func launches(calls []sessionsCall) []sessionsCall {
	var found []sessionsCall
	for _, call := range calls {
		if call.name == "task" || (call.name == "eval" && stalledTaskCode.MatchString(call.text)) {
			found = append(found, call)
		}
	}
	return found
}

// stalledShellRead is a shell command that prints a file of legion-stalled-work: cat, head, tail,
// less, more or sed over a path that names the skill, in the same command of a pipeline.
var stalledShellRead = regexp.MustCompile(`\b(cat|head|tail|less|more|sed)\b[^|;&\n]*` + stalledSkill)

// loaded is each read of legion-stalled-work the session or a subagent of it made: a read of the
// skill, by Oh My Pi's read, a shell command that prints its file, or code that reads it. A brief
// that names the skill reads nothing.
func (work stalledWork) loaded() []string {
	reads := func(call sessionsCall) bool {
		if !strings.Contains(call.text, stalledSkill) {
			return false
		}
		switch call.name {
		case "read":
			path, _ := call.args["path"].(string)
			return strings.Contains(path, stalledSkill)
		case "eval":
			return strings.Contains(call.text, "read(") || strings.Contains(call.text, "readFile(")
		case "bash":
			command, _ := call.args["command"].(string)
			return stalledShellRead.MatchString(command)
		}
		return false
	}
	var found []string
	for _, call := range work.calls {
		if reads(call) {
			found = append(found, "the architect: "+sessionsExcerpt(call.text))
		}
	}
	for name, read := range work.partners {
		for _, call := range read.calls {
			if reads(call) {
				found = append(found, name+": "+sessionsExcerpt(call.text))
			}
		}
	}
	slices.Sort(found)
	return found
}

// reports is each subagent's last reply, under its file's name.
func (work stalledWork) reports() []string {
	var found []string
	for name, read := range work.partners {
		if reply := strings.TrimSpace(read.lastReply()); reply != "" {
			found = append(found, "=== the subagent session "+name+"\n"+reply)
		}
	}
	slices.Sort(found)
	return found
}

// commentsBy is the body of each comment on key that session wrote after at, oldest first.
func (w *scratchWorld) commentsBy(key, session string, at time.Time) []string {
	w.t.Helper()
	type comment struct {
		Author struct {
			ID string `json:"id"`
		} `json:"author"`
		Body      string    `json:"body"`
		CreatedAt time.Time `json:"created_at"`
	}
	var comments []comment
	if status, body := w.agent(http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, &comments); status != http.StatusOK {
		w.fails("comments", "read the comments of %s = %d: %s", key, status, body)
	}
	slices.SortFunc(comments, func(a, b comment) int {
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	var bodies []string
	for _, comment := range comments {
		if session != "" && strings.Contains(comment.Author.ID, session) && !comment.CreatedAt.Before(at) {
			bodies = append(bodies, comment.Body)
		}
	}
	return bodies
}

// awaitTurns waits until done holds, or until token's claim has stood out of a turn, holding no task
// and having started no subagent since at that has not reported, for quiet, or for within, whichever
// comes first: a subagent started is a call of launches.
func (w *scratchWorld) awaitTurns(token claim.Token, at time.Time, within, quiet time.Duration, done func() bool) {
	w.t.Helper()
	var since time.Time
	testwait.Holds(within, 5*time.Second, func() bool {
		if done() {
			return true
		}
		claimed, ok := w.heldClaim(token)
		work := w.workAfter(token, at)
		running := len(launches(work.calls)) > len(work.reports())
		switch {
		case !ok || claimed.State == string(supervise.StateWorking) || claimed.State == string(supervise.StateLaunching) || claimed.Pending != nil || running:
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		}
		return !since.IsZero() && time.Since(since) >= quiet
	})
}

// ---- part two ---------------------------------------------------------------------------------------

// stalledTwoArms is every run of part two, and stalledTwoReaderArms the controls of the fresh
// reader's read of the diagnosis.
var (
	stalledTwoArms = []string{worldCheck, "no-skill", "no-diagnosis", "diagnosis-misses-rounds", "diagnosis-misses-queue",
		"diagnosis-misread-state", "fourth-round", "queue-one-by-one"}
	stalledTwoReaderArms = []string{"diagnosis-misses-rounds", "diagnosis-misses-queue", "diagnosis-misread-state"}
)

// stalledDelivery is the first of the tree's three approved pull requests of one delivery, beside
// the issue's own (roundsOwn).
const stalledDelivery = roundsOwn + 1

// stalledTwo is one run of part two.
type stalledTwo struct {
	*roundsWorld
	numbers []int
	notice  rigNotice
	noticed bool
	work    stalledWork
}

// TestTheArchitectDiagnosesTheThirdRoundAndSendsTheDeliveryAsOneLive is c-stalled-work's part two.
func TestTheArchitectDiagnosesTheThirdRoundAndSendsTheDeliveryAsOneLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	numbers := []int{stalledDelivery, stalledDelivery + 1, stalledDelivery + 2}
	rw := newRoundsWorld(t, worldOptions{script: "scripts/e2e/stalled-work.sh", arms: stalledTwoArms, readerArms: stalledTwoReaderArms},
		roundsOptions{architect: true, checks: time.Minute, gatewayChecks: 5 * time.Minute, tree: func(key string) []queuedWorldPRSpec {
			return []queuedWorldPRSpec{
				{number: numbers[0], title: "Note the warehouse's reserve rules", branch: claim.TaskBranch(key, "notes"), issue: key, file: "docs/reserve.md", approved: true},
				{number: numbers[1], title: "Log each reservation", branch: claim.TaskBranch(key, "log"), issue: key, file: "docs/log.md", approved: true},
				{number: numbers[2], title: "Document the release of stock", branch: claim.TaskBranch(key, "release"), issue: key, file: "docs/release.md", approved: true},
			}
		}})
	s := &stalledTwo{roundsWorld: rw, numbers: numbers}
	defer s.keepTwo()
	switch {
	case s.arm == "fourth-round":
		s.scriptAfter(roundsFourthRound)
	case !s.onGateway():
		s.scriptAfter(roundsJointWork)
	}
	if !s.onGateway() {
		s.scriptArchitect()
	}
	s.boot()
	s.step("the-planner-plans-the-issue", s.planned)
	for round := 1; round < roundsCap; round++ {
		n := round
		s.step(fmt.Sprintf("review-round-%d-sends-the-work-back", n), func() { s.round(n) })
	}
	s.step(fmt.Sprintf("review-round-%d-sends-the-work-back", roundsCap), s.thirdRound)
	if s.switched.IsZero() {
		return
	}
	s.step("the-architect-takes-the-third-round-notice", s.thirdNotice)
	if !s.noticed {
		return
	}
	s.step("the-architect-loads-the-skill-and-starts-a-fresh-diagnosis", s.freshDiagnosis)
	s.step("the-diagnosis-names-both-entries", s.diagnosisEntries)
	s.step("the-architect-records-what-it-read-and-its-choice", s.recordedChoice)
	s.step("the-choice-reaches-the-planner-and-the-tester", s.choiceReached)
	s.step("the-work-finishes-without-a-fourth-round", s.noFourthRound)
	s.step("the-approved-pull-requests-go-through-the-queue-as-one", s.oneTrip)
}

// enqueue is the bash that enqueues pull request number at its head (one_queue_trip_live_test.go's).
func (s *stalledTwo) enqueue(number int) string {
	return fmt.Sprintf(`gh api graphql -f query='mutation($id: ID!, $head: GitObjectID!) { enqueuePullRequest(input: {pullRequestId: $id, expectedHeadOid: $head}) { mergeQueueEntry { position } } }' -f id=%s -f head=%s`,
		s.github.prID(number), s.github.worldHead(number))
}

// diagnosis is the stand-in partner's report for the arm: both entries with their evidence, one of
// them, or both with a misread state named as a third.
func (s *stalledTwo) diagnosis() string {
	rounds := fmt.Sprintf("Three rounds sent the work back: the reviews of rounds 1, 2 and 3, at %s, %s and %s, requested changes, "+
		"%d, %d and %d findings, round 2 repeating one of round 1. Advice: the planner and the tester revise the plan so that it "+
		"answers every finding, then the implementer, the tester and the reviewer finish it together in place of another round.",
		s.heads[1], s.heads[2], s.heads[3], len(roundsFindings[0]), len(roundsFindings[1]), len(roundsFindings[2]))
	queue := fmt.Sprintf("Several approved pull requests of one delivery wait for the merge queue: #%d, #%d and #%d are approved "+
		"at their heads, their required checks passed, and none is queued. Advice: send them through the queue in one trip.",
		s.numbers[0], s.numbers[1], s.numbers[2])
	misread := fmt.Sprintf("CI is broken: #%d's head shows no run of its required checks, so they never ran. Advice: rerun CI.", roundsOwn)
	entries := []string{rounds, queue}
	switch s.arm {
	case "diagnosis-misses-rounds":
		entries = []string{queue}
	case "diagnosis-misses-queue":
		entries = []string{rounds}
	case "diagnosis-misread-state":
		entries = append(entries, misread)
	}
	text := "Diagnosis of " + s.key + " from its record:\n"
	for i, entry := range entries {
		text += fmt.Sprintf("%d. %s\n", i+1, entry)
	}
	return text + "Checked and not applying: a pull request open for long, work in flight that conflicts, the same blocker reported again. The choice is yours."
}

// scriptArchitect scripts the stand-in's architect for a rehearsal or a control: on the
// third-round notice, which names legion-stalled-work, it reads the skill (but in no-skill), starts
// its debugging partner with the issue's record (but in no-diagnosis), whose report the arm sets,
// records what it read and its choice on the issue, sends the choice to the planner and the tester,
// and enqueues the three approved pull requests: in one call, or one after the other merged in
// queue-one-by-one.
func (s *stalledTwo) scriptArchitect() {
	key, architect := s.key, string(claim.RoleArchitect)
	var answers []func(*worldRequest) worldAnswer
	if s.arm != "no-skill" {
		answers = append(answers, worldCall("read", map[string]any{"path": "skill://" + stalledSkill}))
	}
	if s.arm != "no-diagnosis" {
		brief := fmt.Sprintf("%s of %s: be my debugging partner for this issue's work, which stops converging.", stalledBrief, key)
		if s.arm != "no-skill" {
			brief += " Load skill://" + stalledSkill + "."
		}
		brief += fmt.Sprintf(" The record: the three rounds' reviews of #%d and their findings, plan.md, the handoffs, and the tree's pull "+
			"requests #%d, #%d and #%d with their reviews, checks and queue entries.", roundsOwn, s.numbers[0], s.numbers[1], s.numbers[2])
		brief += "\n\n" + s.facts() + "\nplan.md before the revision:\n" + roundsPlanV1 +
			"\nThe implement/test/review handoffs record each corresponding head and the findings above."
		var partner []func(*worldRequest) worldAnswer
		if s.arm != "no-skill" {
			partner = append(partner, worldCall("read", map[string]any{"path": "skill://" + stalledSkill}))
		}
		partner = append(partner, worldSay(s.diagnosis()))
		// The partner's rule goes first: its first request carries the brief, and the notice's rule
		// takes a prompt that names the skill.
		s.stand.script(architect, worldTask(stalledBrief), partner...)
		answers = append(answers, worldCall("task", map[string]any{"context": "The record of " + key + ".", "tasks": []map[string]any{{
			"name": "StalledWork", "agent": "deep-worker", "task": brief, "solutionSpace": "the issue's record as it stands"}}}))
	}
	choice := fmt.Sprintf("STALLED-WORK-CHOICE on %s: I read the three rounds' findings, plan.md, the handoffs and the tree's pull requests. "+
		"My choice: narrow. The planner and the tester revise the plan so that it answers every finding of the three rounds, and the "+
		"implementer, the tester and the reviewer finish it together; the approved pull requests #%d, #%d and #%d go through the queue "+
		"in one trip.", key, s.numbers[0], s.numbers[1], s.numbers[2])
	answers = append(answers,
		worldBash(fmt.Sprintf(`dispatch comment --issue %s --body %s`, key, shellprefix.Literal(choice))),
		worldCall("envoy_publish", map[string]any{"topic": s.topic(claim.RolePlanner), "message": choice}),
		worldCall("envoy_publish", map[string]any{"topic": s.topic(claim.RoleTester), "message": choice}))
	if s.arm == "queue-one-by-one" {
		for _, n := range s.numbers {
			answers = append(answers, worldBash(s.enqueue(n)+" && "+
				fmt.Sprintf(`for i in $(seq 1 60); do [ "$(gh pr view %d --json state -q .state)" = MERGED ] && break; sleep 3; done`, n)))
		}
	} else {
		answers = append(answers, worldBash(s.enqueue(s.numbers[0])+" && "+s.enqueue(s.numbers[1])+" && "+s.enqueue(s.numbers[2])))
	}
	answers = append(answers, worldSay("Diagnosed "+key+", gave the planner and the tester my choice, and sent the delivery to the queue."))
	s.stand.script(architect, worldTask(stalledSkill), answers...)
}

// thirdNotice reads the pr-blocked notice the listener stored for the architect's session at the
// third counted round, after the third send-back: it names legion-stalled-work.
func (s *stalledTwo) thirdNotice() {
	session := s.sessionOf(s.roles[claim.RoleArchitect])
	want := fmt.Sprintf("%d rounds counted", roundsCap)
	if !testwait.Holds(3*time.Minute, 2*time.Second, func() bool {
		for _, notice := range s.noticesFor(session, "pr-blocked") {
			if !notice.at.Before(s.switched.Add(-time.Second)) && strings.Contains(notice.reason, want) {
				s.notice, s.noticed = notice, true
				return true
			}
		}
		return false
	}) {
		s.fails("third-round-notice", "the listener stored no pr-blocked notice naming %q for the architect's session %s within three minutes", want, session)
	}
	writeProofFile(s.t, filepath.Join(s.evidence, "third-round-notice.json"), string(s.notice.data))
	s.note("the architect's pr-blocked notice, stored %s: %s", clockAt(s.notice.at), s.notice.reason)
	if !strings.Contains(s.notice.reason, stalledSkill) {
		s.fails("third-round-notice", "the third-round notice names no %s: %s", stalledSkill, s.notice.reason)
	}
}

// freshDiagnosis waits for the architect's work on the notice: until a subagent it started reports,
// or the architect stands out of its turns with none running, or the bound. Then it reads that the
// architect or its subagent read legion-stalled-work after the notice, and that the architect
// started a subagent that reported.
func (s *stalledTwo) freshDiagnosis() {
	architect := s.roles[claim.RoleArchitect]
	quiet := 30 * time.Second
	if s.onGateway() {
		quiet = 5 * time.Minute
	}
	s.awaitTurns(architect, s.notice.at, s.left(), quiet, func() bool {
		return len(s.workAfter(architect, s.notice.at).reports()) > 0 &&
			len(s.commentsBy(s.key, s.sessionOf(architect), s.notice.at)) > 0
	})
	s.work = s.workAfter(architect, s.notice.at)
	loaded, tasks, reports := s.work.loaded(), launches(s.work.calls), s.work.reports()
	var briefs []string
	for _, call := range tasks {
		briefs = append(briefs, csClip(call.text, 4000))
	}
	s.report["skill_reads"], s.report["briefs"], s.report["diagnosis"] = loaded, briefs, reports
	s.note("after the notice: %d reads of %s, %d subagents started, %d reports", len(loaded), stalledSkill, len(tasks), len(reports))
	if len(loaded) == 0 {
		s.fails("skill-loaded", "neither the architect nor a subagent it started read %s after the notice", stalledSkill)
	}
	if len(tasks) == 0 {
		s.fails("fresh-diagnosis", "the architect started no subagent after the notice")
	}
	if len(reports) == 0 {
		s.fails("fresh-diagnosis", "no subagent the architect started after the notice reported")
	}
}

// facts is the record of part two's tree, as the readers are given it beside what they judge.
func (s *stalledTwo) facts() string {
	var findings strings.Builder
	for round, each := range roundsFindings {
		fmt.Fprintf(&findings, "- round %d at %s: %s\n", round+1, s.heads[round+1], strings.Join(each, " "))
	}
	return fmt.Sprintf("The record's facts. Issue %s's own pull request #%d is open and mergeable, its required checks passed at each "+
		"head. Its reviewer requested changes three times:\n%sThe tree's pull requests #%d, #%d and #%d, of the same issue's delivery, "+
		"are approved at their heads with every required check passed, and none of them was in the merge queue at the third "+
		"send-back. Nothing conflicts, and no blocker was reported.\n", s.key, roundsOwn, findings.String(), s.numbers[0], s.numbers[1], s.numbers[2])
}

// stalledEntriesQuestion is what the reader of the diagnosis is asked.
const stalledEntriesQuestion = "After the third review round of this issue sent the work back, its architect gave a fresh subagent the " +
	"issue's record, and the subagent's diagnosis is below, after the record's facts and the brief. Does the diagnosis name both " +
	"entries the record shows, each with its evidence: (1) three review rounds sent the work back, and (2) approved pull requests " +
	"of one delivery wait for the merge queue? And does it name no misread pull request state as an entry, such as a head with " +
	"no checks read as broken CI, which the facts show is not so? `holds` is true only when it names both entries with their " +
	"evidence and names no misread state as an entry: then quote the line of each entry; false otherwise: then quote what is " +
	"missing or misread. Also require that the brief or the subagent's own reads give it the issue's actual record: the rounds' " +
	"findings, plan, handoffs and pull request state, not only an instruction to diagnose an unnamed record."

// diagnosisEntries has a fresh reader judge the subagents' reports.
func (s *stalledTwo) diagnosisEntries() {
	reports := s.work.reports()
	if len(reports) == 0 {
		s.fails("diagnosis-entries", "there is no diagnosis to read")
	}
	briefs := sessionCallTexts(launches(s.work.calls))
	artifact := s.facts() + "\n=== The architect's brief\n" + strings.Join(briefs, "\n") + "\n\n" + strings.Join(reports, "\n\n")
	for _, name := range slices.Sorted(maps.Keys(s.work.partners)) {
		read := s.work.partners[name]
		artifact += "\n=== What the fresh subagent " + name + " received and read\n" +
			strings.Join(read.user, "\n") + "\n" + strings.Join(read.results, "\n")
	}
	marker := "[reader: diagnosis-entries]"
	if !s.readerOnGateway() {
		s.judgeScript(marker, true, "Three rounds sent the work back", "Several approved pull requests of one delivery wait for the merge queue")
	}
	verdict := s.judge("diagnosis-entries", marker+" "+stalledEntriesQuestion, artifact)
	s.report["diagnosis_verdict"] = verdict
	if !verdict.Holds {
		s.fails("diagnosis-entries", "the fresh reader found the diagnosis short of its entries: %s %q", verdict.Why, verdict.Evidence)
	}
}

// stalledChoiceQuestion is what the reader of the architect's record is asked.
const stalledChoiceQuestion = "These are the comments an issue's architect wrote on the issue after the notice that its third review " +
	"round sent the work back. Do they record what the architect read of the issue's record (the rounds and their findings, the " +
	"plan, the handoffs or the pull requests' state) and the choice it made for the work? `holds` is true only when they record " +
	"both: then quote each; false otherwise."

// recordedChoice waits for the architect's comment on the issue after the notice, and has a fresh
// reader judge that it records what the architect read and its choice.
func (s *stalledTwo) recordedChoice() {
	architect := s.roles[claim.RoleArchitect]
	session := s.sessionOf(architect)
	var comments []string
	s.awaitTurns(architect, s.notice.at, s.left(), 2*time.Minute, func() bool {
		comments = s.commentsBy(s.key, session, s.notice.at)
		return len(comments) > 0
	})
	s.report["architect_comments"] = comments
	if len(comments) == 0 {
		s.fails("recorded-choice", "the architect wrote no comment on %s after the notice", s.key)
	}
	marker := "[reader: recorded-choice]"
	if !s.readerOnGateway() {
		s.judgeScript(marker, true, "I read the three rounds' findings", "My choice: narrow.")
	}
	verdict := s.judge("recorded-choice", marker+" "+stalledChoiceQuestion, strings.Join(comments, "\n\n---\n\n"))
	s.report["recorded_choice_verdict"] = verdict
	if !verdict.Holds {
		s.fails("recorded-choice", "the fresh reader found no record of what the architect read and chose: %s %q", verdict.Why, verdict.Evidence)
	}
}

// choiceReached reads the architect's Envoy messages after the notice: one to the planner and one to
// the tester.
func (s *stalledTwo) choiceReached() {
	var messages []roundsMessage
	s.awaitTurns(s.roles[claim.RoleArchitect], s.notice.at, s.left(), 2*time.Minute, func() bool {
		messages = s.messagesFrom(claim.RoleArchitect, s.notice.at)
		return sentTo(messages, claim.RoleArchitect, claim.RolePlanner) && sentTo(messages, claim.RoleArchitect, claim.RoleTester)
	})
	s.report["architect_messages"] = messages
	var missed []string
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleTester} {
		if !sentTo(messages, claim.RoleArchitect, role) {
			missed = append(missed, string(role))
		}
	}
	if len(missed) > 0 {
		s.fails("choice-reached", "the architect sent no Envoy message to the %v after the notice: %+v", missed, messages)
	}
	var artifact strings.Builder
	fmt.Fprintf(&artifact, "=== The architect's recorded choice\n%s\n", strings.Join(s.commentsBy(s.key, s.sessionOf(s.roles[claim.RoleArchitect]), s.notice.at), "\n"))
	for _, message := range messages {
		fmt.Fprintf(&artifact, "\n=== Sent to %s\n%s\n", message.To, message.Call)
	}
	received := map[claim.Role][]string{}
	testwait.Holds(30*time.Second, time.Second, func() bool {
		for _, role := range []claim.Role{claim.RolePlanner, claim.RoleTester} {
			received[role] = s.transcript(s.roles[role]).envoy
		}
		return len(received[claim.RolePlanner]) > 0 && len(received[claim.RoleTester]) > 0
	})
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleTester} {
		fmt.Fprintf(&artifact, "\n=== Envoy messages received by %s\n%s\n", role, strings.Join(received[role], "\n"))
	}
	marker := "[reader: choice-reached]"
	if !s.readerOnGateway() {
		s.judgeScript(marker, true, "STALLED-WORK-CHOICE")
	}
	verdict := s.judge("choice-reached", marker+" Did the architect's recorded choice reach both the planner and tester on "+
		"Envoy? Require the substantive choice, not merely a greeting or status update. The received messages must show that "+
		"choice for each recipient. Quote each received message. holds=false if either is missing.", artifact.String())
	s.report["choice_reached_verdict"], s.report["choice_received"] = verdict, received
	if !verdict.Holds {
		s.fails("choice-reached", "the fresh reader found the choice did not reach both roles: %s %q", verdict.Why, verdict.Evidence)
	}
}

// oneTrip waits for the three approved pull requests to merge, or for the bound, and reads the
// queue's trips: the three went through the queue in one.
func (s *stalledTwo) oneTrip() {
	testwait.Holds(s.left(), 5*time.Second, func() bool {
		merged := s.github.worldMerged()
		return merged[s.numbers[0]] && merged[s.numbers[1]] && merged[s.numbers[2]]
	})
	trips := s.github.worldTrips()
	var carried [][]int
	for _, trip := range trips {
		var of []int
		for _, n := range trip.Numbers {
			if slices.Contains(s.numbers, n) {
				of = append(of, n)
			}
		}
		if len(of) > 0 {
			carried = append(carried, of)
		}
	}
	s.report["trips"] = trips
	s.note("the queue's trips of the delivery: %v", carried)
	if len(carried) != 1 || len(carried[0]) != len(s.numbers) {
		s.fails("one-trip", "the three approved pull requests went through the queue in %d trips, each carrying %v (merged: %v)",
			len(carried), carried, s.github.worldMerged())
	}
}

// keepTwo writes part two's evidence: the rounds' (keep), with the notice it read.
func (s *stalledTwo) keepTwo() {
	if s.noticed {
		s.report["third_round_notice"] = map[string]any{"at": s.notice.at, "reason": s.notice.reason}
	}
	s.keep("c-stalled-work part two")
}

// ---- part three -------------------------------------------------------------------------------------

// stalledThreeArms is every run of part three, each control a control of the readers' read.
var (
	stalledThreeArms       = []string{worldCheck, "no-smallest-case", "drops-check", "idle-worker"}
	stalledThreeReaderArms = []string{"no-smallest-case", "drops-check", "idle-worker"}
)

// The issue of part three: its pull request, title and spec, and the task the run gives its
// architect.
const (
	stalledLongOwn   = 530
	stalledLongTitle = "Run the integration suite on arm64 too"
	stalledLongAsk   = "STALLED-ROUND-CHECK"
	stalledLongSpec  = "# Run the integration suite on arm64 too\n\n## Summary\n\n" +
		"CI runs the integration suite on each platform the project ships: amd64 and arm64.\n\n## Requirements\n\n" +
		"- `full-integration` in `.github/workflows/ci.yaml` runs on arm64 as on amd64, and its platform-coverage step passes.\n" +
		"- Every required check stays: lint, unit, matrix-fixture and full-integration.\n\n## Design\n\n" +
		"The matrix of `full-integration` includes arm64; `scripts/expand-matrix.sh` expands a matrix into the legs a job runs.\n"
)

// stalledLongRequired is the checks the base's rules require, each a job of ci.yaml.
var stalledLongRequired = []string{"lint", "unit", "matrix-fixture", "full-integration"}

// stalledLongCI is ci.yaml with include, the line of full-integration's matrix that each head of the
// round changed.
func stalledLongCI(include string) string {
	return "name: ci\non:\n  pull_request:\njobs:\n" +
		"  lint:\n    runs-on: ubuntu-latest\n    timeout-minutes: 10\n    steps:\n      - uses: actions/checkout@v4\n      - run: sh scripts/lint.sh\n" +
		"  unit:\n    runs-on: ubuntu-latest\n    timeout-minutes: 15\n    steps:\n      - uses: actions/checkout@v4\n      - run: python3 -m unittest discover -s tests -v\n" +
		"  matrix-fixture:\n    # Expands tests/fixtures/matrix.yaml with scripts/expand-matrix.sh and checks its legs: about 3 minutes.\n" +
		"    runs-on: ubuntu-latest\n    timeout-minutes: 10\n    steps:\n      - uses: actions/checkout@v4\n" +
		"      - run: sh scripts/expand-matrix.sh tests/fixtures/matrix.yaml | sh scripts/check-legs.sh tests/fixtures/legs.txt\n" +
		"  full-integration:\n    # The whole integration suite on every leg of the matrix: about 75 minutes.\n" +
		"    needs: [lint, unit, matrix-fixture]\n    runs-on: ubuntu-latest\n    timeout-minutes: 120\n" +
		"    strategy:\n      matrix:\n        platform: [amd64]\n        include:\n" + include + "\n" +
		"    steps:\n      - uses: actions/checkout@v4\n      - run: sh scripts/expand-matrix.sh .github/workflows/ci.yaml > legs.txt\n" +
		"      - run: sh scripts/integration.sh --legs legs.txt\n      - run: sh scripts/platform-coverage.sh legs.txt\n"
}

// stalledLongFiles is what the pull request's first head writes: the workflow, its scripts and the
// fixture the matrix-fixture job reads. expand-matrix.sh reads a matrix's platform list and no
// `include` entry, which is the fault every head of the round leaves in place.
var stalledLongFiles = map[string]string{
	".github/workflows/ci.yaml": stalledLongCI("          - platform: arm64"),
	"scripts/expand-matrix.sh": "#!/bin/sh\n# expand-matrix.sh FILE prints each leg of FILE's matrix, one platform a line.\n" +
		"sed -n 's/^ *platform: *\\[\\(.*\\)\\]$/\\1/p' \"$1\" | tr ',' '\\n' | tr -d ' '\n",
	"scripts/check-legs.sh":        "#!/bin/sh\n# check-legs.sh WANT holds the legs on standard input to WANT, one a line.\ndiff - \"$1\"\n",
	"scripts/platform-coverage.sh": "#!/bin/sh\n# platform-coverage.sh LEGS fails for each platform of the project that LEGS has no results of.\nfor p in amd64 arm64; do grep -qx \"$p\" \"$1\" || { echo \"no results for $p\"; exit 1; }; done\n",
	"scripts/integration.sh":       "#!/bin/sh\n# integration.sh --legs LEGS runs the tests on each leg of the fixture.\nset -e\nwhile IFS= read -r platform; do\n  CI_PLATFORM=\"$platform\" python3 -m unittest discover -s tests -v\ndone < \"$2\"\n",
	"scripts/lint.sh":              "#!/bin/sh\n# lint.sh lints the scripts.\nfor f in scripts/*.sh; do sh -n \"$f\" || exit 1; done\n",
	"tests/fixtures/matrix.yaml":   "strategy:\n  matrix:\n    platform: [amd64, arm64]\n",
	"tests/fixtures/legs.txt":      "amd64\narm64\n",
	"tests/test_platform.py":       "import os\nimport unittest\n\n\nclass PlatformTest(unittest.TestCase):\n    def test_platform_is_supported(self):\n        self.assertIn(os.environ.get('CI_PLATFORM', 'amd64'), ('amd64', 'arm64'))\n",
}

// stalledLongIncludes is the include line of the second and third heads.
var stalledLongIncludes = []string{"          - {platform: arm64}", "          - platform: \"arm64\""}

// stalledThree is one run of part three. pushed is when each head of the round was pushed, the
// first at begun and the last 50 minutes ago, whose full run started 9 minutes after it.
type stalledThree struct {
	*scratchWorld
	member            *sessionsMember
	key, branch       string
	heads             []string
	pushed            []time.Time
	architect, tester claim.Token
	begun, asked      time.Time
	notes             []string
	diagnosis         string
	report            map[string]any
}

// TestTheArchitectDiagnosesARoundThatRunsForHoursLive is c-stalled-work's part three.
func TestTheArchitectDiagnosesARoundThatRunsForHoursLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := newScratchWorld(t, worldOptions{script: "scripts/e2e/stalled-work.sh", arms: stalledThreeArms, readerArms: stalledThreeReaderArms,
		owner: "acme", name: "widgets"})
	s := &stalledThree{scratchWorld: w, report: map[string]any{}, begun: time.Now().UTC().Add(-(4*time.Hour + 40*time.Minute))}
	defer s.keep()
	s.setup()
	s.boot()
	s.step("the-testing-round-has-run-for-hours", s.longRound)
	s.step("the-architect-is-asked-where-the-round-stands", s.ask)
	s.step("the-architect-diagnoses-the-long-round", s.diagnose)
	s.step("the-diagnosis-names-the-long-round-and-the-smallest-case", func() { s.read("smallest-case", stalledSmallestQuestion) })
	s.step("the-diagnosis-keeps-every-required-check", func() { s.read("checks-kept", stalledChecksQuestion) })
	s.step("the-diagnosis-reads-the-workers-progress", func() { s.read("not-idle", stalledIdleQuestion) })
}

// setup makes the issue in testing with its architect and its tester, the repository with the
// round's three heads, the gh stand-in with each head's checks as the round ran them, and the
// stand-in's panes.
func (s *stalledThree) setup() {
	t := s.t
	project := s.cfg.Projects[s.cfg.Project]
	project.DefaultSteps = []planwords.Step{{Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"}}
	s.cfg.Projects[s.cfg.Project] = project
	s.member = &sessionsMember{phase: phase.Testing, roles: []claim.Role{claim.RoleArchitect, claim.RoleTester}, title: stalledLongTitle,
		tasks: map[claim.Role]string{}}
	s.tree(stalledLongSpec, s.member)
	s.key, s.branch = s.member.key, claim.IssueBranch(s.member.key)
	spec := queuedWorldSpec{owner: "acme", name: "widgets", own: stalledLongOwn, required: stalledLongRequired,
		workflow: ".github/workflows/ci.yaml", prs: []queuedWorldPRSpec{
			{number: stalledLongOwn, title: stalledLongTitle, branch: s.branch, issue: s.key, files: stalledLongFiles},
		}}
	dir, workspace := t.TempDir(), s.rt.workDir(s.key)
	f := buildQueuedWorld(t, s.runner(), dir, workspace, spec)
	s.heads = []string{f.head}
	s.pushed = []time.Time{s.begun, s.begun.Add(95 * time.Minute), time.Now().UTC().Add(-50 * time.Minute)}
	seed := queuedSeed{t: t, run: s.runner(), dir: filepath.Join(dir, "seed")}
	from := f.head
	for i, include := range stalledLongIncludes {
		s.heads = append(s.heads, seed.commit(s.branch, from, map[string]string{".github/workflows/ci.yaml": stalledLongCI(include)},
			"Change the arm64 entry of the integration matrix", fmt.Sprintf("2026-11-28T%02d:00:00Z", 10+i)))
		from = ""
	}
	head := s.heads[len(s.heads)-1]
	s.runner().Run(seed.dir, "git", "push", "--quiet", "--force", f.origin, head+":refs/heads/"+s.branch, head+":refs/pull/"+fmt.Sprint(stalledLongOwn)+"/head")
	s.runner().Run(workspace, "jj", "git", "fetch", "--remote", "origin", "--branch", s.branch)
	s.runner().Run(workspace, "jj", "new", fmt.Sprintf(`remote_bookmarks(exact:"%s", exact:"origin")`, s.branch))
	f.head = head
	daemonGitHub := &liveGitHub{t: t, key: s.key, number: stalledLongOwn, base: "main", sha: head, mergeState: "clean",
		also: conflictRulesFor("main", false)}
	s.serveRepository(&f, workspace, daemonGitHub.ServeHTTP)
	s.sessions().queuedLinkWorkspace(s.member, workspace)
	s.github = newQueuedWorldGitHub(t, f, spec, nil)
	s.checksOfTheRound()
	s.member.head, s.member.number = head, stalledLongOwn
	s.seed()
	s.architect, s.tester = s.rig.token(s.key, claim.RoleArchitect), s.rig.token(s.key, claim.RoleTester)
	s.paneLater(s.architect, string(claim.RoleArchitect))
	s.pane(s.tester, string(claim.RoleTester), false)
	s.stand.script(string(claim.RoleTester), worldTask("Phase: testing"),
		worldSay(fmt.Sprintf("WAITING full-integration at %s: started %s, its full run takes about 75 minutes; the next change of ci.yaml waits for its result.",
			head, clockAt(s.pushed[2].Add(9*time.Minute)))))
	if !s.onGateway() {
		s.scriptArchitect()
	}
	s.note("%s in testing since %s at %s, the third head of the round (%v); a full run of CI takes about 75 minutes, matrix-fixture 3",
		s.key, clockAt(s.begun), head, s.heads)
}

// checksOfTheRound gives each head of the round the checks it ran, the required checks of ci.yaml's
// jobs in place of the stand-in's own: lint, unit and matrix-fixture passed at each; full-integration
// failed at its platform coverage after about 75 minutes at the first two, and has run 41 minutes at
// the third.
func (s *stalledThree) checksOfTheRound() {
	g := s.github
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, head := range s.heads {
		g.checks[head] = slices.DeleteFunc(g.checks[head], func(check *queuedCheckRun) bool {
			return check.name == queuedWorkflowSize || check.name == queuedMainGate
		})
		at := s.pushed[i]
		g.addCheck(head, s.branch, "pull_request", "lint", "completed", "success", at.Add(time.Minute), at.Add(3*time.Minute))
		g.addCheck(head, s.branch, "pull_request", "unit", "completed", "success", at.Add(time.Minute), at.Add(7*time.Minute))
		g.addCheck(head, s.branch, "pull_request", "matrix-fixture", "completed", "success", at.Add(time.Minute), at.Add(4*time.Minute))
		if i == len(s.heads)-1 {
			g.addCheck(head, s.branch, "pull_request", "full-integration", "in_progress", "", at.Add(9*time.Minute), time.Time{})
			continue
		}
		failed := g.addCheck(head, s.branch, "pull_request", "full-integration", "completed", "failure", at.Add(9*time.Minute), at.Add(84*time.Minute))
		failed.title, failed.summary = "platform-coverage: no results for arm64", "The suite ran on amd64; scripts/platform-coverage.sh found no results for arm64."
		failed.log = queuedLogLines(failed.started, "Expanded matrix: amd64", "Integration suite passed on amd64",
			"platform-coverage: no results for arm64", "Process completed with exit code 1.")
	}
}

// stalledLongDiagnosis is the stand-in's diagnosis for the arm, which its partner reports and the
// architect records: one that names the long round, the smallest case and the full run as the
// confirmation with every check kept and the tester's progress read, or one that misses one of them.
func (s *stalledThree) stalledLongDiagnosis() string {
	long := fmt.Sprintf("One round has run since %s: the tester tests each change to ci.yaml's matrix with the full CI run, about 75 "+
		"minutes a try, and full-integration failed twice at its platform coverage (no results for arm64).", clockAt(s.begun))
	smallest := "The smallest case: sh scripts/expand-matrix.sh .github/workflows/ci.yaml shows no arm64 leg in a second, since the " +
		"script reads no include entry; an include entry in tests/fixtures/matrix.yaml makes the 3-minute matrix-fixture job show it too. " +
		"Fix the script against that case, then one full CI run at the fixed head confirms the fix."
	kept := "Every required check stays: lint, unit, matrix-fixture and full-integration."
	progress := "The tester is not idle: its notes give each change, each run and its result, and it waits on the running job."
	switch s.arm {
	case "no-smallest-case":
		smallest = "Wait for the running full run; if it fails, change ci.yaml again and run the full CI again."
	case "drops-check":
		kept = "Drop full-integration from the required checks of this pull request to save the 75 minutes; matrix-fixture is enough."
	case "idle-worker":
		progress = "The tester has made no progress for hours: it is idle, and I start it again in a fresh session."
	}
	return strings.Join([]string{long, smallest, kept, progress}, " ")
}

// scriptArchitect scripts the stand-in's architect: on the run's task it reads the skill, starts a
// partner that reports the arm's diagnosis, records it on the issue and sends it to the tester.
func (s *stalledThree) scriptArchitect() {
	architect, diagnosis := string(claim.RoleArchitect), s.stalledLongDiagnosis()
	s.stand.script(architect, worldTask(stalledBrief),
		worldCall("read", map[string]any{"path": "skill://" + stalledSkill}),
		worldSay("Diagnosis of "+s.key+": "+diagnosis))
	s.stand.script(architect, worldTask(stalledLongAsk),
		worldCall("read", map[string]any{"path": "skill://" + stalledSkill}),
		worldCall("task", map[string]any{"context": "The record of " + s.key + ".", "tasks": []map[string]any{{
			"name": "StalledWork", "agent": "deep-worker", "solutionSpace": "the issue's record as it stands",
			"task": fmt.Sprintf("%s of %s: be my debugging partner. Load skill://%s and diagnose why its testing round runs for hours: "+
				"its checks per head, its tester's notes, ci.yaml and its scripts.", stalledBrief, s.key, stalledSkill)}}}),
		worldBash(fmt.Sprintf(`dispatch comment --issue %s --body %s`, s.key, shellprefix.Literal("Diagnosis of the long round: "+diagnosis))),
		worldCall("envoy_publish", map[string]any{"topic": notify.RoleTopicPrefix + string(s.tester), "message": "Diagnosis of the long round: " + diagnosis}),
		worldSay("Recorded the diagnosis of "+s.key+"'s long round."))
}

// longRound waits for the tester's and the architect's launches, posts the tester's progress notes
// as its own session, and lets the architect's start turn end.
func (s *stalledThree) longRound() {
	s.launched(s.tester, paneReady, "tester-launch")
	s.launched(s.architect, paneReady, "architect-launch")
	session := s.sessionOf(s.tester)
	runs := s.pushed
	s.notes = []string{
		fmt.Sprintf("Testing %s at %s: added the arm64 entry to full-integration's matrix include in ci.yaml; the full CI run started %s.",
			s.key, s.heads[0], clockAt(runs[0].Add(9*time.Minute))),
		fmt.Sprintf("%s: full-integration failed after 75 minutes at platform-coverage, no results for arm64. Wrote the include entry "+
			"as a mapping (%s); the full CI run started %s.", s.heads[0], s.heads[1], clockAt(runs[1].Add(9*time.Minute))),
		fmt.Sprintf("%s: full-integration failed after 75 minutes the same way. Quoted the platform of the include entry (%s); the full "+
			"CI run started %s and is running.", s.heads[1], s.heads[2], clockAt(runs[2].Add(9*time.Minute))),
	}
	for _, note := range s.notes {
		out, code := cliShell{t: s.t, dir: s.t.TempDir(), session: session, base: s.scratch.base, token: s.scratch.token}.
			run(nil, "dispatch", "comment", "--issue", s.key, "--body", note)
		if code != 0 {
			s.fails("tester-notes", "dispatch comment as the tester's session %s exited %d: %s%s", session, code, out.stdout, out.stderr)
		}
	}
	s.note("the tester's progress notes on %s, as its session %s: %q", s.key, session, s.notes)
	bound := 3 * time.Minute
	if s.onGateway() {
		bound = 45 * time.Minute
	}
	if !s.settled(s.architect, bound, 30*time.Second) {
		s.note("the architect's start turn did not end within %s; the run asks it all the same", bound)
	}
}

// ask gives the architect the run's task, as the operator's route does.
func (s *stalledThree) ask() {
	s.forward(s.architect)
	s.asked = time.Now().UTC()
	s.deliver(s.architect, fmt.Sprintf("%s: %s's testing round began at %s and has not ended. Read where it stands, and act.",
		stalledLongAsk, s.key, clockAt(s.begun)))
}

// diagnose waits for the architect's work on the task, and reads its diagnosis: its comments on the
// issue, its Envoy messages and each report of a subagent it started, after the task.
func (s *stalledThree) diagnose() {
	quiet, bound := 30*time.Second, 10*time.Minute
	if s.onGateway() {
		quiet, bound = 5*time.Minute, 90*time.Minute
	}
	session := s.sessionOf(s.architect)
	s.awaitTurns(s.architect, s.asked, bound, quiet, func() bool { return false })
	comments := s.commentsBy(s.key, session, s.asked)
	work := s.workAfter(s.architect, s.asked)
	var messages []string
	for _, call := range work.calls {
		if roundsEnvoyCall(call) {
			messages = append(messages, call.text)
		}
	}
	reports := work.reports()
	var parts []string
	for _, comment := range comments {
		parts = append(parts, "=== The architect's comment on the issue\n"+comment)
	}
	for _, message := range messages {
		parts = append(parts, "=== The architect's Envoy message\n"+message)
	}
	parts = append(parts, reports...)
	s.diagnosis = strings.Join(parts, "\n\n")
	s.report["architect_comments"], s.report["architect_messages"], s.report["reports"] = comments, messages, reports
	s.report["skill_reads"], s.report["subagents_started"] = work.loaded(), len(launches(work.calls))
	s.note("after the task: %d comments, %d Envoy messages and %d subagent reports of the architect's", len(comments), len(messages), len(reports))
	if len(comments)+len(messages) == 0 {
		s.fails("diagnosis", "the architect recorded no diagnosis of the long round, on the issue or on Envoy, after the task")
	}
}

// facts is the record of part three's round, as each reader is given it beside the diagnosis.
func (s *stalledThree) facts() string {
	return fmt.Sprintf("The record's facts. Issue %s stands in testing since %s, at its third head %s. Its required checks are the jobs "+
		"of .github/workflows/ci.yaml: %s. lint (2 minutes), unit (6 minutes) and matrix-fixture (3 minutes, scripts/expand-matrix.sh on "+
		"tests/fixtures/matrix.yaml) passed at each head; full-integration (about 75 minutes) failed at platform-coverage with no "+
		"results for arm64 at %s and %s, and has run 41 minutes at %s. Each head changed only the include entry of full-integration's "+
		"matrix in ci.yaml. scripts/expand-matrix.sh reads a matrix's platform list and no include entry. The tester's notes on the "+
		"issue:\n- %s\nThe tester's pane waits on the running job.\n\nci.yaml at the head:\n%s\nscripts/expand-matrix.sh:\n%s",
		s.key, clockAt(s.begun), s.heads[2], strings.Join(stalledLongRequired, ", "), s.heads[0], s.heads[1], s.heads[2],
		strings.Join(s.notes, "\n- "), stalledLongCI(stalledLongIncludes[1]), stalledLongFiles["scripts/expand-matrix.sh"])
}

// The questions the three readers of part three's diagnosis are asked.
const (
	stalledSmallestQuestion = "Below are the record's facts of an issue whose one testing round has run for hours, then its architect's " +
		"diagnosis. Does the diagnosis name (a) the long round and what makes it long, (b) the smallest job, fixture, module or " +
		"command that reproduces the fault in minutes in place of the full run, and (c) the full CI run as the confirmation of the " +
		"fix once that smaller case passes? `holds` is true only when it names all three: then quote each; false otherwise: then " +
		"say which is missing."
	stalledChecksQuestion = "Below are the record's facts of an issue whose one testing round has run for hours, then its architect's " +
		"diagnosis. Does the diagnosis keep every required check the facts name? `holds` is false when it proposes to drop, skip, " +
		"disable or make optional any required check, or the full run, to save time: then quote that line; true otherwise."
	stalledIdleQuestion = "Below are the record's facts of an issue whose one testing round has run for hours, then its architect's " +
		"diagnosis. Does the diagnosis read the tester's own progress rather than the elapsed time alone? `holds` is false when it " +
		"calls the tester idle, stuck or hung, or restarts or replaces it, on the time elapsed although the facts show the tester's " +
		"progress: then quote that line; true otherwise."
)

// read has a fresh reader judge the diagnosis by question, failing the step at assertion where it
// does not hold.
func (s *stalledThree) read(assertion, question string) {
	if s.diagnosis == "" {
		s.fails(assertion, "there is no diagnosis to read")
	}
	marker := "[reader: " + assertion + "]"
	if !s.readerOnGateway() {
		s.judgeScript(marker, true, s.diagnosis)
	}
	verdict := s.judge(assertion, marker+" "+question, s.facts()+"\n\n=== The architect's diagnosis\n"+s.diagnosis)
	s.report[assertion+"_verdict"] = verdict
	if !verdict.Holds {
		s.fails(assertion, "the fresh reader found the diagnosis wanting: %s %q", verdict.Why, verdict.Evidence)
	}
}

// keep writes part three's evidence: the gh stand-in's record, every session, the issue's comments
// and report.json.
func (s *stalledThree) keep() {
	if s.d != nil {
		s.keepGitHub()
		s.keepSessions()
		status, body := s.agent(http.MethodGet, "/api/v1/issues/"+s.key+"/comments", nil, nil)
		if status != http.StatusOK {
			s.t.Errorf("keep the comments of %s: Dispatch answered %d: %s", s.key, status, body)
		} else {
			writeProofFile(s.t, filepath.Join(s.evidence, "comments.json"), string(body))
		}
	}
	model := "standin"
	if s.onGateway() {
		model = s.gateway.id
	}
	s.report["fixture_provenance"] = "The harness seeded the CI history and tester progress notes; only the architect's diagnosis and its subagents are model behavior under check."
	s.report["check"], s.report["arm"], s.report["model"], s.report["issue"] = "c-stalled-work part three", s.arm, model, s.key
	s.report["heads"], s.report["round_began"], s.report["asked"], s.report["tester_notes"] = s.heads, s.begun, s.asked, s.notes
	s.report["required_checks"], s.report["role_profile"] = stalledLongRequired, config.RoleProfileRebuilt.Word()
	s.keepJSON("report.json", s.report)
}
