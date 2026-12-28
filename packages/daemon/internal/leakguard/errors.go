package leakguard

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/termsafe"
)

type RefusedBy string

const (
	byRules           RefusedBy = "the deployment's private-name rules match it"
	bySharedCheck     RefusedBy = "the shared public leak check refused it"
	byCredentialRules RefusedBy = "the credential rules match it"
	byMovedRef        RefusedBy = "the source ref moved during the checks"
)

type Refusal struct {
	What  string
	By    RefusedBy
	Lines []string
}

func (r *Refusal) Error() string {
	var b strings.Builder
	b.WriteString("LEAK CHECK: refusing ")
	b.WriteString(shown(r.What))
	b.WriteString(": ")
	b.WriteString(string(r.By))
	for _, line := range r.Lines {
		b.WriteString("\n  ")
		b.WriteString(shown(line))
	}
	return b.String()
}

type SetupFailure struct {
	What string
	Why  string
	Err  error
}

func (f *SetupFailure) Error() string {
	message := "LEAK CHECK SETUP ERROR: " + shown(f.What) + ": " + shown(f.Why)
	if f.Err != nil {
		lines := strings.Split(f.Err.Error(), "\n")
		for i, line := range lines {
			lines[i] = shown(line)
		}
		message += ": " + strings.Join(lines, "\n")
	}
	return message
}

func (f *SetupFailure) Unwrap() error {
	return f.Err
}

type NotFound struct {
	What string
	Repo string
}

func (f *NotFound) Error() string {
	return shown(f.What) + ": " + notFoundText(f.Repo)
}

func notFoundText(repo string) string {
	return "GitHub answers 404 for " + repo + ", so the repository does not exist or this credential cannot read it"
}

func shown(s string) string {
	return termsafe.Escaped(redact.URLCredentials(s), 0)
}
