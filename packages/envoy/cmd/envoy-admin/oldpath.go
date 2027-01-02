package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live"
	"github.com/sjawhar/envoy/natscred"
)

const oldPathUsage = `usage: envoy-admin session end <session> --reason <text> [flags]
       envoy-admin old-path resume [flags]
  --sign-in-url <url>     The sign-in service's URL (required).
  --token-file <path>     The operator's platform identity token (required).
  session end also takes:
  --reason <text>         Who decided it and why, for the service's log (required).

Session end is for a session that is left on the old path and that nobody moves:
it keeps the stack's old path from ending. Its topics and its unread mail go with
it, so tell its person first. No connection gives it the old path again. At its
next connection it gets the native path where its program can run it and the
stack gives that to new sessions. A session whose program can run the native path
is better moved, with "envoy-admin session move".
Old-path resume takes back that the stack's old path has ended. Set
BROKER_NATS_SESSION_PROFILES to legacy,native on every copy first: the next start
with native ends the old path again.
After an uncertain answer, send the same command again.
Exit codes: 0 done, 1 refused, 2 usage, 75 no answer that counts.
`

func endSession(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	session, args := leadingSession(args)
	return askOperator(ctx, "session end", args, stdout, stderr, func(flags *flag.FlagSet) (func(context.Context, live.Operator) error, string) {
		if session == "" && flags.NArg() == 1 {
			session = flags.Arg(0)
		} else if flags.NArg() != 0 || session == "" {
			return nil, "name exactly one session"
		}
		if strings.ContainsFunc(session, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return nil, "name one valid session id"
		}
		reason := strings.TrimSpace(flags.Lookup("reason").Value.String())
		if reason == "" {
			return nil, "--reason is required"
		}
		return func(ctx context.Context, operator live.Operator) error {
			since, err := operator.EndSession(ctx, session, reason)
			if err == nil {
				fmt.Fprintf(stdout, "ended: %s has been off the old path since %s, and no connection gives it back.\n", session, since.Format(time.RFC3339))
			}
			return err
		}, ""
	})
}

func oldPath(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	action, args := leadingSession(args)
	return askOperator(ctx, "old-path", args, stdout, stderr, func(flags *flag.FlagSet) (func(context.Context, live.Operator) error, string) {
		if action != "resume" || flags.NArg() != 0 || flags.Lookup("reason").Value.String() != "" {
			return nil, "old-path takes resume, and no --reason"
		}
		return func(ctx context.Context, operator live.Operator) error {
			by, at, err := operator.ResumeOldPath(ctx)
			switch {
			case err != nil:
				return err
			case by == "":
				fmt.Fprintln(stdout, "the old path goes on: it has never ended on this stack.")
			default:
				fmt.Fprintf(stdout, "the old path goes on: %s took its end back at %s.\n", by, at.Format(time.RFC3339))
			}
			return nil
		}, ""
	})
}

func askOperator(ctx context.Context, command string, args []string, stdout, stderr io.Writer, read func(*flag.FlagSet) (func(context.Context, live.Operator) error, string)) int {
	wrong := func(message string) int {
		fmt.Fprintf(stderr, "envoy-admin: %s\n%s", message, oldPathUsage)
		return sessionmove.ExitUsage
	}
	flags := flag.NewFlagSet("envoy-admin "+command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	signInURL := flags.String("sign-in-url", "", "the sign-in service's URL")
	tokenFile := flags.String("token-file", "", "the operator's token file")
	flags.String("reason", "", "who decided it and why")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, oldPathUsage)
			return sessionmove.ExitDone
		}
		return wrong("a flag or its value cannot be read")
	}
	ask, why := read(flags)
	if why != "" {
		return wrong(why)
	}
	if *signInURL == "" || *tokenFile == "" {
		return wrong("--sign-in-url and --token-file are required")
	}
	token := natscred.ServiceFile(*tokenFile, "--token-file")
	operator, err := live.NewOperator(*signInURL, token)
	if err != nil {
		return wrong("--sign-in-url: " + err.Error())
	}
	if _, err := token.Read(); err != nil {
		return wrong(err.Error())
	}
	var refused *sessionmove.Refused
	switch err := ask(ctx, operator); {
	case err == nil:
		return sessionmove.ExitDone
	case errors.As(err, &refused):
		fmt.Fprintln(stdout, refusedText(*refused))
		return sessionmove.ExitRefused
	default:
		fmt.Fprintf(stdout, "no answer that counts: %v. Send the same command again.\n", err)
		return sessionmove.ExitOpen
	}
}

func refusedText(refused sessionmove.Refused) string {
	text, known := map[string]string{
		"other_path":        "the session is not on the old path",
		"no_path":           "the sign-in service stores no path for the session, so there is nothing to end",
		"setting_is_native": "BROKER_NATS_SESSION_PROFILES is native on the copy that answered. Set it to legacy,native on every copy first",
		"not_operator":      "the login of this command is not the operator's",
		"service_ended":     "an operator has ended this pod, or the tokens of its account up to this one",
		"invalid":           "the sign-in service does not accept the request of this command",
	}[refused.Code]
	if !known {
		text = "the sign-in service refused the request with a word that this command does not know"
	}
	if refused.Path != "" {
		text += ". Its path is " + refused.Path
	}
	return "refused: " + refused.Code + ": " + text + "."
}
