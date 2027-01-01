package leakguard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/lookpath"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

const ReadGrantTargetVar = "LEAK_CHECK_READ_TARGET"

const readGrantName = "GITHUB_READ"

const brokerProgram = "agent-secrets"

const readGrantScript = `: >"$1" && shift && GH_TOKEN=$GITHUB_READ && export GH_TOKEN && unset GITHUB_READ && exec "$@"`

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
		"--reason", "Read repository metadata for the public leak check of a push.",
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
		err = procgroup.Said(errors.New(brokerProgram+" ran no check"), printed)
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

func (g *Guard) noteLine(ctx context.Context, req PushRequest, message string, why error) {
	if ctx.Err() != nil {
		return
	}
	stderr := g.opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	line := "legion leak-check: " + PushName(redact.URLCredentials(req.Remote)) + ": " + message + ": " + gitSaid(why.Error())
	line = strings.ReplaceAll(oneLine.Replace(line), "LEAK CHECK", "leak check")
	fmt.Fprintln(stderr, line)
}
