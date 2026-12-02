package policy

import (
	"maps"
	"slices"
	"strings"
)

const (
	// ReasonGitHubAppByName: a github-app secret asked for by its own name, or named by a file
	// profile of a dotted App's own name, or an uppercase github-app secret that no profile names,
	// or a dotted one of a first label other than github that none does. A dotted github-app
	// secret of the first label github is served through its five access words (AccessWords)
	// rather than by its own name, so its own-name refusal lives in profileRefused alone and never
	// enters Set.Refused; an uppercase one, or a dotted one of another first label, keeps the rule
	// that refuses it in Set.Refused while no profile names it.
	ReasonGitHubAppByName = "github-app-by-name"
	// ReasonNameIsAccessWord: a stored secret or a profiles-file entry whose name has the shape of
	// a GitHub access word (WordName): dotted, first label github, three or more labels, and last
	// label one of AccessWords. Those names are reserved for a dotted github-app secret's access
	// words, whatever else the store holds.
	ReasonNameIsAccessWord = "name-is-access-word"
)

// accessWordKind is the first label, the Dotted.Kind, of a name that holds a GitHub access word:
// WordName reserves a name of it, and a github-app secret of it gets the words (hasAccessWords).
const accessWordKind = "github"

// accessWordOrder is the five GitHub access words in the order AccessWords returns and the
// App's own-name refusal names them.
var accessWordOrder = []string{"read", "admin-read", "review", "push", "write"}

// accessWordPermissions is the permission map of each access word, in GitHub's permission names.
var accessWordPermissions = map[string]map[string]string{
	"read": {
		"contents":      "read",
		"metadata":      "read",
		"pull_requests": "read",
		"issues":        "read",
		"actions":       "read",
		"checks":        "read",
		"statuses":      "read",
		"attestations":  "read",
	},
	"admin-read": {
		"contents":                         "read",
		"metadata":                         "read",
		"pull_requests":                    "read",
		"issues":                           "read",
		"actions":                          "read",
		"checks":                           "read",
		"statuses":                         "read",
		"attestations":                     "read",
		"administration":                   "read",
		"environments":                     "read",
		"secrets":                          "read",
		"actions_variables":                "read",
		"security_events":                  "read",
		"packages":                         "read",
		"organization_administration":      "read",
		"organization_self_hosted_runners": "read",
		"members":                          "read",
	},
	"review": {
		"contents":      "read",
		"metadata":      "read",
		"pull_requests": "write",
		"issues":        "read",
		"actions":       "write",
		"checks":        "read",
		"statuses":      "read",
		"attestations":  "read",
	},
	"push": {
		"contents":      "write",
		"metadata":      "read",
		"pull_requests": "write",
		"issues":        "read",
		"actions":       "write",
		"checks":        "read",
		"statuses":      "read",
		"attestations":  "read",
	},
	"write": {
		"contents":      "write",
		"metadata":      "read",
		"pull_requests": "write",
		"issues":        "read",
		"actions":       "write",
		"checks":        "read",
		"statuses":      "read",
		"attestations":  "read",
		"workflows":     "write",
	},
}

// AccessWords is the five GitHub access words in order: read, admin-read, review, push, write.
// It returns a fresh slice each call.
func AccessWords() []string {
	return slices.Clone(accessWordOrder)
}

// AccessWord is the GitHub App permission map of word, as a fresh map each call, and false for
// any string that is not one of AccessWords.
func AccessWord(word string) (map[string]string, bool) {
	perms, ok := accessWordPermissions[word]
	if !ok {
		return nil, false
	}
	return maps.Clone(perms), true
}

// WordName reports whether name has the shape of a GitHub access word: a valid dotted name
// (ParseDotted) whose first label is "github", that has three or more labels, and whose last
// label is one of AccessWords. When it holds, app is the prefix before the last dot and word is
// that last label.
func WordName(name string) (app, word string, ok bool) {
	d, err := ParseDotted(name)
	if err != nil || d.Kind != accessWordKind || len(d.Rest) == 0 {
		return "", "", false
	}
	word = d.Rest[len(d.Rest)-1]
	if _, ok = accessWordPermissions[word]; !ok {
		return "", "", false
	}
	return name[:len(name)-len(word)-1], word, true
}

// appWordsDetail is the detail of a dotted github-app secret's own-name refusal
// (ReasonGitHubAppByName), naming its five access words in AccessWords order.
func appWordsDetail(app string) string {
	names := make([]string, len(accessWordOrder))
	for i, word := range accessWordOrder {
		names[i] = app + "." + word
	}
	return "ask for one of its access words: " + strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// wordNameDetail is the detail of a ReasonNameIsAccessWord refusal for a stored secret or file
// profile whose name ends in word.
func wordNameDetail(word string) string {
	return "the name ends in the GitHub access word " + word + ", which is reserved for a GitHub App's access words"
}
