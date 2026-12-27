package pidurabletrial

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/pflag"
)

const trialIssue = "LEGION-9"

const dispatchHelp = `Usage: dispatch read --issue <key>
       dispatch comment --issue <key> --body <text> [--reply-to <comment id>]

read shows an issue with its description and comments.
comment adds a comment to an issue. --body-file - reads the text from stdin.
`

func runDispatch(ctx context.Context, to *destination, args []string, stdin io.Reader, out io.Writer) error {
	if slices.Contains(args, "--help") {
		_, err := io.WriteString(out, dispatchHelp)
		return err
	}
	flags := pflag.NewFlagSet("dispatch", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	issue := flags.String("issue", "", "")
	ref := flags.String("ref", "", "")
	body := flags.String("body", "", "")
	bodyFile := flags.String("body-file", "", "")
	replyTo := flags.String("reply-to", "", "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	words := flags.Args()
	if len(words) == 0 {
		return errors.New("name a command: read or comment")
	}
	named := *issue
	if named == "" && *ref != "" {
		named, _, _ = strings.Cut(strings.TrimPrefix(*ref, "dispatch://"), "/")
	}
	if named == "" && len(words) > 1 {
		named = words[1]
	}
	if named != trialIssue {
		return fmt.Errorf("no issue %q", named)
	}
	switch words[0] {
	case "read":
		return readIssue(ctx, to, out)
	case "comment":
		text := *body
		if *bodyFile != "" {
			var err error
			if text, err = readText(*bodyFile, stdin); err != nil {
				return err
			}
		}
		if strings.TrimSpace(text) == "" {
			return errors.New("comment needs --body")
		}
		key := trialIssue
		if *replyTo != "" {
			key += "/comment/" + *replyTo
		}
		posted, err := to.post(ctx, effectDispatchComment, key, text)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Comment %s posted on %s: %s\n", posted.ID, trialIssue, posted.URL)
		return err
	default:
		return fmt.Errorf("this Dispatch serves no `dispatch %s`", words[0])
	}
}

func readIssue(ctx context.Context, to *destination, out io.Writer) error {
	comments, err := to.list(ctx, effectDispatchComment)
	if err != nil {
		return err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s: %s\nStatus: %s\nPull request: %s\n\n%s\n\nComments: %d\n", trialIssue, prTitle, issueStatus, prURL, prBody, len(comments))
	for _, comment := range comments {
		fmt.Fprintf(&text, "\n%s:\n%s\n", comment.ID, comment.Body)
	}
	_, err = io.WriteString(out, text.String())
	return err
}
