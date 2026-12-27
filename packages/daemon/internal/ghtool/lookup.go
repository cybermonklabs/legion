package ghtool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

var ErrNotAWrite = errors.New("posts no comment or review")

// ErrApprovalOutcomeUnknown means no committed daemon record proves the stopped approval.
var ErrApprovalOutcomeUnknown = errors.New("the daemon has no committed approval")

type Found struct {
	Exists bool
	URL    string
	ID     int64
}

func Lookup(ctx context.Context, a *Answer, seq int, bounds config.AnswerBounds) (Found, error) {
	recorded, ok, err := a.host.Calls.AnswerToolCall(ctx, a.question, seq)
	switch {
	case err != nil:
		return Found{}, err
	case !ok:
		return Found{}, fmt.Errorf("gh call %s.%d is not recorded", a.question, seq)
	case recorded.Result != nil:
		return Found{}, fmt.Errorf("gh call %s.%d has its result recorded; its outcome is known", a.question, seq)
	}
	if bounds.GHCall <= 0 {
		return Found{}, errors.New("the gh tool has no time bound (answers.bounds.gh_seconds), so it runs nothing")
	}
	ctx, cancel := context.WithTimeout(ctx, bounds.GHCall)
	defer cancel()
	// A stopped approval's outcome comes from the daemon's committed record, never from GitHub's
	// listing: a review GitHub holds that the daemon never committed is not a positive result.
	if a.host.SubmitApproval != nil {
		parsed, approval, err := stoppedApprovalArgs(recorded.Args, commandWords(recorded.Args))
		if err != nil {
			return Found{}, err
		}
		if approval {
			if a.host.LookupApproval == nil {
				return Found{}, errors.New("the daemon's recorded approval lookup is unavailable")
			}
			repo, number, _, err := namedTarget(parsed)
			pull, numberErr := strconv.Atoi(number)
			bodies := parsed.given("body")
			if err != nil || numberErr != nil || pull <= 0 || len(bodies) == 0 || len(parsed.positionals) != 3 {
				return Found{}, errors.New("the interrupted approval has no exact pull request and body in its record")
			}
			id, err := a.host.LookupApproval(ctx, a.agent, repo, pull, bodies[len(bodies)-1].value, recorded.StartedAt)
			if err != nil {
				return Found{}, err
			}
			if id == 0 {
				return Found{}, ErrApprovalOutcomeUnknown
			}
			return Found{Exists: true, ID: id, URL: fmt.Sprintf("https://github.com/%s/pull/%d#pullrequestreview-%d", repo, pull, id)}, nil
		}
	}
	limit := readLimit(bounds)
	place, err := a.placeOf(ctx, recorded.Args, limit)
	if err != nil {
		return Found{}, fmt.Errorf("gh call %s.%d: %w", a.question, seq, err)
	}
	argv := []string{"api", place.endpoint}
	if place.list {
		argv = append(argv, "--paginate", "--slurp")
	}
	out, err := a.read(ctx, lookupLine, argv, limit)
	if err != nil {
		return Found{}, fmt.Errorf("gh call %s.%d: read %s: %w", a.question, seq, place.endpoint, err)
	}
	items, err := decodeItems(out, place.list)
	if err != nil {
		return Found{}, fmt.Errorf("gh call %s.%d: read %s: %w", a.question, seq, place.endpoint, err)
	}
	key := a.question + "." + strconv.Itoa(seq)
	for _, item := range items {
		if answerKeys(item.Body)[key] {
			return Found{Exists: true, URL: item.HTMLURL, ID: item.ID}, nil
		}
	}
	return Found{}, nil
}

type place struct {
	endpoint string
	list     bool
}

var apiPlaces = []struct {
	method string
	path   *regexp.Regexp
	list   bool
}{
	{"POST", regexp.MustCompile(`^(repos/[^/]+/[^/]+/issues/[^/]+/comments)$`), true},
	{"PATCH", regexp.MustCompile(`^(repos/[^/]+/[^/]+/issues/comments/[^/]+)$`), false},
	{"POST", regexp.MustCompile(`^(repos/[^/]+/[^/]+/pulls/[^/]+/reviews)$`), true},
	{"PUT", regexp.MustCompile(`^(repos/[^/]+/[^/]+/pulls/[^/]+/reviews/[^/]+)$`), false},
	{"POST", regexp.MustCompile(`^(repos/[^/]+/[^/]+/pulls/[^/]+/reviews/[^/]+)/events$`), false},
	{"POST", regexp.MustCompile(`^(repos/[^/]+/[^/]+/pulls/[^/]+/comments)(/[^/]+/replies)?$`), true},
	{"PATCH", regexp.MustCompile(`^(repos/[^/]+/[^/]+/pulls/comments/[^/]+)$`), false},
	{"POST", regexp.MustCompile(`^(repos/[^/]+/[^/]+/commits/[^/]+/comments)$`), true},
	{"PATCH", regexp.MustCompile(`^(repos/[^/]+/[^/]+/comments/[^/]+)$`), false},
}

func (a *Answer) placeOf(ctx context.Context, argv []string, limit int) (place, error) {
	words := commandWords(argv)
	key := writeOf(words)
	spec, ok := writes[key]
	if !ok {
		return place{}, ErrNotAWrite
	}
	parsed, err := parseArgs(argv, spec, key)
	if err != nil {
		return place{}, err
	}
	if key == "api" {
		if len(parsed.positionals) < 2 {
			return place{}, errors.New("its gh api call names no endpoint")
		}
		endpoint := apiPath(parsed.positionals[1])
		method := apiMethod(parsed)
		for _, p := range apiPlaces {
			if m := p.path.FindStringSubmatchIndex(endpoint); m != nil && p.method == method {
				return place{endpoint: endpoint[m[2]:m[3]], list: p.list}, nil
			}
		}
		return place{}, ErrNotAWrite
	}
	if (key == "pr close" || key == "pr reopen") && len(parsed.given("comment")) == 0 {
		return place{}, ErrNotAWrite
	}
	repo, number, err := a.target(ctx, parsed, words[0] == "pr", limit)
	if err != nil {
		return place{}, err
	}
	if key == "pr review" {
		return place{endpoint: "repos/" + repo + "/pulls/" + number + "/reviews", list: true}, nil
	}
	return place{endpoint: "repos/" + repo + "/issues/" + number + "/comments", list: true}, nil
}

var githubIssueURL = regexp.MustCompile(`(?i)^https?://(?:www\.)?github\.com/([^/]+/[^/]+)/(?:pull|issues)/([0-9]+)`)

func (a *Answer) target(ctx context.Context, parsed parsedArgs, pr bool, limit int) (string, string, error) {
	repo, number, selector, err := namedTarget(parsed)
	if err != nil || number != "" {
		return repo, number, err
	}
	if !pr || selector == "" {
		return "", "", fmt.Errorf("its selector %q names no pull request or issue the gh tool can read", selector)
	}
	out, err := a.read(ctx, lookupLine, []string{"pr", "view", selector, "-R", repo, "--json", "number", "--jq", ".number"}, limit)
	if err != nil {
		return "", "", fmt.Errorf("read the pull request of %q in %s: %w", selector, repo, err)
	}
	number = strings.TrimSpace(string(out))
	if number == "" || strings.Trim(number, "0123456789") != "" {
		return "", "", fmt.Errorf("gh named %q as the pull request of %q in %s", number, selector, repo)
	}
	return repo, number, nil
}

func namedTarget(parsed parsedArgs) (repo, number, selector string, err error) {
	if len(parsed.positionals) > 2 {
		selector = parsed.positionals[2]
	}
	if given := parsed.given("repo"); len(given) > 0 {
		value := given[len(given)-1].value
		for _, prefix := range []string{"https://github.com/", "http://github.com/", "github.com/"} {
			if len(value) > len(prefix) && strings.EqualFold(value[:len(prefix)], prefix) {
				value = value[len(prefix):]
				break
			}
		}
		named, err := ghrepo.Parse("its -R", strings.TrimSuffix(value, "/"))
		if err != nil {
			return "", "", "", err
		}
		repo = named.String()
	}
	if m := githubIssueURL.FindStringSubmatch(selector); m != nil {
		named, err := ghrepo.Parse("its URL's repository", m[1])
		if err != nil {
			return "", "", "", err
		}
		return named.String(), m[2], selector, nil
	}
	if repo == "" {
		return "", "", "", errors.New("it names no repository, and gh resolves none from the answer's empty working directory")
	}
	if n := strings.TrimPrefix(selector, "#"); n != "" && strings.Trim(n, "0123456789") == "" {
		return repo, n, selector, nil
	}
	return repo, "", selector, nil
}

const (
	lookupLine   = "answers: gh lookup"
	headReadLine = "answers: gh head read"
)

func readLimit(bounds config.AnswerBounds) int {
	if bounds.GHCalls > 0 && bounds.GHOutputChars > math.MaxInt/bounds.GHCalls {
		return math.MaxInt
	}
	return bounds.GHOutputChars * bounds.GHCalls
}

func (a *Answer) read(ctx context.Context, line string, argv []string, limit int) ([]byte, error) {
	_, owner, dir, err := a.route(ctx, argv)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, a.host.GH, argv...)
	cmd.Env, cmd.Dir = a.env(dir), a.cwd
	procgroup.Configure(cmd)
	stdout, stderr := NewCappedOutput(limit), NewCappedOutput(limit)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	exit := -1
	if cmd.ProcessState != nil {
		exit = cmd.ProcessState.ExitCode()
	}
	a.host.Log.Info(line, "question", a.question, "issue", a.agent.Issue, "role", a.agent.Role,
		"app", string(a.app), "appID", a.agent.AppID, "owner", owner, "args", argv, "exit", exit)
	if err != nil {
		return nil, fmt.Errorf("gh %s: %v: %s", strings.Join(argv, " "), err, strings.TrimSpace(stderr.String()))
	}
	if stdout.chars > limit {
		return nil, fmt.Errorf("gh %s printed %d characters, past the %d a read of the daemon's own takes (answers.bounds.gh_output_chars times answers.bounds.gh_calls)",
			strings.Join(argv, " "), stdout.chars, limit)
	}
	return stdout.kept, nil
}

type item struct {
	ID      int64  `json:"id"`
	HTMLURL string `json:"html_url"`
	Body    string `json:"body"`
}

func decodeItems(out []byte, list bool) ([]item, error) {
	if !list {
		var one item
		if err := json.Unmarshal(out, &one); err != nil {
			return nil, fmt.Errorf("its answer is no comment or review: %w", err)
		}
		return []item{one}, nil
	}
	var pages [][]item
	if err := json.Unmarshal(out, &pages); err != nil {
		return nil, fmt.Errorf("its answer is no list of comments or reviews: %w", err)
	}
	return slices.Concat(pages...), nil
}

func answerKeys(body string) map[string]bool {
	keys := map[string]bool{}
	for rest := body; ; {
		at := strings.Index(rest, footerMarker)
		if at < 0 {
			return keys
		}
		rest = rest[at+len(footerMarker):]
		end := strings.Index(rest, "-->")
		if end < 0 {
			return keys
		}
		var footer struct {
			Answer string `json:"answer"`
		}
		if json.Unmarshal([]byte(rest[:end]), &footer) == nil && footer.Answer != "" {
			keys[footer.Answer] = true
		}
		rest = rest[end:]
	}
}
