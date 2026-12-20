// packages/envoy/internal/cipher/proxy/github_events.go
// GitHub's Event Streams (gh event) through the one chooser (chooseGitHubAccount). A subscription
// is created for the pull request its body's resource_url names, so the create goes under that
// repository's installation like any call naming its repository; the proxy records which secret,
// slot and installation made it in the broker's store (eventSubscriptionTransport), since GitHub
// ties a subscription to the token identity that made it and answers any other 404. A later call
// by the subscription's id - its events, its read, its delete - names no repository, and goes
// under the installation the record names, on whichever pod it reaches (chooseBySubscription). A
// subscription the broker holds no record of, and the list of subscriptions, go to the grant's one
// installation where it holds one, and are refused by name where it holds more: a guess would send
// one installation's token to another's subscription.
package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/fold"
)

// githubEventSubscriptionsPath is the Event Streams collection on GitHub's API host.
const githubEventSubscriptionsPath = "/event-subscriptions"

// codeGitHubSubscriptionUnknown: a call by the id of a subscription the broker holds no record of,
// on a grant of more than one installation, so which installation made it cannot be told.
const codeGitHubSubscriptionUnknown = "GITHUB_SUBSCRIPTION_UNKNOWN"

// Where the chooser read a subscription's account: the create's resource_url, the broker's record
// of the subscription, or the grant's one installation.
const (
	sourceResourceURL      = "resource_url"
	sourceSubscription     = "subscription"
	sourceOnlyInstallation = "only-installation"
)

// maxSubscriptionAnswer is the most of GitHub's answer to a create the proxy reads for the
// subscription's id; GitHub's answer is a few hundred bytes, and the rest reaches the command
// unread.
const maxSubscriptionAnswer = 64 << 10

// eventSubscriptionRecorder is a GrantSource that keeps the record of each subscription whose
// create the proxy carried, in the store every broker pod reads (requests.Machine).
type eventSubscriptionRecorder interface {
	RecordEventSubscription(ctx context.Context, subscription requests.EventSubscription) error
	EventSubscriptionOf(ctx context.Context, id string) (requests.EventSubscription, bool, error)
}

// eventSubscriptionCreate reports whether r is the create of an Event Streams subscription on the
// GitHub API host.
func eventSubscriptionCreate(r *http.Request, host, apiHost string) bool {
	return host == apiHost && r.Method == http.MethodPost && r.URL.Path == githubEventSubscriptionsPath
}

// eventSubscriptionList reports whether r is the list of subscriptions, which names no repository.
func eventSubscriptionList(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == githubEventSubscriptionsPath
}

// eventSubscriptionIDOf is the id of the subscription a call names by id alone: the GET and DELETE
// of /event-subscriptions/{id}, and the GET of its /events; false for every other request.
func eventSubscriptionIDOf(r *http.Request) (string, bool) {
	rest, under := strings.CutPrefix(r.URL.Path, githubEventSubscriptionsPath+"/")
	if !under {
		return "", false
	}
	id, events, _ := strings.Cut(rest, "/")
	switch {
	case id == "":
		return "", false
	case events == "" && (r.Method == http.MethodGet || r.Method == http.MethodDelete):
		return id, true
	case events == "events" && r.Method == http.MethodGet:
		return id, true
	}
	return "", false
}

// resourceURLName is the repository the create's body names by its resource_url: a pull request
// in GitHub's web form (https://github.com/OWNER/REPO/pull/N) or its API form
// (https://<host>/repos/OWNER/REPO/pulls/N). The body is read once, bounded by maxGraphQLBody, and
// put back for the call, byte for byte. A body that cannot be read whole, or whose resource_url is
// no pull request's URL, names nothing, and is refused GITHUB_ACCOUNT_UNNAMED.
func resourceURLName(r *http.Request) (githubName, *accountRefusal) {
	refused := func(why string) *accountRefusal {
		return &accountRefusal{http.StatusBadRequest, codeGitHubAccountUnnamed, "this event subscription's resource_url " + why + "; GitHub subscribes to a pull request, named as https://github.com/OWNER/REPO/pull/N"}
	}
	if r.Body == nil || r.Body == http.NoBody {
		return githubName{}, refused("is missing: the request has no body")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxGraphQLBody+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
	if err != nil || len(body) > maxGraphQLBody {
		return githubName{}, refused("could not be read: the body is unreadable or longer than the broker reads")
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	var asked struct {
		ResourceURL string `json:"resource_url"`
	}
	if json.Unmarshal(body, &asked) != nil {
		return githubName{}, refused("could not be read: the body is no JSON object")
	}
	owner, repository, ok := pullRequestOf(asked.ResourceURL)
	if !ok {
		return githubName{}, refused(strconv.Quote(asked.ResourceURL) + " is no pull request's URL")
	}
	return githubName{account: fold.ASCII(owner), repository: fold.ASCII(repository), source: sourceResourceURL}, nil
}

// pullRequestOf is the repository a pull request URL names: GitHub's web form on github.com, or its
// API form under /repos/ on any host; false for anything else, a query or a fragment included.
func pullRequestOf(resource string) (owner, repository string, ok bool) {
	parsed, err := url.Parse(resource)
	if err != nil || parsed.Scheme != "https" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return "", "", false
	}
	segments := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	switch {
	case len(segments) == 5 && segments[0] == "repos" && segments[3] == "pulls":
		segments = []string{segments[1], segments[2], "pull", segments[4]}
	case fold.ASCII(parsed.Hostname()) != gitHubGitHost:
		return "", "", false
	}
	if len(segments) != 4 || segments[0] == "" || segments[1] == "" || segments[2] != "pull" || !allDigits(segments[3]) || segments[3] == "" {
		return "", "", false
	}
	return segments[0], segments[1], true
}

// allDigits reports whether s is ASCII digits alone, "" among them.
func allDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// installationsOf is each installation the grant's routed secrets hold: an App's account, by its
// slot, and a token secret as one, named by the secret.
func installationsOf(routed []routedSecret) []githubAccount {
	var held []githubAccount
	for _, secret := range routed {
		if !secret.App {
			held = append(held, githubAccount{Secret: secret.Name})
			continue
		}
		for _, account := range secret.Accounts {
			held = append(held, githubAccount{Secret: secret.Name, Account: account})
		}
	}
	return held
}

// onlyInstallation is the grant's installation where its routed secrets hold one alone, with the
// source only-installation; false where they hold none or more than one.
func onlyInstallation(routed []routedSecret) (githubAccount, bool) {
	held := installationsOf(routed)
	if len(held) != 1 {
		return githubAccount{}, false
	}
	held[0].Source = sourceOnlyInstallation
	return held[0], true
}

// chooseBySubscription is the account of a call by subscription id alone: the record the broker
// kept of the subscription's create, whose secret must be one of the grant's routed secrets and
// must still serve its repository (GITHUB_REPOSITORY_NOT_SERVED else); where the broker holds no
// record, the grant's one installation (onlyInstallation); and where it holds more than one,
// GITHUB_SUBSCRIPTION_UNKNOWN naming the id, the grant's routed secrets and the installations
// they hold. A record that could not be read is the grant read's refusal (grantRefusal).
func (s *Server) chooseBySubscription(ctx context.Context, id string, routed []routedSecret) (githubAccount, *accountRefusal) {
	if recorder, ok := s.grants.(eventSubscriptionRecorder); ok {
		record, found, err := recorder.EventSubscriptionOf(ctx, id)
		if err != nil {
			status, code, why := s.grantRefusal(ctx, "event subscription", err)
			return githubAccount{}, &accountRefusal{status, code, why}
		}
		if found {
			_, repository, _ := githubname.SplitEntry(record.Repository)
			name := githubName{account: record.Account, repository: fold.ASCII(repository), source: sourceSubscription}
			for _, secret := range routed {
				if secret.Name == record.Secret && covers(secret.Serves, name) {
					return githubAccount{Account: record.Account, Repository: record.Repository, Secret: secret.Name, Source: sourceSubscription}, nil
				}
			}
			return githubAccount{}, notServed(name, routed)
		}
	}
	if only, one := onlyInstallation(routed); one {
		return only, nil
	}
	var secrets, installations []string
	for _, secret := range routed {
		secrets = append(secrets, secret.Name)
	}
	for _, held := range installationsOf(routed) {
		installations = append(installations, cmp.Or(held.Account, held.Secret))
	}
	slices.Sort(installations)
	return githubAccount{}, &accountRefusal{http.StatusBadRequest, codeGitHubSubscriptionUnknown,
		"the broker holds no record of event subscription " + strconv.Quote(id) + ", and knows a subscription's installation only where it was created through the broker; this grant's routed secrets " +
			strings.Join(secrets, ", ") + " hold the installations " + strings.Join(installations, ", ") + ", so which made it cannot be told: create the subscription again through the broker"}
}

// eventSubscriptionUnrecorded is logged, at WARN, when the proxy carried an Event Streams create
// GitHub answered but could not record the subscription, with the id where it read one and the
// error; the answer still reaches the command, and a later call by the id goes to the grant's one
// installation or is refused GITHUB_SUBSCRIPTION_UNKNOWN.
const eventSubscriptionUnrecorded = "airlock proxy: an event subscription's create was carried and not recorded"

// eventSubscriptionTransport records the subscription GitHub's answer to a create names (200 for
// one that exists, 201 for a new one): the first maxSubscriptionAnswer bytes of the answer are read
// for its id and expires_at and put back, so the command reads the answer byte for byte, and the
// record is written before the command reads a byte of it.
type eventSubscriptionTransport struct {
	base     http.RoundTripper
	recorder eventSubscriptionRecorder
	record   requests.EventSubscription
	log      *slog.Logger
}

func (t *eventSubscriptionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if err != nil || (answer.StatusCode != http.StatusOK && answer.StatusCode != http.StatusCreated) || answer.Body == nil {
		return answer, err
	}
	head, readErr := io.ReadAll(io.LimitReader(answer.Body, maxSubscriptionAnswer))
	answer.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), answer.Body), answer.Body}
	var created struct {
		ID        json.RawMessage `json:"id"`
		ExpiresAt time.Time       `json:"expires_at"`
	}
	if readErr != nil || json.Unmarshal(head, &created) != nil {
		t.log.Warn(eventSubscriptionUnrecorded, "error", "GitHub's answer could not be read as a subscription")
		return answer, nil
	}
	id := subscriptionIDText(created.ID)
	if id == "" {
		t.log.Warn(eventSubscriptionUnrecorded, "error", "GitHub's answer names no subscription id")
		return answer, nil
	}
	record := t.record
	record.ID, record.ExpiresAt = id, created.ExpiresAt
	if err := t.recorder.RecordEventSubscription(r.Context(), record); err != nil {
		t.log.Warn(eventSubscriptionUnrecorded, "subscription", id, "error", err)
	}
	return answer, nil
}

// subscriptionIDText is a subscription's id as GitHub's answer writes it, a string or a number, as
// the text a call names it by; "" for anything else.
func subscriptionIDText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String()
	}
	return ""
}
