package contracts

import (
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
)

// The GitHub authority events are the deliveries that can end what Dispatch's GitHub snippet cache
// serves. GitHub signs each delivery. The listener verifies the signature (webhook.GitHubHandler)
// and publishes the event through GithubEnvelopes on the GitHub lane, as it publishes every other
// GitHub event. Dispatch's delivery intake reads the event back with DecodeGitHubAuthorityEvent.
// An authority event only ends authority. It grants no reader anything, whatever it says, so a
// delivery that arrives twice or late does no harm.
//
// Each kind is the X-GitHub-Event header of its delivery and the topic kind it is published under,
// and its mapper is declared in github_<kind>.go (authorityMapper):
//
//   - repository: the lifecycle and the visibility of one repository, which the payload names by
//     its numeric id and its current full name;
//   - installation_repositories: the repositories that an installation of the App lost;
//   - installation: an installation that GitHub deleted or suspended, with the repositories it
//     lists;
//   - github_app_authorization: a person's revocation of the App, which the payload names by the
//     numeric id of that GitHub user.
//
// The listener publishes only the actions of githubAuthorityActions, which each kind's declaration
// names. It publishes no other action of these events. The installation and authorization
// deliveries name no repository, so their topic names the owner and the repository "unknown", as
// for every GitHub delivery with no repository (GithubRepository.names).
const (
	GitHubAuthorityKindRepository               = "repository"
	GitHubAuthorityKindInstallation             = "installation"
	GitHubAuthorityKindInstallationRepositories = "installation_repositories"
	GitHubAuthorityKindAuthorization            = "github_app_authorization"
)

// githubAuthorityActions is the actions of each authority kind that the listener publishes. A
// newer listener can add an action. DecodeGitHubAuthorityEvent reads every action of a known kind,
// and the intake decides what each action ends.
var githubAuthorityActions = map[string][]string{
	GitHubAuthorityKindRepository:               {"created", "deleted", "renamed", "transferred", "publicized", "privatized", "archived", "unarchived"},
	GitHubAuthorityKindInstallationRepositories: {"removed"},
	GitHubAuthorityKindInstallation:             {"deleted", "suspend"},
	GitHubAuthorityKindAuthorization:            {"revoked"},
}

// IsGitHubAuthorityKind reports whether kind, a GitHub topic kind or a payload's kind, is the kind
// of a GitHub authority event.
func IsGitHubAuthorityKind(kind string) bool {
	_, known := githubAuthorityActions[kind]
	return known
}

// GitHubAuthorityEvent is one verified GitHub authority event, as Dispatch's intake reads it from
// its envelope (DecodeGitHubAuthorityEvent). The numeric ids are the identity that the event ends
// authority for. A name can change, and an id cannot.
type GitHubAuthorityEvent struct {
	// Kind is one of the GitHubAuthorityKind constants.
	Kind string
	// Action is GitHub's action of the delivery, for example privatized or revoked.
	Action string
	// Delivery is GitHub's delivery id (X-GitHub-Delivery), which is the envelope's SourceEventID.
	Delivery string
	// RepositoryIDs are the numeric ids of the repositories that the event names, in the order of
	// the delivery. It is nil where the event names no repository.
	RepositoryIDs []int64
	// EveryRepository is true where an installation delivery listed more repositories than the
	// envelope's text bound holds (maxEnvelopeTextRunes). Then the event names every repository.
	EveryRepository bool
	// InstallationID is the App installation that the delivery names, or 0 where it names none.
	InstallationID int64
	// GitHubUserID is the numeric GitHub user of a github_app_authorization event, and 0 for every
	// other kind.
	GitHubUserID int64
}

// githubAuthorityDelivery is the fields of an authority delivery that its mapper reads: the
// repository's id and names and the sender's id and login (GithubEventFields), the installation's
// id and account, and the repositories an installation delivery lists.
type githubAuthorityDelivery struct {
	GithubEventFields
	Installation struct {
		ID      GithubNumber `json:"id"`
		Account GithubUser   `json:"account"`
	} `json:"installation"`
	Repositories        []githubAuthorityRepository `json:"repositories"`
	RepositoriesRemoved []githubAuthorityRepository `json:"repositories_removed"`
}

// githubAuthorityRepository is one repository an installation delivery lists, by its id.
type githubAuthorityRepository struct {
	ID GithubNumber `json:"id"`
}

// authorityMapper is the envelope mapper of the authority event kind: one envelope on the
// repository's kind topic (GithubSubject, owner and repository "unknown" where the delivery names
// none), for an action of githubAuthorityActions whose delivery names the id the kind needs, and
// none for any other delivery.
func authorityMapper(kind string) envelopeMapper {
	return func(d githubDelivery) ([]Envelope, error) {
		e, err := typedGithub[githubAuthorityDelivery](d)
		if err != nil {
			return nil, err
		}
		data := githubAuthorityPayload(kind, e)
		if data == nil {
			return nil, nil
		}
		owner, repo := e.Repository.names()
		return []Envelope{githubItem(d, GithubSubject(owner, repo, kind), githubAuthoritySummary(kind, e), data)}, nil
	}
}

// githubAuthorityPayload is the payload of an authority event, as flat string fields that an older
// reader parses as it parses every GitHub payload. It is nil for an action that the listener does
// not publish, and for a delivery that does not name the id the kind needs.
//
// The fields are kind and action, and installation_id where the delivery names an installation.
// A repository event also has repo, the repository's full name, and repository_id. An installation
// event also has account, the login of the installation's account, and repository_ids, the decimal
// ids separated by commas, where it lists a repository. Where the list is longer than the text
// bound of one field (maxEnvelopeTextRunes), the payload has repositories_truncated "true" in place
// of the list, and the event names every repository. An authorization event also has
// github_user_id and sender, the login of the user who revoked the App.
func githubAuthorityPayload(kind string, e *githubAuthorityDelivery) map[string]string {
	if !slices.Contains(githubAuthorityActions[kind], e.Action) {
		return nil
	}
	data := map[string]string{"kind": kind, "action": e.Action, "installation_id": githubAuthorityID(e.Installation.ID)}
	switch kind {
	case GitHubAuthorityKindRepository:
		id, repo := githubAuthorityID(e.Repository.ID), e.Repository.fullName()
		if id == "" || repo == "" {
			return nil
		}
		data["repo"] = repo
		data["repository_id"] = id
	case GitHubAuthorityKindInstallation, GitHubAuthorityKindInstallationRepositories:
		if data["installation_id"] == "" {
			return nil
		}
		data["account"] = e.Installation.Account.Login
		repositories := e.Repositories
		if kind == GitHubAuthorityKindInstallationRepositories {
			repositories = e.RepositoriesRemoved
		}
		var ids strings.Builder
		for _, repository := range repositories {
			id := githubAuthorityID(repository.ID)
			if id == "" {
				continue
			}
			size := ids.Len() + len(id)
			if ids.Len() > 0 {
				size++
			}
			if size > maxEnvelopeTextRunes {
				log.Printf("github %s %s lists %d repositories, more than one envelope field holds (%d characters): the payload names every repository installation_id=%s",
					kind, e.Action, len(repositories), maxEnvelopeTextRunes, data["installation_id"])
				data["repositories_truncated"] = "true"
				break
			}
			if ids.Len() > 0 {
				ids.WriteByte(',')
			}
			ids.WriteString(id)
		}
		if data["repositories_truncated"] == "" {
			data["repository_ids"] = ids.String()
		}
	case GitHubAuthorityKindAuthorization:
		id := githubAuthorityID(e.Sender.ID)
		if id == "" {
			return nil
		}
		data["github_user_id"] = id
		data["sender"] = e.Sender.Login
	}
	return data
}

// githubAuthorityID is id, a JSON number or a decimal string, as the decimal text of a positive
// id, and "" for any other value, 0 included.
func githubAuthorityID(id GithubNumber) string {
	positive := id.Positive()
	if positive == 0 {
		return ""
	}
	return strconv.FormatUint(positive, 10)
}

// githubAuthoritySummary is the one-line summary of an authority event: its event and action, and
// the repository, the installation or the user it names.
func githubAuthoritySummary(kind string, e *githubAuthorityDelivery) string {
	switch kind {
	case GitHubAuthorityKindRepository:
		owner, repo := e.Repository.names()
		return fmt.Sprintf("repository %s: %s/%s", e.Action, owner, repo)
	case GitHubAuthorityKindAuthorization:
		return fmt.Sprintf("github_app_authorization %s by %s", e.Action, e.Sender.Login)
	}
	return fmt.Sprintf("%s %s: installation %s of %s", kind, e.Action, githubAuthorityID(e.Installation.ID), e.Installation.Account.Login)
}

// DecodeGitHubAuthorityEvent reads item, an envelope of the GitHub lane, as a GitHub authority
// event. It answers false and no error for every envelope that is not one: an envelope of another
// source, a payload that is not a JSON object, and a payload whose kind is not an authority kind,
// which includes every envelope of an older listener. It ignores each payload field that it does
// not read, so a newer listener can add a field. It answers an error for a payload of an authority
// kind that does not hold what the kind needs: an action, the id of the repository, the
// installation or the user, or a field it reads that is not a string or not a positive id.
func DecodeGitHubAuthorityEvent(item Envelope) (GitHubAuthorityEvent, bool, error) {
	if item.Source != "github" {
		return GitHubAuthorityEvent{}, false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(item.Payload), &fields); err != nil {
		return GitHubAuthorityEvent{}, false, nil
	}
	var kind string
	if raw, ok := fields["kind"]; !ok || json.Unmarshal(raw, &kind) != nil || !IsGitHubAuthorityKind(kind) {
		return GitHubAuthorityEvent{}, false, nil
	}
	read := func(key string) (string, error) {
		raw, ok := fields[key]
		if !ok {
			return "", nil
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", fmt.Errorf("a %s payload's %s is not a string: %s", kind, key, raw)
		}
		return value, nil
	}
	id := func(key string, required bool) (int64, error) {
		value, err := read(key)
		if err != nil || (value == "" && !required) {
			return 0, err
		}
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed <= 0 {
			return 0, fmt.Errorf("a %s payload's %s %q is not a positive id", kind, key, value)
		}
		return parsed, nil
	}
	event := GitHubAuthorityEvent{Kind: kind, Delivery: item.SourceEventID}
	var err error
	if event.Action, err = read("action"); err != nil {
		return GitHubAuthorityEvent{}, false, err
	}
	if event.Action == "" {
		return GitHubAuthorityEvent{}, false, fmt.Errorf("a %s payload names no action", kind)
	}
	installationRequired := kind == GitHubAuthorityKindInstallation || kind == GitHubAuthorityKindInstallationRepositories
	if event.InstallationID, err = id("installation_id", installationRequired); err != nil {
		return GitHubAuthorityEvent{}, false, err
	}
	switch kind {
	case GitHubAuthorityKindRepository:
		repository, err := id("repository_id", true)
		if err != nil {
			return GitHubAuthorityEvent{}, false, err
		}
		event.RepositoryIDs = []int64{repository}
	case GitHubAuthorityKindInstallation, GitHubAuthorityKindInstallationRepositories:
		truncated, err := read("repositories_truncated")
		if err != nil {
			return GitHubAuthorityEvent{}, false, err
		}
		switch truncated {
		case "":
		case "true":
			event.EveryRepository = true
		default:
			return GitHubAuthorityEvent{}, false, fmt.Errorf("a %s payload's repositories_truncated %q is not \"true\"", kind, truncated)
		}
		listed, err := read("repository_ids")
		if err != nil {
			return GitHubAuthorityEvent{}, false, err
		}
		if listed != "" {
			for _, text := range strings.Split(listed, ",") {
				repository, err := strconv.ParseInt(text, 10, 64)
				if err != nil || repository <= 0 {
					return GitHubAuthorityEvent{}, false, fmt.Errorf("a %s payload's repository_ids %q holds %q, which is not a positive id", kind, listed, text)
				}
				event.RepositoryIDs = append(event.RepositoryIDs, repository)
			}
		}
	case GitHubAuthorityKindAuthorization:
		if event.GitHubUserID, err = id("github_user_id", true); err != nil {
			return GitHubAuthorityEvent{}, false, err
		}
	}
	return event, true, nil
}
