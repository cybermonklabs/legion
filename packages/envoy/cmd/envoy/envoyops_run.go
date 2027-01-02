package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/spf13/cobra"
)

func newOps(cmd *cobra.Command) (*envoyops.Ops, error) {
	ops, err := envoyops.New(envoyops.Config{
		Lookup:        settings.Lookup,
		Ancestry:      processAncestry(),
		UserAgent:     clikit.UserAgent(cmd, cmd.Root().Version),
		SocketTimeout: socketTimeout(),
		Detect:        detect(),
		Transport:     listenerTransport(),
	})
	if err != nil {
		return nil, opsFailure(err)
	}
	return ops, nil
}

func emit(cmd *cobra.Command, kind clikit.Kind, body []byte, text string) error {
	return leafOutput(cmd).Write(cmd.OutOrStdout(), kind, body, text)
}

func emitValue(cmd *cobra.Command, kind clikit.Kind, value any, text string) error {
	body, err := json.Marshal(value)
	if err != nil {
		return clikit.Failure(clikit.Problem{Code: "INVALID_ANSWER", Detail: "The result could not be encoded."})
	}
	return emit(cmd, kind, append(body, '\n'), text)
}

func storedText(answer []byte, target string) string {
	var kept struct {
		EventID   string `json:"event_id"`
		KeptUntil int64  `json:"kept_until"`
	}
	_ = json.Unmarshal(answer, &kept)
	what, until := "the message", ""
	if kept.EventID != "" {
		what = kept.EventID
	}
	if kept.KeptUntil > 0 {
		until = " until " + time.UnixMilli(kept.KeptUntil).UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("Stored %s for %s: no live session took it, and the listener keeps it%s\n", what, target, until)
}

func opsFailure(err error) error {
	var command *clikit.CommandError
	if errors.As(err, &command) {
		return command
	}
	problem := envoyops.Problem(err)
	if problem.Applied == clikit.AppliedUnknown {
		return clikit.UnknownOutcome(outcomeUnknown, problem)
	}
	return clikit.Failure(problem)
}

var keyPattern = regexp.MustCompile(contracts.IdempotencyKeyPattern)

func idempotencyKey(cmd *cobra.Command) (string, error) {
	key, _ := cmd.Flags().GetString("idempotency-key")
	if cmd.Flags().Changed("idempotency-key") && !keyPattern.MatchString(key) {
		return "", clikit.Usage("--idempotency-key must match " + contracts.IdempotencyKeyPattern + ".")
	}
	return key, nil
}

func invocationID(cmd *cobra.Command) (string, error) {
	id, _ := cmd.Flags().GetString("invocation-id")
	if !cmd.Flags().Changed("invocation-id") {
		return "", nil
	}
	if _, err := uuid.Parse(id); err != nil {
		return "", clikit.Usage("--invocation-id must be a UUID.")
	}
	return id, nil
}

func messageText(cmd *cobra.Command, ops *envoyops.Ops) (string, error) {
	if cmd.Flags().Changed("message") {
		if err := refuseInlineBody(ops); err != nil {
			return "", err
		}
		text, _ := cmd.Flags().GetString("message")
		return text, nil
	}
	path, _ := cmd.Flags().GetString("message-file")
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(cmd.InOrStdin())
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return "", clikit.Usage(fmt.Sprintf("--message-file %s could not be read: %v.", path, err))
	}
	return string(data), nil
}

func refuseInlineBody(ops *envoyops.Ops) error {
	if detection := ops.Detection(); detection.Agent {
		return clikit.Usage("Use --message-file PATH or --message-file - inside an agent session; the shell can expand an inline --message body before Envoy sees it (" + detection.Reason + ").")
	}
	return nil
}

func sessionFilter(cmd *cobra.Command) envoyops.SessionFilter {
	var filter envoyops.SessionFilter
	filter.Machine, _ = cmd.Flags().GetString("machine")
	filter.Dir, _ = cmd.Flags().GetString("dir")
	filter.Title, _ = cmd.Flags().GetString("title")
	filter.Subagents, _ = cmd.Flags().GetBool("subagents")
	filter.Untitled, _ = cmd.Flags().GetBool("untitled")
	return filter
}

func sessionLines(items []listenerwire.SessionInfo) string {
	var text strings.Builder
	for _, item := range items {
		fmt.Fprintf(&text, "%s\t%s\t%s\t%s\t%s\n", item.SessionID, item.State, item.MachineID, item.Dir, item.Title)
	}
	return text.String()
}

func sessionCompletion() cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
		var proxy *url.URL
		request := func(ctx context.Context, _ string) (*http.Request, error) {
			ops, err := envoyops.New(envoyops.Config{Lookup: settings.Lookup, Ancestry: processAncestry(), Detect: detect(), UserAgent: clikit.UserAgent(cmd, cmd.Root().Version)})
			if err != nil {
				return nil, err
			}
			var read *http.Request
			read, proxy, err = ops.CompletionRequest(ctx)
			return read, err
		}
		transport := listenerclient.Transport(nil)
		transport.Proxy = func(*http.Request) (*url.URL, error) { return proxy, nil }
		return clikit.CompleteRead(&settings, &http.Client{Transport: transport}, request, completionIDs)(cmd, args, prefix)
	}
}

func completionIDs(body []byte) ([]string, error) {
	var items []listenerwire.SessionInfo
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if item.SessionID != "" {
			ids = append(ids, item.SessionID)
		}
	}
	return ids, nil
}

type answerText struct{ strings.Builder }

func (t *answerText) line(text string) { t.WriteString(text + "\n") }

func (t *answerText) field(name, value string) {
	if value != "" {
		t.line(name + ": " + value)
	}
}

func (t *answerText) list(name string, values []string) {
	for _, value := range values {
		t.line(name + ": " + value)
	}
}
