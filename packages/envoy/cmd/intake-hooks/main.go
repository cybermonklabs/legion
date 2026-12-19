// Command intake-hooks lists repository and organization webhooks that deliver
// to intake. It writes the hook list as JSON to stdout and the hook summary to stderr.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/intake/hooks"
)

func main() { os.Exit(run(os.Args[1:], os.Environ(), os.Stdout, os.Stderr)) }

func run(args, environ []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("intake-hooks", flag.ContinueOnError)
	flags.SetOutput(stderr)
	api := flags.String("api", "https://api.github.com", "GitHub REST API root")
	tokenEnv := flags.String("token-env", "GITHUB_TOKEN", "environment variable holding the lent token or proxy placeholder")
	relay := flags.String("relay", "", "relay delivery URL to keep (exact match)")
	receiver := flags.String("receiver", "", "receiver delivery URL to keep (exact match)")
	var repositories, organizations []string
	flags.Func("repo", "repository owner/name to read (repeatable)", func(value string) error {
		repositories = append(repositories, value)
		return nil
	})
	flags.Func("org", "organization to read (repeatable)", func(value string) error {
		organizations = append(organizations, value)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || len(repositories)+len(organizations) == 0 || (*relay == "" && *receiver == "") {
		fmt.Fprintln(stderr, "usage: intake-hooks [-api URL] [-token-env NAME] -repo owner/name ... -org owner ... -relay URL -receiver URL")
		fmt.Fprintln(stderr, "At least one repository or organization and one delivery URL are required.")
		return 2
	}
	base, err := url.Parse(strings.TrimRight(*api, "/"))
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		fmt.Fprintln(stderr, "intake-hooks: -api must be an HTTP or HTTPS API root without credentials, a query or a fragment")
		return 2
	}
	for _, repository := range repositories {
		parts := strings.Split(repository, "/")
		if len(parts) != 2 || !validName(parts[0]) || !validName(parts[1]) {
			fmt.Fprintln(stderr, "intake-hooks: each -repo must be owner/name")
			return 2
		}
	}
	for _, organization := range organizations {
		if !validName(organization) {
			fmt.Fprintln(stderr, "intake-hooks: each -org must be an organization login")
			return 2
		}
	}
	token := ""
	for _, entry := range environ {
		if value, found := strings.CutPrefix(entry, *tokenEnv+"="); found {
			token = value
		}
	}
	// A transport of our own preserves environment proxy and TLS settings without
	// sharing idle connections with other clients (including tests' servers).
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if !sameOrigin(request.URL, base) {
				return errors.New("GitHub redirected outside the configured API origin")
			}
			if len(via) >= 10 {
				return errors.New("GitHub redirected ten times")
			}
			return nil
		},
	}
	inventory := hooks.List{}
	read := func(kind hooks.Kind, owner, path string) error {
		list, err := readHooks(client, base, path, token, kind, owner, *relay, *receiver)
		if err != nil {
			return err
		}
		inventory = append(inventory, list...)
		return nil
	}
	for _, repository := range repositories {
		if err = read(hooks.Repository, repository, "/repos/"+repository+"/hooks"); err != nil {
			break
		}
	}
	if err == nil {
		for _, organization := range organizations {
			if err = read(hooks.Organization, organization, "/orgs/"+organization+"/hooks"); err != nil {
				break
			}
		}
	}
	if err != nil {
		message := err.Error()
		if token != "" {
			message = strings.ReplaceAll(message, token, "[redacted]")
		}
		fmt.Fprintf(stderr, "intake-hooks: %s\n", message)
		return 1
	}
	// No result, including the summary, is printed until every read succeeds.
	for _, hook := range inventory {
		fmt.Fprintf(stderr, "%s\t%s\t%s\n", hook.Kind, hook.Owner, hook.ID)
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(struct {
		Hooks hooks.List `json:"hooks"`
	}{inventory}); err != nil {
		fmt.Fprintf(stderr, "intake-hooks: write the hook list: %v\n", err)
		return 1
	}
	return 0
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\?#% \t\r\n")
}

func sameOrigin(target, base *url.URL) bool {
	return target.Scheme == base.Scheme && strings.EqualFold(target.Host, base.Host) && target.User == nil
}

func readHooks(client *http.Client, base *url.URL, path, token string, kind hooks.Kind, owner, relay, receiver string) (hooks.List, error) {
	list := hooks.List{}
	for target := base.String() + path + "?per_page=100"; target != ""; {
		request, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			return nil, fmt.Errorf("read %s hooks for %s: %w", kind, owner, err)
		}
		if !sameOrigin(request.URL, base) {
			return nil, fmt.Errorf("read %s hooks for %s: next page is outside the configured API origin", kind, owner)
		}
		request.Header.Set("Accept", "application/vnd.github+json")
		request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := client.Do(request)
		if err != nil {
			return nil, fmt.Errorf("read %s hooks for %s: %w", kind, owner, err)
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			permission := response.Header.Get("X-Accepted-Github-Permissions")
			if permission != "" {
				return nil, fmt.Errorf("read %s hooks for %s: GitHub answered %s; required permission: %s", kind, owner, response.Status, permission)
			}
			return nil, fmt.Errorf("read %s hooks for %s: GitHub answered %s", kind, owner, response.Status)
		}
		var page []struct {
			ID     json.Number `json:"id"`
			Config struct {
				URL string `json:"url"`
			} `json:"config"`
		}
		err = json.NewDecoder(response.Body).Decode(&page)
		response.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read %s hooks for %s: decode GitHub's page: %w", kind, owner, err)
		}
		for _, hook := range page {
			if hook.Config.URL != "" && (hook.Config.URL == relay || hook.Config.URL == receiver) {
				list = append(list, hooks.Hook{Kind: kind, Owner: owner, ID: hook.ID.String()})
			}
		}
		target = nextPage(response.Header.Get("Link"))
		if target != "" {
			next, err := request.URL.Parse(target)
			if err != nil {
				return nil, fmt.Errorf("read %s hooks for %s: GitHub's next page is not a URL", kind, owner)
			}
			target = next.String()
		}
	}
	return list, nil
}

// nextPage follows the same Link form as the daemon's internal/githubrest client.
// That helper belongs to another module's internal tree, so this command cannot import it.
func nextPage(link string) string {
	for _, part := range strings.Split(link, ",") {
		target, params, found := strings.Cut(strings.TrimSpace(part), ";")
		if found && strings.Contains(params, `rel="next"`) {
			return strings.Trim(strings.TrimSpace(target), "<>")
		}
	}
	return ""
}
