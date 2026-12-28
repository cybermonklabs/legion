package workflow

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/jackc/pgx/v5"
)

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

const (
	memoryKillGoesOn    = "The pod's other processes and your session go on. "
	memoryKillHeavyWork = "Run heavy work where your deployment instructions say, not in this pod."
)

const kernelProtectedKillEnd = "It was one of the processes that run your session, not a command you ran. " +
	"If it was your agent, your turn ended with it, and so did every other process of your role. " + memoryKillRelaunch

const memoryKillRelaunch = "The daemon then starts the same session again and sends again any task that the turn was running. " +
	"It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. "

func guardAgentKillNote(report shimwire.LauncherMemoryKill) string {
	return "The launcher's memory guard stopped your agent with SIGKILL because the pod stayed near its memory limit: " +
		memoryGuardHeldSentence(report) +
		"Your agent had grown by the guard's floor (floor_percent of the limit) or more since the pod's memory first came near the limit, " +
		"and ending your commands would not have freed that memory: they held too little of it, or none of them grew while the memory went on rising. " +
		"Your turn ended with your agent, and so did every other process of your role. " + memoryKillRelaunch + memoryKillHeavyWork
}

func memoryGuardNote(report shimwire.LauncherMemoryKill) string {
	return "The launcher's memory guard stopped one of your processes with SIGKILL because the pod was near its memory limit: " +
		memoryGuardHeldSentence(report) + memoryKillGoesOn + memoryKillHeavyWork
}

func memoryGuardHeldSentence(report shimwire.LauncherMemoryKill) string {
	return fmt.Sprintf("%s (pid %d) held %s of anonymous memory while the pod's anonymous memory read %s of its %s limit. ",
		codeSpan(report.Executable), report.PID, binarySize(report.SizeBytes), binarySize(report.ReadingBytes), binarySize(report.LimitBytes))
}

func kernelKillNote(report shimwire.LauncherMemoryKill) string {
	return kernelKillLead(report) + memoryKillGoesOn + memoryKillHeavyWork
}

func kernelProtectedKillNote(report shimwire.LauncherMemoryKill) string {
	return kernelKillLead(report) + kernelProtectedKillEnd + memoryKillHeavyWork
}

func kernelKillLead(report shimwire.LauncherMemoryKill) string {
	return fmt.Sprintf("The pod's kernel stopped one of your processes because the pod ran out of memory: "+
		"%s (pid %d) held %s when the pod's memory read %s of its %s limit. ",
		codeSpan(report.Executable), report.PID, binarySize(report.SizeBytes), binarySize(report.CounterBytes), binarySize(report.LimitBytes))
}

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
	if err := e.enqueue(ctx, tx, e.cfg.Project, record.ControllerNotice(record.Notice{
		Kind: record.MemoryGuardKillNotice, Role: claim.RoleController, Reason: note})); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, told,
		"role", fact.Token, "pod", fact.PodUID, "guard", report.Guard, "sequence", report.Sequence, "pid", report.PID,
		"cause", report.Cause, "sizeBytes", report.SizeBytes, "readingBytes", report.ReadingBytes, "counterBytes", report.CounterBytes,
		"limitBytes", report.LimitBytes)
	return intake.Result{}, nil
}

const (
	controllerMemoryKillGoesOn   = "Your session and the pod's other processes go on. "
	controllerMemoryKillRunAgain = "Do not run the same program again unchanged: bound its output (a page, a limit, a stream), " +
		"or send heavy work where your deployment's instructions say."
)

const controllerKernelProtectedKillEnd = "It was one of the processes that run your session, not a command you ran. " +
	"If it was your agent, your turn ended with it, and so did every command it was running. " +
	"The daemon then starts the same session again, as it does after any exit of your session's process. " +
	"Bound the output of what you run (a page, a limit, a stream), and send heavy work where your deployment's instructions say."

func controllerMemoryGuardNote(report shimwire.LauncherMemoryKill) string {
	return "The launcher's memory guard stopped one of your processes with SIGKILL because your pod was near its memory limit: " +
		memoryGuardHeldSentence(report) + controllerMemoryKillGoesOn + controllerMemoryKillRunAgain
}

func controllerKernelKillNote(report shimwire.LauncherMemoryKill) string {
	return kernelKillLead(report) + controllerMemoryKillGoesOn + controllerMemoryKillRunAgain
}

func controllerKernelProtectedKillNote(report shimwire.LauncherMemoryKill) string {
	return kernelKillLead(report) + controllerKernelProtectedKillEnd
}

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
