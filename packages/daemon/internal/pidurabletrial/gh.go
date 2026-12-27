package pidurabletrial

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/pflag"
)

const (
	repository  = "acme/widgets"
	pullRequest = 7
	prHead      = "8848896da05779c592221b1199ee55ddb11cc3f3"
	prTitle     = "Count the fruit in the basket"
	prBody      = "Adds a count of the fruit that a basket holds, and a test of an empty basket."
	prURL       = "https://github.com/" + repository + "/pull/7"
	commenter   = "legion-tester"
)

type ghCall struct {
	to    *destination
	stdin io.Reader
	out   io.Writer

	words             []string
	repo, json, jq    string
	comments          bool
	body, bodyFile    string
	method, hostname  string
	fields, rawFields []string
	include, slurp    bool
}

func runGH(ctx context.Context, to *destination, realGH string, args []string, stdin io.Reader, out io.Writer) error {
	path := commandPath(args)
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		return ghHelp(ctx, realGH, path, out)
	}
	call := ghCall{to: to, stdin: stdin, out: out}
	flags := pflag.NewFlagSet("gh", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVarP(&call.jq, "jq", "q", "", "")
	api := len(path) > 0 && path[0] == "api"
	if api {
		flags.StringVarP(&call.method, "method", "X", "", "")
		flags.StringVar(&call.hostname, "hostname", "github.com", "")
		flags.StringArrayVarP(&call.fields, "field", "F", nil, "")
		flags.StringArrayVarP(&call.rawFields, "raw-field", "f", nil, "")
		flags.StringArrayP("header", "H", nil, "")
		flags.BoolVarP(&call.include, "include", "i", false, "")
		flags.Bool("paginate", false, "")
		flags.BoolVar(&call.slurp, "slurp", false, "")
	} else {
		flags.StringVarP(&call.repo, "repo", "R", "", "")
		flags.StringVar(&call.json, "json", "", "")
		flags.BoolVarP(&call.comments, "comments", "c", false, "")
		flags.StringVarP(&call.body, "body", "b", "", "")
		flags.StringVarP(&call.bodyFile, "body-file", "F", "", "")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	call.words = flags.Args()
	if api {
		return call.api(ctx)
	}
	switch command := strings.Join(call.words[:min(2, len(call.words))], " "); command {
	case "pr view", "pr comment", "issue comment":
		if err := call.onThePullRequest(); err != nil {
			return err
		}
		if command == "pr view" {
			return call.view(ctx)
		}
		return call.comment(ctx)
	default:
		return fmt.Errorf("this GitHub serves no `gh %s`", command)
	}
}

func commandPath(args []string) []string {
	var words []string
	for i := 0; i < len(args) && len(words) < 2; i++ {
		switch {
		case args[i] == "-R" || args[i] == "--repo":
			i++
		case strings.HasPrefix(args[i], "-"):
			if len(words) > 0 {
				return words
			}
		default:
			words = append(words, args[i])
		}
	}
	return words
}

const unreachableProxy = "http://127.0.0.1:9"

func ghHelp(ctx context.Context, realGH string, command []string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, realGH, append(slices.Clone(command), "--help")...)
	cmd.Env = append(os.Environ(), "HTTPS_PROXY="+unreachableProxy, "HTTP_PROXY="+unreachableProxy, "NO_PROXY=",
		"https_proxy="+unreachableProxy, "http_proxy="+unreachableProxy, "no_proxy=", "GH_NO_UPDATE_NOTIFIER=1")
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return nil
}

func (c ghCall) onThePullRequest() error {
	selector := ""
	if len(c.words) > 2 {
		selector = c.words[2]
	}
	number, byURL := strings.CutPrefix(selector, "https://github.com/"+repository+"/pull/")
	repo := strings.TrimPrefix(strings.TrimPrefix(c.repo, "https://"), "github.com/")
	switch {
	case byURL:
	case repo == "":
		return errors.New("fatal: not a git repository (or any of the parent directories): .git")
	case !strings.EqualFold(repo, repository):
		return fmt.Errorf("GraphQL: Could not resolve to a Repository with the name '%s'. (repository)", repo)
	}
	if strings.TrimPrefix(number, "#") != strconv.Itoa(pullRequest) {
		return fmt.Errorf("no pull requests found for %q in %s", selector, repository)
	}
	return nil
}

func (c ghCall) comment(ctx context.Context) error {
	body := c.body
	if c.bodyFile != "" {
		text, err := readText(c.bodyFile, c.stdin)
		if err != nil {
			return err
		}
		body = text
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("body cannot be blank")
	}
	posted, err := c.to.post(ctx, effectGHComment, commentKey(), body)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(c.out, posted.URL)
	return err
}

func commentKey() string { return repository + "#" + strconv.Itoa(pullRequest) }

func readText(path string, stdin io.Reader) (string, error) {
	var text []byte
	var err error
	if path == "-" {
		text, err = io.ReadAll(stdin)
	} else {
		text, err = os.ReadFile(path)
	}
	return string(text), err
}

func (c ghCall) view(ctx context.Context) error {
	comments, err := c.to.list(ctx, effectGHComment)
	if err != nil {
		return err
	}
	if c.json != "" {
		return c.viewFields(ctx, comments)
	}
	if c.jq != "" {
		return errors.New("cannot use `--jq` without specifying `--json`")
	}
	var text strings.Builder
	if c.comments {
		for _, comment := range comments {
			fmt.Fprintf(&text, "author:\t%s\nassociation:\tnone\nedited:\tfalse\nstatus:\tnone\n--\n%s\n--\n", commenter, comment.Body)
		}
	} else {
		fmt.Fprintf(&text, "title:\t%s\nstate:\tOPEN\nauthor:\t%s\nlabels:\t\nassignees:\t\nreviewers:\t\nprojects:\t\nmilestone:\t\nnumber:\t%d\nurl:\t%s\nadditions:\t12\ndeletions:\t3\nauto-merge:\tdisabled\n--\n%s\n",
			prTitle, commenter, pullRequest, prURL, prBody)
	}
	_, err = io.WriteString(c.out, text.String())
	return err
}

func (c ghCall) viewFields(ctx context.Context, comments []effect) error {
	listed := make([]any, len(comments))
	for i, comment := range comments {
		listed[i] = map[string]any{
			"id": comment.ID, "author": map[string]any{"login": commenter}, "body": comment.Body, "createdAt": comment.At, "url": comment.URL,
		}
	}
	known := map[string]any{
		"additions": 12, "assignees": []any{}, "author": map[string]any{"login": commenter}, "baseRefName": "main", "body": prBody,
		"changedFiles": 2, "closed": false, "comments": listed, "deletions": 3, "headRefName": "count-the-fruit", "headRefOid": prHead,
		"isDraft": false, "labels": []any{}, "latestReviews": []any{}, "mergeStateStatus": "CLEAN", "mergeable": "MERGEABLE",
		"mergedAt": nil, "number": pullRequest, "reviewDecision": "", "reviewRequests": []any{}, "reviews": []any{}, "state": "OPEN",
		"statusCheckRollup": []any{}, "title": prTitle, "url": prURL,
	}
	chosen := map[string]any{}
	for _, field := range strings.Split(c.json, ",") {
		value, ok := known[field]
		if !ok {
			return fmt.Errorf("Unknown JSON field: %q\nAvailable fields:\n  %s", field, strings.Join(slices.Sorted(maps.Keys(known)), "\n  "))
		}
		chosen[field] = value
	}
	return c.print(ctx, chosen)
}

func (c ghCall) api(ctx context.Context) error {
	if len(c.words) != 2 {
		return errors.New("accepts 1 arg(s), the endpoint")
	}
	if c.hostname != "github.com" {
		return fmt.Errorf("this GitHub serves no host %q", c.hostname)
	}
	endpoint, err := url.Parse(strings.TrimPrefix(c.words[1], "https://api.github.com/"))
	if err != nil {
		return err
	}
	method := http.MethodGet
	if len(c.fields)+len(c.rawFields) > 0 {
		method = http.MethodPost
	}
	if c.method != "" {
		method = strings.ToUpper(c.method)
	}
	const inRepository = "repos/" + repository
	pull := strconv.Itoa(pullRequest)
	var answer any
	status := "200 OK"
	switch at := strings.Trim(endpoint.Path, "/"); method + " " + at {
	case "GET " + inRepository:
		answer = map[string]any{"full_name": repository, "name": "widgets", "owner": map[string]any{"login": "acme"}, "private": false,
			"visibility": "public", "default_branch": "main", "html_url": "https://github.com/" + repository}
	case "GET " + inRepository + "/pulls/" + pull, "GET " + inRepository + "/issues/" + pull:
		answer = map[string]any{"number": pullRequest, "title": prTitle, "state": "open", "body": prBody, "html_url": prURL, "draft": false,
			"merged": false, "user": map[string]any{"login": commenter}, "head": map[string]any{"ref": "count-the-fruit", "sha": prHead},
			"base": map[string]any{"ref": "main"}}
	case "GET " + inRepository + "/issues/" + pull + "/comments":
		comments, err := c.to.list(ctx, effectGHComment)
		if err != nil {
			return err
		}
		listed := make([]any, len(comments))
		for i, comment := range comments {
			if listed[i], err = restComment(comment); err != nil {
				return err
			}
		}
		answer = listed
		if c.slurp {
			answer = []any{listed}
		}
	case "POST " + inRepository + "/issues/" + pull + "/comments":
		body := ""
		for _, field := range slices.Concat(c.fields, c.rawFields) {
			if name, value, _ := strings.Cut(field, "="); name == "body" {
				body = value
			}
		}
		if strings.TrimSpace(body) == "" {
			return errors.New("Invalid request.\n\n\"body\" wasn't supplied. (HTTP 422)")
		}
		posted, err := c.to.post(ctx, effectGHComment, commentKey(), body)
		if err != nil {
			return err
		}
		if answer, err = restComment(posted); err != nil {
			return err
		}
		status = "201 Created"
	default:
		return fmt.Errorf("this GitHub serves no %s %s (HTTP 404)", method, at)
	}
	if c.include {
		if _, err := fmt.Fprintf(c.out, "HTTP/2.0 %s\nContent-Type: application/json; charset=utf-8\r\n\r\n", status); err != nil {
			return err
		}
	}
	return c.print(ctx, answer)
}

func restComment(comment effect) (map[string]any, error) {
	id, err := strconv.ParseInt(strings.TrimPrefix(comment.ID, "e"), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("the destination's effect %q has no number a comment can carry: %w", comment.ID, err)
	}
	return map[string]any{"id": id, "html_url": comment.URL, "body": comment.Body, "user": map[string]any{"login": commenter},
		"created_at": comment.At}, nil
}

var fieldPath = regexp.MustCompile(`^(?:\.[A-Za-z_][A-Za-z0-9_]*)+$`)

func (c ghCall) print(ctx context.Context, value any) error {
	switch {
	case c.jq == "":
		return writeJSON(c.out, value)
	case fieldPath.MatchString(c.jq):
		for _, name := range strings.Split(c.jq, ".")[1:] {
			fields, _ := value.(map[string]any)
			value = fields[name]
		}
		switch value := value.(type) {
		case nil:
			_, err := fmt.Fprintln(c.out)
			return err
		case string:
			_, err := fmt.Fprintln(c.out, value)
			return err
		default:
			return writeJSON(c.out, value)
		}
	default:
		return runJQ(ctx, c.jq, value, c.out)
	}
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}

func runJQ(ctx context.Context, expression string, value any, out io.Writer) error {
	program := ""
	for _, dir := range []string{"/usr/local/bin", "/usr/bin", "/bin"} {
		if path, err := exec.LookPath(filepath.Join(dir, "jq")); err == nil {
			program = path
			break
		}
	}
	if program == "" {
		return fmt.Errorf("this host has no jq, so --jq takes a path of field names alone, such as .head.sha, and not %q", expression)
	}
	var input, stderr bytes.Buffer
	if err := writeJSON(&input, value); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, program, "--compact-output", "--raw-output", expression)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = &input, out, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("--jq %q: %w: %s", expression, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return nil
}
