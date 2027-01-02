package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
)

const (
	leakCheckTextUsage        = "usage: legion leak-check text <kind>  (the text on standard input, <kind> what a refusal calls the write)"
	leakCheckCredentialsUsage = "usage: legion leak-check credentials <kind>  (the text on standard input, <kind> what a refusal calls the write; gitleaks' default rule set, its global true/false/null regex and curl-auth-user's placeholder, variable and placeholder-pair regexes anchored, and a rule for Dispatch's agent token, with the allowlists of a Dispatch document token, a personal token's id (\"token_id\":\"<uuid>\") and an SSH key's fingerprint (key SHA256:<43 base64>); a refusal ends with the line `rules: <id>,<id>`; a short or low-entropy password, or one that holds a common word such as admin, is not refused, since gitleaks' generic-api-key skips it by its length and entropy bounds and its stopwords)"
)

var leakCheckStdin io.Reader = os.Stdin

func newLeakCheckCommand(stderr io.Writer) *cobra.Command {
	return clicmd.Group(&cobra.Command{
		Use:    "leak-check",
		Short:  "run the leak guard over a write the shell is about to make: the rule file's port test runs its text form, and the rebuild tool's stage runs its credentials form (never a person)",
		Hidden: true,
	},
		leakCheckCommand("text <kind>", 1, leakCheckTextUsage, "check a text about to be published", runLeakCheckText, stderr),
		leakCheckCommand("credentials <kind>", 1, leakCheckCredentialsUsage, "check a text for credentials and private keys alone, by gitleaks' default rules and a rule for Dispatch's agent token", runLeakCheckCredentials, stderr),
	)
}

func leakCheckCommand(use string, words int, usage, short string, do func(ctx context.Context, args []string, stderr io.Writer) int, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:    use,
		Short:  short,
		Hidden: true,
		RunE: clicmd.Runs(func(ctx context.Context, args []string) int {
			if len(args) != words {
				fmt.Fprintln(stderr, usage)
				return leakguard.StatusSetupFailure
			}
			guarded, stop := hangupCancels(ctx)
			defer stop()
			return do(guarded, args, stderr)
		}),
	}
}

func runLeakCheckText(ctx context.Context, args []string, stderr io.Writer) int {
	kind := args[0]
	text, err := io.ReadAll(leakCheckStdin)
	if err != nil {
		return leakCheckReport(ctx, stderr, kind, &leakguard.SetupFailure{What: kind, Why: "the text could not be read", Err: err})
	}
	guard := leakguard.New(leakguardOptions(leakguard.Options{}))
	return leakCheckReport(ctx, stderr, kind, guard.Text(ctx, leakguard.TextRequest{Text: string(text)}))
}

func runLeakCheckCredentials(ctx context.Context, args []string, stderr io.Writer) int {
	kind := args[0]
	text, err := io.ReadAll(leakCheckStdin)
	if err != nil {
		return leakCheckReport(ctx, stderr, kind, &leakguard.SetupFailure{What: kind, Why: "the text could not be read", Err: err})
	}
	return leakCheckReport(ctx, stderr, kind, leakguard.CheckCredentials(ctx, kind, string(text)))
}

func leakCheckReport(ctx context.Context, stderr io.Writer, what string, err error) int {
	if status, ok := signalled(ctx); ok {
		return status
	}
	if err == nil {
		return leakguard.StatusClean
	}
	var refusal *leakguard.Refusal
	if errors.As(err, &refusal) {
		refusal.What = cmp.Or(what, refusal.What)
		fmt.Fprintln(stderr, refusal.Error())
		return leakguard.StatusRefused
	}
	var setup *leakguard.SetupFailure
	if errors.As(err, &setup) {
		setup.What = cmp.Or(what, setup.What)
		fmt.Fprintln(stderr, setup.Error())
		return leakguard.StatusSetupFailure
	}
	fmt.Fprintln(stderr, (&leakguard.SetupFailure{
		What: cmp.Or(what, "the write"),
		Why:  "the guard answered with neither a refusal nor a setup failure",
		Err:  err,
	}).Error())
	return leakguard.StatusSetupFailure
}
