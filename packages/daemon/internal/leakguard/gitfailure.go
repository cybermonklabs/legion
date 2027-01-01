package leakguard

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

func (g *Guard) gitRun(ctx context.Context, c child, stdout func(io.Reader) error) (string, error) {
	var stderr bytes.Buffer
	if c.stderr == nil {
		c.stderr = &stderr
	} else {
		c.stderr = io.MultiWriter(&stderr, c.stderr)
	}
	var status int
	var out string
	var err error
	if stdout == nil {
		status, out, err = g.run(ctx, c)
	} else {
		status, err = g.readOutput(ctx, c, stdout)
	}
	if err != nil {
		return "", procgroup.Said(err, gitSaid(stderr.String()))
	}
	if status != 0 {
		what := "git " + gitCommand(c.argv[1:])
		if lacked, ok := diedLacking(stderr.String()); status == 128 && ok {
			return "", fmt.Errorf("%s found %s missing: %s", what, lacked, gitSaid(stderr.String()))
		}
		return "", gitExited(what, status, stderr.String())
	}
	return out, nil
}

func gitCommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-c":
			i++
		case !strings.HasPrefix(args[i], "-"):
			return args[i]
		}
	}
	return ""
}

func gitExited(what string, status int, stderr string) error {
	return fmt.Errorf("%s exited %d: %s", what, status, gitSaid(stderr))
}

const gitErrorBytes = 4096

func gitSaid(stderr string) string {
	said, cut := redact.Tail(strings.TrimSpace(stderr), gitErrorBytes)
	if cut == 0 {
		return said
	}
	return fmt.Sprintf("(%d bytes left out) …%s", cut, said)
}

var promisorLacked = func() *regexp.Regexp {
	var forms []string
	for _, format := range []string{commitid.SHA1, commitid.SHA256} {
		if width, ok := commitid.HexLength(format); ok {
			forms = append(forms, fmt.Sprintf("[0-9a-f]{%d}", width))
		}
	}
	return regexp.MustCompile(`(?m)^fatal: could not fetch (` + strings.Join(forms, "|") + `) from promisor remote$`)
}()

func diedLacking(stderr string) (id string, ok bool) {
	lines := promisorLacked.FindAllStringSubmatch(stderr, 2)
	if len(lines) != 1 {
		return "", false
	}
	return lines[0][1], true
}
