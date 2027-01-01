package copyrules

import (
	"encoding/json"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// EventRepository names the repository of a GitHub event, whose stored text is data, on subject. The name
// comes from the event's own body: a subject writes an underscore for each character that it cannot hold,
// so it can spell another repository. named is false where the body states no name, and for the raw body of
// a CI event (CIRepository) also where the subject stands for another one. An error means that two readers
// could take two names from the text.
func EventRepository(subject string, data []byte) (owner, name string, named bool, err error) {
	if !json.Valid(roleframe.TrimBOM(data)) {
		return "", "", false, nil
	}
	payload, named, err := roleframe.Payload(data)
	if err != nil || !named {
		return "", "", false, err
	}
	var repo string
	ci := contracts.IsGithubCIKindSubject(subject)
	if ci {
		repo, named, err = CIRepository(payload)
	} else {
		repo, named, err = roleframe.JSONString(payload, "repo")
	}
	if err != nil || !named {
		return "", "", false, err
	}
	owner, name, found := strings.Cut(repo, "/")
	if !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false, nil
	}
	if ci {
		subjectOwner, subjectRepo, ok := GithubSubjectRepository(subject)
		if !ok || !strings.EqualFold(subjectOwner, contracts.SanitizeSubjectSegment(owner)) ||
			!strings.EqualFold(subjectRepo, contracts.SanitizeSubjectSegment(name)) {
			return "", "", false, nil
		}
	}
	return owner, name, true, nil
}

// CIRepository reads the repository from the raw body of a CI event, or from the marker that stands in
// place of a body that was left out.
func CIRepository(payload []byte) (string, bool, error) {
	repository, found, err := roleframe.JSONField(payload, "repository")
	if err != nil || !found {
		return "", false, err
	}
	var markerRepo string
	if err := json.Unmarshal(repository, &markerRepo); err == nil && markerRepo != "" {
		_, marker, err := roleframe.JSONString(payload, "body_omitted")
		return markerRepo, marker, err
	}
	fullName, found, err := roleframe.JSONString(repository, "full_name")
	if err != nil || found {
		return fullName, found, err
	}
	holder, found, err := roleframe.JSONField(repository, "owner")
	if err != nil || !found {
		return "", false, err
	}
	owner, found, err := roleframe.JSONString(holder, "login")
	if err != nil || !found {
		return "", false, err
	}
	name, found, err := roleframe.JSONString(repository, "name")
	if err != nil || !found {
		return "", false, err
	}
	return owner + "/" + name, true, nil
}

// GithubSubjectRepository reads the two tokens of a subject or topic that stand for its repository, each
// in a subject's own spelling. ok is false for a topic that names no single repository.
func GithubSubjectRepository(subject string) (owner, name string, ok bool) {
	rest, found := strings.CutPrefix(subject, contracts.GithubTopicPrefix)
	if !found {
		return "", "", false
	}
	if form, mergeState := strings.CutPrefix(subject, native.GithubMergeStatePrefix); mergeState {
		_, rest, _ = strings.Cut(form, ".")
	}
	tokens := strings.SplitN(rest, ".", 3)
	if len(tokens) < 2 || !isRepositoryToken(tokens[0]) || !isRepositoryToken(tokens[1]) || (tokens[0] == "_" && tokens[1] == "_") {
		return "", "", false
	}
	return tokens[0], tokens[1], true
}

func isRepositoryToken(token string) bool {
	return token != "" && token != "*" && token != ">"
}
