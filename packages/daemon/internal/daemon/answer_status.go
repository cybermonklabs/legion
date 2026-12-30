package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
)

const (
	// answersOMPMessage is the stable log message for an attached engine.
	answersOMPMessage = "answers: Oh My Pi"
	// answersOffMessage is the stable log message for a configured loop that cannot start.
	answersOffMessage = "answers: off"
	// answersToolsMessage is the stable log message for the configured tools.
	answersToolsMessage = "answers: tools"
)

// AnswerStatus holds the observations that boot and config check report about a configured loop.
// The line methods format those observations without running a second release or memory probe.
type AnswerStatus struct {
	// answers holds the runner setting, or is nil when no loop is configured.
	answers *config.Answers
	// kubernetes says boot compares the answering release with the worker image's release.
	kubernetes bool
	// tools lists the configured tools, independently of whether the loop can start.
	tools                 loopTools
	implementTokenCommand bool
	reviewTokenCommand    bool
	// host is the release that the host check read, when it could run.
	host answer.HostOMP
	// releaseErr is why the host release was not read, or why a pod without a runner cannot read it.
	releaseErr error
	// memoryProbed is true only on a host without a runner, after the memory probe completes.
	memoryProbed bool
	// memoryWhy is the probe's failure, empty when it proved the scope.
	memoryWhy string
}

// newAnswerStatus records the configured loop and whether boot checks the worker image's release.
func newAnswerStatus(cfg config.Config) AnswerStatus {
	return AnswerStatus{
		answers: cfg.Answers, kubernetes: cfg.Runtime.Name == "kubernetes",
		implementTokenCommand: cfg.GitHubApps.Implement.TokenCommand != "",
		reviewTokenCommand:    cfg.GitHubApps.Review.TokenCommand != "",
	}
}

// CheckAnswerStatus reads what config check can know. It leaves runner readiness and the worker
// image's release to boot, and starts no answer processes in a pod without a runner.
func CheckAnswerStatus(ctx context.Context, cfg config.Config, lookup func(string) (string, bool)) AnswerStatus {
	s := newAnswerStatus(cfg)
	if s.answers == nil {
		return s
	}
	s.tools = loopToolsOf(answersDispatch(lookup, cfg.StateDir, cfg.DispatchURL, cfg.DispatchTokenFile, dispatchInstall, cfg.DispatchTokenBroker), *s.answers)
	if s.answers.RunnerSocket != "" {
		return s
	}
	start, why, err := (answerLaunchOptions{}).starter(ctx, *s.answers, lookup)
	if err != nil {
		s.releaseErr = err
		return s
	}
	s.memoryProbed, s.memoryWhy = true, why
	s.host, s.releaseErr = answer.ReadHostOMP(ctx, cfg.OmpInvocation, func(name string) string {
		value, _ := lookup(name)
		return value
	}, start)
	return s
}

// AnswersToolsLine reports the configured tools, including why any are omitted.
func (s AnswerStatus) AnswersToolsLine() (string, bool) {
	if s.answers == nil {
		return "", false
	}
	line := s.tools.String()
	if s.implementTokenCommand {
		line += "; gh writes are refused for roles using github_apps.implement.token_command because it cannot attest a repository-scoped token"
	}
	if s.reviewTokenCommand {
		line += "; gh writes are refused for roles using github_apps.review.token_command because it cannot attest a repository-scoped token"
	}
	return line, true
}

// AnswersOMPLine reports the host release or why it could not be read. With a runner, it names
// the socket that boot checks; the boot log also records the runner's observed release or failure.
func (s AnswerStatus) AnswersOMPLine() (string, bool) {
	if s.answers == nil {
		return "", false
	}
	if socket := s.answers.RunnerSocket; socket != "" {
		return fmt.Sprintf("answers: boot checks Oh My Pi in the answer runner at %s", socket), true
	}
	if s.releaseErr != nil {
		return answersOffMessage + ": " + s.releaseErr.Error(), true
	}
	if s.kubernetes {
		return fmt.Sprintf("%s %s (%s) on the daemon's host; the boot holds it to the worker image's release, which its image probe reads, and offers no answer loop when they differ", answersOMPMessage, s.host.Release, s.host.Invocation), true
	}
	return fmt.Sprintf("%s %s (%s), the release every pane runs", answersOMPMessage, s.host.Release, s.host.Invocation), true
}

// AnswersMemoryLine reports whether the host probe proved the scope, or why answers share the
// daemon's memory. It reports no host probe for a runner or for a pod that cannot offer answers.
func (s AnswerStatus) AnswersMemoryLine() (string, bool) {
	if !s.memoryProbed {
		return "", false
	}
	if s.memoryWhy != "" {
		return answerMemoryShared + ": " + s.memoryWhy, true
	}
	return answerMemoryScoped, true
}

// compareAnswerRelease holds the observed release to the image probe's mark. Reading and checking
// separately lets boot report the same host observation as config check even on a mismatch.
func compareAnswerRelease(host answer.HostOMP, agents string) error {
	agents = strings.Join(strings.Fields(agents), "_")
	if agents == "" || agents == bootprobe.OmpVersionUnread {
		return fmt.Errorf("answer: the agents' Oh My Pi release is unknown, so the daemon's host cannot be held to it")
	}
	if host.Release != agents {
		return fmt.Errorf("answer: the daemon's host runs Oh My Pi %s (%s), and the agents run %s", host.Release, host.Invocation, agents)
	}
	return nil
}

// logTools keeps the fields that consumers read and adds the identical config-check line.
func (s AnswerStatus) logTools(log *slog.Logger) {
	if line, ok := s.AnswersToolsLine(); ok {
		log.Info(answersToolsMessage, append(s.tools.attrs(), "line", line)...)
	}
}

// logMemory reports the host probe, retaining why as a field on a shared-memory warning.
func (s AnswerStatus) logMemory(log *slog.Logger) {
	if line, ok := s.AnswersMemoryLine(); ok {
		if s.memoryWhy == "" {
			log.Info(line)
		} else {
			log.Warn(answerMemoryShared, "why", s.memoryWhy, "line", line)
		}
	}
}

// logOff reports the boot's refusal alongside the identical config-check release line, which
// can describe a host release or runner socket even when a separate boot requirement failed.
func (s AnswerStatus) logOff(log *slog.Logger, err error) {
	line, _ := s.AnswersOMPLine()
	log.Warn(answersOffMessage, "why", err.Error(), "line", line)
}
