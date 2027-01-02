package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const carrySideQuestionsUsage = `usage: envoy-dispatch carry-side-questions
Run after a way back to an earlier release, with the Dispatch API's DATABASE_URL and ENVOY_URL, and
ENVOY_ACCOUNT_TOKEN_FILE or ENVOY_ACCOUNT_GOOGLE_AUDIENCE. It sends each side question this release
owes, one it committed with a copy of its writer and question that no send has settled, on the send
route of the earlier release's listener before the question's intent day ends, to the writer and with
that copy's text, even where the earlier release's sweep settled it. The earlier release takes an
answer on the reply route only in the first 60 seconds after the question, so the text it sends ends
with the comment route of the definition's document, or of the ask's issue where the ask has no
document, on which the recipient posts its answer. It sends nothing to a writer session that holds a
controller role, and reads that session's roles again after each send. It prints one line per
question: delivered; kept (the listener kept the copy, which is no receipt, or answered 200 to a later
send of a question whose copy it kept, with or without a duplicate mark, which is no delivery either; the question
stays owed, the next run lists it again, and the line names the recipient and the question's deadline,
its creation plus 24 hours in RFC 3339 UTC); expired (a kept question whose deadline passed with no
take proven, where the earlier listener's record of the writer session, read past the deadline, is not
live and last saw it more than 15 minutes before its copy was first kept; settled unsent as this
release's forward path expires an untaken kept copy, listed once, and the line prints that proof);
gone (the listener knows no registration of the writer session)
or controller (the writer session holds a controller role), each settled unsent as this release's
forward path settles it, with that rule's file and line; unproven (the listener took it, and the
roles read after the send show or cannot rule out a controller role; the next run lists it again
until a run proves it delivered, controller or gone, or its intent day ends; and a kept question past
its deadline with no such proof, which stays unproven in every later run); or owed (any other failed
send, whatever the earlier release's listener answered, or no answer route; the question stays
owed). A line "definition <id>: answer route: <route>" follows each question that has a route, and a
line "definition <id>: envelope <id>, duplicate <true|false>" follows each listener answer that names
an envelope. A line "definition <id>: dedupe key agent.<writer>.definition:<id>" follows each
question it sent, whether or not the listener's answer arrived. That key names the question, not the
publisher: the earlier release's API sends the same key, and a role handover replaces it with a
takeover key. Only an envelope line from an answer with duplicate false names this carrier's copy,
and only that envelope id survives a handover. An answer with duplicate true that names no copy this
carrier stored is unproven. Any other unsent settle is counted as unsent. Exit 0: every question it found was delivered, gone, controller or expired. Exit 3: a
question was kept, unproven, stays owed or was settled unsent otherwise; run it again.
Exit 1: the database could not be read or written. Exit 2: usage.
`

func carrySideQuestions(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	const name = "carry-side-questions"
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, carrySideQuestionsUsage)
		return 0
	} else if err != nil || flags.NArg() != 0 {
		fmt.Fprint(errOut, carrySideQuestionsUsage)
		return 2
	}
	databaseURL := strings.TrimSpace(env.get(store.DSNSetting))
	if databaseURL == "" {
		fmt.Fprintln(errOut, name, "requires DATABASE_URL")
		return 2
	}
	envoyURL, err := httpURLSetting("ENVOY_URL", "the Envoy listener's URL", cmp.Or(strings.TrimSpace(env.get("ENVOY_URL")), defaultEnvoyURL))
	if err != nil {
		fmt.Fprintln(errOut, name+":", err)
		return 2
	}
	tokenFile, audience := strings.TrimSpace(env.get("ENVOY_ACCOUNT_TOKEN_FILE")), strings.TrimSpace(env.get("ENVOY_ACCOUNT_GOOGLE_AUDIENCE"))
	var identity dispatchenvoy.Option
	switch {
	case tokenFile != "" && audience == "":
		identity = dispatchenvoy.WithAccountTokenFile(tokenFile)
	case audience != "" && tokenFile == "":
		identity = dispatchenvoy.WithGoogleIdentity(audience)
	default:
		fmt.Fprintln(errOut, name, "requires one of ENVOY_ACCOUNT_TOKEN_FILE and ENVOY_ACCOUNT_GOOGLE_AUDIENCE")
		return 2
	}
	database, err := store.Open(ctx, databaseURL, store.WithPoolSizes(store.PoolSizes{Shared: new(3 + store.IndexBuildConnections)}))
	if err != nil {
		fmt.Fprintln(errOut, name, "could not open the Dispatch database")
		return 1
	}
	defer database.Pool.Close()
	server := &core.Server{Deps: core.Deps{Store: database, Envoy: dispatchenvoy.New(envoyURL, identity)}}
	carried, err := graphkit.Of(server).CarryOwedSideQuestions(ctx)
	answers := make(map[string]int)
	for _, one := range carried {
		answers[one.Answer]++
		line := fmt.Sprintf("definition %s: session %s: %s", one.Definition, one.Session, one.Answer)
		if one.Error != "" {
			line += ": " + one.Error
		}
		if one.Rule != "" {
			line += "; rule: " + one.Rule
		}
		if one.Answer == "kept" || one.Answer == "expired" || one.Answer == "unproven" {
			line += "; deadline " + one.Deadline.UTC().Format(time.RFC3339)
		}
		fmt.Fprintln(out, line)
		if one.Route != "" {
			fmt.Fprintf(out, "definition %s: answer route: %s\n", one.Definition, one.Route)
		}
		if one.EnvelopeID != "" {
			fmt.Fprintf(out, "definition %s: envelope %s, duplicate %t\n", one.Definition, one.EnvelopeID, one.Duplicate)
		}
		if one.DedupeKey != "" {
			fmt.Fprintf(out, "definition %s: dedupe key %s\n", one.Definition, one.DedupeKey)
		}
	}
	fmt.Fprintf(out, "%s: %d side questions owed after the way back: delivered %d, kept %d, owed %d, unsent %d, gone %d, controller %d, unproven %d, expired %d\n",
		name, len(carried), answers["delivered"], answers["kept"], answers["owed"], answers["unsent"], answers["gone"],
		answers["controller"], answers["unproven"], answers["expired"])
	if err != nil {
		fmt.Fprintln(errOut, name+":", err)
		return 1
	}
	if answers["delivered"]+answers["gone"]+answers["controller"]+answers["expired"] != len(carried) {
		return 3
	}
	return 0
}
