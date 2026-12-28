package leakguard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
)

const ReadGrantTargetVar = "LEAK_CHECK_READ_TARGET"

const readGrantName = "GITHUB_READ"

const brokerProgram = "agent-secrets"

const readGrantScript = `: >"$1" && shift && GH_TOKEN=$GITHUB_READ && export GH_TOKEN && unset GITHUB_READ && exec "$@"`

const readGrantIssueVar = "LEGION_ISSUE"

var readGrantIssue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func readGrantReason(base []string) string {
	reason := "Read repository metadata for the public leak check of a push"
	if issue := value(base, readGrantIssueVar); readGrantIssue.MatchString(issue) {
		reason += " on issue " + issue
	}
	return reason + "."
}

func (g *Guard) readGrantTarget() string {
	base := g.base()
	target := value(base, ReadGrantTargetVar)
	if target == "" || !NamesAirlock(base) {
		return ""
	}
	if _, token := callersToken(base); token != "" {
		return ""
	}
	if _, ok := lookpath.On(value(base, "PATH"), brokerProgram); !ok {
		return ""
	}
	return target
}

func (g *Guard) sharedPush(ctx context.Context, req PushRequest, what string, c func() child) error {
	target := g.readGrantTarget()
	if target == "" {
		return g.shared(ctx, what, c())
	}
	marks, err := os.MkdirTemp("", "leak-check-grant-")
	if err != nil {
		g.noteLine(ctx, req, "the shared check runs with no read grant", err)
		return g.shared(ctx, what, c())
	}
	defer func() { _ = os.RemoveAll(marks) }()
	mark := filepath.Join(marks, "granted")
	granted := c()
	granted.argv = append([]string{brokerProgram, readGrantName, "--target", target, "--ttl", "5m", "--wait", "20s",
		"--reason", readGrantReason(g.base()),
		"--", "sh", "-c", readGrantScript, "sh", mark}, granted.argv...)
	status, printed, err := g.run(ctx, granted)
	if _, statErr := os.Stat(mark); statErr == nil {
		if err != nil {
			return sharedNotRun(what, err, printed)
		}
		return readStatus(what, status, withoutBrokerLines(printed))
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		err = statErr
	}
	if ctx.Err() != nil {
		return sharedNotRun(what, err, printed)
	}
	if err == nil {
		err = errors.New(brokerProgram + " ran no check")
	}
	if reason := brokerReason(printed); false && reason != "" {
		err = fmt.Errorf("%w: %s", err, reason)
	}
	g.noteLine(ctx, req, "the read grant for the shared check was not had; the check runs with no grant", err)
	return g.shared(ctx, what, c())
}

func withoutBrokerLines(printed string) string {
	var kept strings.Builder
	for line := range strings.Lines(printed) {
		if !strings.HasPrefix(line, brokerProgram+": ") {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

func brokerReason(printed string) string {
	var said []string
	for line := range strings.Lines(printed) {
		if rest, ok := strings.CutPrefix(line, brokerProgram+": "); ok {
			if rest = strings.TrimSpace(rest); rest != "" {
				said = append(said, rest)
			}
		}
	}
	return strings.Join(said, "; ")
}
