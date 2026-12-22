package workflow

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// memoryGuardKill tells the role whose process an issue pod's memory guard ended, or a microVM
// pod's own kernel stopped, why that process is gone (intake.MemoryGuardKill): one role message on
// that role's own topic, enqueued in the fact's transaction as every role message is (tellChecks,
// tellGateMoved), so a fact that rolls back tells nobody and the outbox carries the telling across
// a restart. The topic is the session's claim token, the role the launcher's connection
// authenticated for, and never one the report named. A role whose session holds no topic when the
// row runs is told nothing, and the outbox finishes the row (roleMessage); the kill's line in the
// pod's own log stays.
//
// The report's cause chooses the note: the kernel's (kernelKillNote) for
// shimwire.MemoryKillCauseKernel, a command of the role's; the kernel's for one of the processes
// that run the role's session (kernelProtectedKillNote) for
// shimwire.MemoryKillCauseKernelProtected; the guard's of the role's own agent (guardAgentKillNote)
// for shimwire.MemoryKillCauseGuardAgent; and the guard's (memoryGuardNote) for
// shimwire.MemoryKillCauseGuard, the only other cause the launcher session lets through
// (shimwire.LauncherMemoryKill.Validate). The line logged names the cause. The note is all this
// handler does: the agent's end ends the role's generation, and the role starts again in its own
// session through that generation's exit (supervise's died), as for any exit of a role's process.
//
// An issue the daemon does not record has no role of the workflow's to tell, so the fact is
// logged and dropped.
func (e *Engine) memoryGuardKill(ctx context.Context, tx pgx.Tx, fact intake.MemoryGuardKill) (intake.Result, error) {
	report := fact.Report
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		e.logOnCommit(ctx, "workflow: a memory guard kill names an issue the daemon does not record, so no role is told",
			"issue", fact.Issue, "role", fact.Token, "pod", fact.PodUID, "guard", report.Guard, "sequence", report.Sequence, "pid", report.PID, "cause", report.Cause)
		return intake.Result{}, nil
	}
	var note, told string
	switch report.Cause {
	case shimwire.MemoryKillCauseKernel:
		note, told = kernelKillNote(report), "workflow: the role whose process the pod's kernel stopped is told why"
	case shimwire.MemoryKillCauseKernelProtected:
		note, told = kernelProtectedKillNote(report), "workflow: the role whose session's own process the pod's kernel stopped is told why"
	case shimwire.MemoryKillCauseGuardAgent:
		note, told = guardAgentKillNote(report), "workflow: the role whose agent the memory guard stopped is told why"
	default:
		note, told = memoryGuardNote(report), "workflow: the role whose process the memory guard ended is told why"
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.RoleMessage{Role: string(fact.Token), Body: note}); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, told,
		"issue", issue.Key, "role", fact.Token, "pod", fact.PodUID, "guard", report.Guard, "sequence", report.Sequence, "pid", report.PID,
		"cause", report.Cause, "sizeBytes", report.SizeBytes, "readingBytes", report.ReadingBytes, "counterBytes", report.CounterBytes,
		"limitBytes", report.LimitBytes)
	return intake.Result{}, nil
}

// The ends of the notes of a role's process stopped for memory. memoryKillGoesOn says what goes
// on after a command of the role's is stopped, in the guard's note and the kernel's note of a
// command; it is not true of a process that runs the role's session, whose note says what happens
// instead (kernelProtectedKillEnd). memoryKillHeavyWork, where heavy work runs instead, ends every
// note.
const (
	memoryKillGoesOn    = "The pod's other processes and your session go on. "
	memoryKillHeavyWork = "Run heavy work where your deployment instructions say, not in this pod."
)

// kernelProtectedKillEnd is what a role reads of one of the processes that run its session
// stopped by the pod's kernel (shimwire.MemoryKillCauseKernelProtected): the role-init, the shim,
// the agent and the helpers the launcher's classifier protects. The agent's end ends the shim's
// (the shim returns the agent's exit), the shim's ends the role-init's, which ends every process
// of the role with it, and the launcher reports that generation's exit. The daemon reads that as
// the role's process gone, as it reads every exit a role's process makes on its own: it takes
// back the task the turn was running, charges one launch failure, and relaunches the same
// session, which is sent that task again, or fails the claim where the launch failures have
// reached their limit (supervise's died, interrupted, relaunchAfterFailure), what
// memoryKillRelaunch says. A helper of the agent's may end alone, which is why the note says what
// follows only of the agent.
const kernelProtectedKillEnd = "It was one of the processes that run your session, not a command you ran. " +
	"If it was your agent, your turn ended with it, and so did every other process of your role. " + memoryKillRelaunch

// memoryKillRelaunch is what a role reads of what follows the end of its agent's process, which
// ends its generation: one account, so every note of such an end says the same.
const memoryKillRelaunch = "The daemon then starts the same session again and sends again any task that the turn was running. " +
	"It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. "

// guardAgentKillNote is what a role reads when a gVisor issue pod's memory guard stopped its own
// agent, the Oh My Pi process its shim started (shimwire.MemoryKillCauseGuardAgent): that the
// guard stopped it, with the agent's executable, its size and the pod's reading against its limit,
// as memoryGuardNote writes them; why, in words true at both places the guard does so, where the
// commands it may end held less than its floor and where the wait after a kill passed with the
// reading not fallen while the commands held more: the pod stayed near its limit, the agent had
// grown by the floor or more since the pod's stay near the limit began, and ending the role's
// commands would not have freed that memory; that the turn and every process of the role ended
// with it, since the agent's end ends the generation; what follows (memoryKillRelaunch); and where
// heavy work runs instead. It never says the session goes on.
func guardAgentKillNote(report shimwire.LauncherMemoryKill) string {
	return "The launcher's memory guard stopped your agent with SIGKILL because the pod stayed near its memory limit: " +
		memoryGuardHeldSentence(report) +
		"Your agent had grown by the guard's floor (floor_percent of the limit) or more since the pod's memory first came near the limit, " +
		"and ending your commands would not have freed that memory: they held too little of it, or none of them grew while the memory went on rising. " +
		"Your turn ended with your agent, and so did every other process of your role. " + memoryKillRelaunch + memoryKillHeavyWork
}

// memoryGuardNote is what a role reads when the memory guard ended one of its processes: which
// process, how much it held, how near the limit the pod was, that nothing else of the role
// stopped, and where heavy work runs instead. The sizes are binary units a reader can compare at
// a glance (binarySize); the process is named by its executable as the launcher sent it, the base
// name escaped and cut to shimwire.MemoryKillExecutableBytes there, with none of its arguments,
// which the role that started it already has, set as a code span nothing in it can end
// (codeSpan).
func memoryGuardNote(report shimwire.LauncherMemoryKill) string {
	return "The launcher's memory guard stopped one of your processes with SIGKILL because the pod was near its memory limit: " +
		memoryGuardHeldSentence(report) + memoryKillGoesOn + memoryKillHeavyWork
}

// memoryGuardHeldSentence is the sentence of a memory guard kill note that names the process, how
// much anonymous memory it held, and the pod's anonymous memory reading against its limit, in
// binary units (binarySize) with the executable as a code span (codeSpan).
func memoryGuardHeldSentence(report shimwire.LauncherMemoryKill) string {
	return fmt.Sprintf("%s (pid %d) held %s of anonymous memory while the pod's anonymous memory read %s of its %s limit. ",
		codeSpan(report.Executable), report.PID, binarySize(report.SizeBytes), binarySize(report.ReadingBytes), binarySize(report.LimitBytes))
}

// kernelKillNote is what a role reads when a microVM pod's own kernel stopped one of its commands
// because the pod ran out of memory (shimwire.MemoryKillCauseKernel): which process, how much it
// held, the pod's memory counter against its limit (kernelKillLead), that nothing else of the role
// stopped, and where heavy work runs instead.
func kernelKillNote(report shimwire.LauncherMemoryKill) string {
	return kernelKillLead(report) + memoryKillGoesOn + memoryKillHeavyWork
}

// kernelProtectedKillNote is what a role reads when a microVM pod's own kernel stopped one of the
// processes that run its session (shimwire.MemoryKillCauseKernelProtected): which process, how
// much it held, the pod's memory counter against its limit (kernelKillLead), what that process's
// end does to the role (kernelProtectedKillEnd), and where heavy work runs instead. It never says
// the session goes on, which the end of the agent's own process makes false.
func kernelProtectedKillNote(report shimwire.LauncherMemoryKill) string {
	return kernelKillLead(report) + kernelProtectedKillEnd + memoryKillHeavyWork
}

// kernelKillLead opens each note of a process the pod's kernel stopped: which process, how much it
// held, and the pod's memory counter against its limit, the process and the sizes written as
// memoryGuardNote writes them.
func kernelKillLead(report shimwire.LauncherMemoryKill) string {
	return fmt.Sprintf("The pod's kernel stopped one of your processes because the pod ran out of memory: "+
		"%s (pid %d) held %s when the pod's memory read %s of its %s limit. ",
		codeSpan(report.Executable), report.PID, binarySize(report.SizeBytes), binarySize(report.CounterBytes), binarySize(report.LimitBytes))
}

// controllerMemoryGuardKill tells the project's controller which of its own programs the memory
// guard of the controller's pod ended, or the pod's own kernel stopped, and why
// (intake.ControllerMemoryGuardKill): one controller notice of kind memory-guard-kill, filed under
// the project key as a tick is, and enqueued in the fact's transaction, so a fact that rolls back
// tells nobody and the outbox carries the telling across a restart. No architect is told: the
// controller's pod is of no issue, and the program was the controller's.
//
// The report's cause chooses the note, as memoryGuardKill's does. The controller's pod in gVisor
// runs the guard, whose reports carry no cause; the controller's pod in a microVM runs the guest
// watch over the launcher's controllerClassifier in its place, and reports the kernel's kills
// with their causes, where the daemon's acknowledgement carried KernelKills (runtime/sandbox's
// launcherHelloAck sets it on the controller's). So the kernel's note of a command
// (controllerKernelKillNote) answers shimwire.MemoryKillCauseKernel; the kernel's note of one of
// the processes that run the controller's session (controllerKernelProtectedKillNote) answers
// shimwire.MemoryKillCauseKernelProtected; and the guard's (controllerMemoryGuardNote) answers
// shimwire.MemoryKillCauseGuard, the only other cause the launcher session lets through
// (shimwire.LauncherMemoryKill.Validate). The line logged names the cause.
//
// Each kill is a row of its own, written here and never through admission's wakeController,
// whose rule keeps one unsent notice per kind and project: a second kill while the first one's
// notice waits is a second program ended, and the controller must hear of each. What keeps one
// kill to one row however often its report arrives is the fact's event id (the daemon's
// memoryGuardKillEventID), which ApplyFact applies once.
//
// The token is the session's, the claim the launcher's connection authenticated for. A token that
// is not this project's controller's (claim.ControllerToken of the project as every token spells
// it, claim.ProjectToken, which is how the sandbox names the controller pod's claim) is no kill of
// this controller's program: the runtime hands only the controller's pod a session of no issue, so
// it is logged and dropped rather than told to a reader whose program it was not.
func (e *Engine) controllerMemoryGuardKill(ctx context.Context, tx pgx.Tx, fact intake.ControllerMemoryGuardKill) (intake.Result, error) {
	report := fact.Report
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Token != claim.ControllerToken(project) {
		e.logOnCommit(ctx, "workflow: a controller memory guard kill names a token that is not this project's controller, so nobody is told",
			"role", fact.Token, "pod", fact.PodUID, "guard", report.Guard, "sequence", report.Sequence, "pid", report.PID, "cause", report.Cause)
		return intake.Result{}, nil
	}
	var note, told string
	switch report.Cause {
	case shimwire.MemoryKillCauseKernel:
		note, told = controllerKernelKillNote(report), "workflow: the controller whose program the pod's kernel stopped is told why"
	case shimwire.MemoryKillCauseKernelProtected:
		note, told = controllerKernelProtectedKillNote(report), "workflow: the controller is told why the pod's kernel stopped one of the processes that run its session"
	default:
		note, told = controllerMemoryGuardNote(report), "workflow: the controller whose program the memory guard ended is told why"
	}
	at := e.now()
	legacy := record.ControllerNotice{Kind: record.MemoryGuardKillNotice, Role: claim.RoleController, Reason: note}
	row, err := record.NewOutboxRow(e.cfg.Project, legacy, at)
	if err != nil {
		return intake.Result{}, err
	}
	id, err := e.store.EnqueueID(ctx, tx, row)
	if err != nil {
		return intake.Result{}, err
	}
	source, usage, next := "launcher's memory guard", report.ReadingBytes, "The controller session continues."
	switch report.Cause {
	case shimwire.MemoryKillCauseKernel:
		source, usage = "pod kernel", report.CounterBytes
	case shimwire.MemoryKillCauseKernelProtected:
		source, usage = "pod kernel", report.CounterBytes
		next = "If the process was the controller's agent, normal supervision restarts its session."
	}
	evidence := legacy
	evidence.Claim = fact.Token
	evidence.Reason = fmt.Sprintf("The %s stopped %s (PID %d) in controller pod %s. "+
		"The process held %s. Pod memory read %s against a %s limit. %s Report %s/%d.",
		source, codeSpan(report.Executable), report.PID, fact.PodUID, binarySize(report.SizeBytes), binarySize(usage),
		binarySize(report.LimitBytes), next, report.Guard, report.Sequence)
	if _, err := e.store.RecordOperatorFault(ctx, tx, record.OperatorFault{
		Kind: "memory-guard-kill", Issue: e.cfg.Project, NoticeRow: &id, OpenedAt: at,
		Dedupe: fmt.Sprintf("memory-guard-kill:%s:%s:%d", e.cfg.Project, report.Guard, report.Sequence), Evidence: evidence,
	}, false); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, told,
		"role", fact.Token, "pod", fact.PodUID, "guard", report.Guard, "sequence", report.Sequence, "pid", report.PID,
		"cause", report.Cause, "sizeBytes", report.SizeBytes, "readingBytes", report.ReadingBytes, "counterBytes", report.CounterBytes,
		"limitBytes", report.LimitBytes)
	return intake.Result{}, nil
}

// The ends of the controller's notes of a process stopped for memory, which it reads in place of
// a role's (memoryKillGoesOn, memoryKillHeavyWork). The controller has no worker's tools
// reference, and its skill has no section for this notice, so each note gives its own brief
// advice and points to no skill (dispatch://INFRA-3368/ask/aa99c6ba-8a58-4830-998c-7f8102f65dd0).
// controllerMemoryKillGoesOn says what goes on after a command of the controller's is stopped, in
// the guard's note and the kernel's note of a command; it is not true of a process that runs the
// controller's session, whose note says what happens instead (controllerKernelProtectedKillEnd).
// controllerMemoryKillRunAgain, what to run in place of the same program, ends both notes of a
// command.
const (
	controllerMemoryKillGoesOn   = "Your session and the pod's other processes go on. "
	controllerMemoryKillRunAgain = "Do not run the same program again unchanged: bound its output (a page, a limit, a stream), " +
		"or send heavy work where your deployment's instructions say."
)

// controllerKernelProtectedKillEnd is what the controller reads of one of the processes that run
// its session stopped by its microVM pod's kernel (shimwire.MemoryKillCauseKernelProtected): the
// shim and its direct children, the agent among them, which the launcher's controllerClassifier
// marks as the session's. The controller's pod has no role-init: its shim is the launcher's
// generation itself. The agent's end ends the shim's (the shim returns the agent's exit), and the
// shim's is the generation's exit: the launcher, the container's PID 1, ends what the generation
// left (cleanExitedGeneration) and reports that exit. The daemon reads that as the controller's
// process gone, as it reads every exit of that process (supervise's died): it takes back the task
// the turn was running, charges one launch failure and relaunches the same session, and where the
// claim's budget has run out and the claim fails, the controller keeper retries it with fresh
// budgets after a wait (the daemon's controllerKeeper). Either way the same session starts again,
// which is all the note says of it. A helper of the agent's may end alone, which is why the note
// says what follows only of the agent. It never says the session goes on, which the end of the
// agent's own process makes false, and it does not say "do not run the same program again", since
// the process was not one the controller ran.
const controllerKernelProtectedKillEnd = "It was one of the processes that run your session, not a command you ran. " +
	"If it was your agent, your turn ended with it, and so did every command it was running. " +
	"The daemon then starts the same session again, as it does after any exit of your session's process. " +
	"Bound the output of what you run (a page, a limit, a stream), and send heavy work where your deployment's instructions say."

// controllerMemoryGuardNote is the reason of the notice the controller reads when the memory guard
// of its pod ended one of its programs: which process, how much it held, how near the limit the
// pod was, that its session and the pod's other processes go on (controllerMemoryKillGoesOn), and
// what to run in place of the same program (controllerMemoryKillRunAgain). It is written as
// memoryGuardNote is: sizes in binary units (binarySize), and the process by its executable alone
// in a code span (codeSpan), with none of its arguments.
func controllerMemoryGuardNote(report shimwire.LauncherMemoryKill) string {
	return "The launcher's memory guard stopped one of your processes with SIGKILL because your pod was near its memory limit: " +
		memoryGuardHeldSentence(report) + controllerMemoryKillGoesOn + controllerMemoryKillRunAgain
}

// controllerKernelKillNote is the reason of the notice the controller reads when its microVM
// pod's own kernel stopped one of its commands because the pod ran out of memory
// (shimwire.MemoryKillCauseKernel): which process, how much it held, the pod's memory counter
// against its limit, as kernelKillNote's lead gives them (kernelKillLead), then what the guard's
// note says after its lead: that the controller's session and the pod's other processes go on,
// and what to run in place of the same program.
func controllerKernelKillNote(report shimwire.LauncherMemoryKill) string {
	return kernelKillLead(report) + controllerMemoryKillGoesOn + controllerMemoryKillRunAgain
}

// controllerKernelProtectedKillNote is the reason of the notice the controller reads when its
// microVM pod's own kernel stopped one of the processes that run its session
// (shimwire.MemoryKillCauseKernelProtected): which process, how much it held, the pod's memory
// counter against its limit (kernelKillLead), and what that process's end does to the controller
// (controllerKernelProtectedKillEnd), as kernelProtectedKillNote tells a role.
func controllerKernelProtectedKillNote(report shimwire.LauncherMemoryKill) string {
	return kernelKillLead(report) + controllerKernelProtectedKillEnd
}

// codeSpan is text as one Markdown code span that nothing in text ends early or spreads over
// lines. The fence is one backtick longer than the longest run of backticks text holds, so a
// backtick in a file name is text inside the span; text that begins or ends with a backtick, or
// that begins and ends with a space, is padded with one space on each side, which a Markdown
// reader strips, and empty text is one space, since two backticks alone are no span. Every
// character that does not print is written as its Go escape (`\n`, `\x1b`, `\u202e`): the
// launcher sends none (it escapes each), but the note is read into an agent's prompt, so its
// shape rests on this daemon and not on the sender being Legion's own launcher, as the session
// facts' quoted details do (sessionLost).
func codeSpan(text string) string {
	var inner strings.Builder
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
		if !unicode.IsPrint(r) {
			quoted := strconv.QuoteRune(r)
			inner.WriteString(quoted[1 : len(quoted)-1])
			continue
		}
		inner.WriteRune(r)
	}
	body := inner.String()
	switch {
	case body == "":
		body = " "
	case strings.HasPrefix(body, "`") || strings.HasSuffix(body, "`") ||
		(strings.HasPrefix(body, " ") && strings.HasSuffix(body, " ")):
		body = " " + body + " "
	}
	fence := strings.Repeat("`", longest+1)
	return fence + body + fence
}

// binarySize is a size in bytes as a person reads one: in the largest binary unit it reaches, with
// two decimals (3.13 GiB, 812.40 MiB), and in whole bytes below a KiB. A value that two decimals
// would round up to 1024.00 is written in the next unit, as 1.00.
func binarySize(bytes uint64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	value, unit := float64(bytes)/1024, 0
	for value >= 1023.995 && unit < len(binaryUnits)-1 {
		value /= 1024
		unit++
	}
	return fmt.Sprintf("%.2f %s", value, binaryUnits[unit])
}
