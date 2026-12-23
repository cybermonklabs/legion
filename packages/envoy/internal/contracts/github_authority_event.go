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
// Each kind is the X-GitHub-Event header of its delivery and the topic kind it is published under
// (githubEventKinds):
//
//   - repository: the lifecycle and the visibility of one repository, which the payload names by
//     its numeric id and its current full name;
//   - installation_repositories: the repositories that an installation of the App lost;
//   - installation: an installation that GitHub deleted or suspended, with the repositories it
//     lists;
//   - github_app_authorization: a person's revocation of the App, which the payload names by the
//     numeric id of that GitHub user.
//
// The listener publishes only the actions of githubAuthorityActions. It publishes no other action
// of these events. The installation and authorization deliveries name no repository, so their
// topic names the owner and the repository "unknown", as for every GitHub delivery with no
// repository (githubRepo).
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
	GitHubAuthorityKindInstallationRepositories: {"added", "removed"},
	GitHubAuthorityKindInstallation:             {"created", "deleted", "suspend", "unsuspend"},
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
	// RepositoryNames are the normalized names in an installation access-grant delivery.
	RepositoryNames []string
	// EveryRepository is true where an installation delivery listed more repositories than the
	// envelope's text bound holds (maxEnvelopeTextRunes). Then the event names every repository.
	EveryRepository bool
	// InstallationID is the App installation that the delivery names, or 0 where it names none.
	InstallationID int64
	// GitHubUserID is the numeric GitHub user of a github_app_authorization event, and 0 for every
	// other kind.
	GitHubUserID int64
}

// githubAuthorityPayload is the payload of an authority event, as flat string fields that an older
// reader parses as it parses every GitHub payload. It is nil for an action that the listener does
// not publish, and for a delivery that does not name the id the kind needs. repo is the full name
// of the repository that githubPayload read.
//
// The fields are kind and action, and installation_id where the delivery names an installation.
// A repository event also has repo and repository_id, and githubPayload adds repository_node_id
// where GitHub sends it. An installation event also has account, the
// login of the installation's account, and repository_ids, the decimal ids separated by commas,
// where it lists a repository. Where the list is longer than the text bound of one field
// (maxEnvelopeTextRunes), the payload has repositories_truncated "true" in place of the list, and
// the event names every repository. An authorization event also has github_user_id and sender,
// the login of the user who revoked the App.
func githubAuthorityPayload(event, repo string, body map[string]any) map[string]string {
	action := stringValue(body["action"])
	if !slices.Contains(githubAuthorityActions[event], action) {
		return nil
	}
	data := map[string]string{"kind": event, "action": action, "installation_id": githubAuthorityID(nested(body, "installation", "id"))}
	switch event {
	case GitHubAuthorityKindRepository:
		id := githubAuthorityID(nested(body, "repository", "id"))
		if id == "" || repo == "" {
			return nil
		}
		data["repo"] = repo
		data["repository_id"] = id
	case GitHubAuthorityKindInstallation, GitHubAuthorityKindInstallationRepositories:
		if data["installation_id"] == "" {
			return nil
		}
		data["account"] = nestedString(body, "installation", "account", "login")
		listed := "repositories"
		grantsAccess := action == "created" || action == "added" || action == "unsuspend"
		if event == GitHubAuthorityKindInstallationRepositories {
			listed = "repositories_removed"
			if action == "added" {
				listed = "repositories_added"
			}
		}
		repositories := sliceValue(body[listed])
		if grantsAccess && event == GitHubAuthorityKindInstallation && len(repositories) == 0 {
			data["repositories_truncated"] = "true"
		}
		var ids, names strings.Builder
		for _, repository := range repositories {
			id := githubAuthorityID(mapValue(repository)["id"])
			if id == "" {
				continue
			}
			size := ids.Len() + len(id)
			if ids.Len() > 0 {
				size++
			}
			if size > maxEnvelopeTextRunes {
				log.Printf("github %s %s lists %d repositories, more than one envelope field holds (%d characters): the payload names every repository installation_id=%s",
					event, action, len(repositories), maxEnvelopeTextRunes, data["installation_id"])
				data["repositories_truncated"] = "true"
				break
			}
			if ids.Len() > 0 {
				ids.WriteByte(',')
			}
			ids.WriteString(id)
			if grantsAccess {
				name := strings.ToLower(stringValue(mapValue(repository)["full_name"]))
				if name == "" {
					continue
				}
				if names.Len()+len(name)+1 > maxEnvelopeTextRunes {
					data["repositories_truncated"] = "true"
					break
				}
				if names.Len() != 0 {
					names.WriteByte(',')
				}
				names.WriteString(name)
			}
		}
		if data["repositories_truncated"] == "" {
			data["repository_ids"] = ids.String()
			if names.Len() != 0 {
				data["repository_names"] = names.String()
			}
		}
	case GitHubAuthorityKindAuthorization:
		id := githubAuthorityID(nested(body, "sender", "id"))
		if id == "" {
			return nil
		}
		data["github_user_id"] = id
		data["sender"] = nestedString(body, "sender", "login")
	}
	return data
}

// githubAuthorityID is value, a JSON number or a decimal string, as the decimal text of a positive
// id, and "" for any other value, 0 included.
func githubAuthorityID(value any) string {
	id := githubPositiveUint64(value)
	if id == 0 {
		return ""
	}
	return strconv.FormatUint(id, 10)
}

// githubAuthoritySummary is the one-line summary of an authority event: its event and action, and
// the repository, the installation or the user it names.
func githubAuthoritySummary(event, repository, action string, body map[string]any) string {
	switch event {
	case GitHubAuthorityKindRepository:
		return fmt.Sprintf("repository %s: %s", action, repository)
	case GitHubAuthorityKindAuthorization:
		return fmt.Sprintf("github_app_authorization %s by %s", action, nestedString(body, "sender", "login"))
	}
	return fmt.Sprintf("%s %s: installation %s of %s", event, action,
		githubAuthorityID(nested(body, "installation", "id")), nestedString(body, "installation", "account", "login"))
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
		names, err := read("repository_names")
		if err != nil {
			return GitHubAuthorityEvent{}, false, err
		}
		if names != "" {
			event.RepositoryNames = strings.Split(names, ",")
		}
	case GitHubAuthorityKindAuthorization:
		if event.GitHubUserID, err = id("github_user_id", true); err != nil {
			return GitHubAuthorityEvent{}, false, err
		}
	}
	return event, true, nil
}
