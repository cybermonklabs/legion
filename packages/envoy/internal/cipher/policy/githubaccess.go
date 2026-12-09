package policy

import (
	"maps"
	"strings"
)

const (
	// ReasonGitHubAppByName: a github-app secret asked for by its own name, or named by a file
	// profile of a dotted App's own name, or an uppercase github-app secret that no profile names,
	// or a dotted one of a first label other than github that none does. A dotted github-app
	// secret of the first label github is served through its five access words (AccessWords)
	// rather than by its own name, so normally its own-name refusal lives in profileRefused alone.
	// A human App with a judge or candidate profile and a second explicit file profile is also
	// refused by store id in Set.Refused, with this reason; its profiles get
	// ReasonProxyNarrowedProfiles. An uppercase App, or a dotted one of another first label,
	// keeps the rule that refuses it in Set.Refused while no profile names it.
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

// accessWord is one GitHub access word and the permission map it asks GitHub for, in GitHub's
// permission names.
type accessWord struct {
	word        string
	permissions map[string]string
}

// accessWordList is the five GitHub access words, in the order AccessWords returns them and the
// App's own-name refusal names them. It is the one place they are held: AccessWords, AccessWord,
// WordName, appWordsDetail and withWords all read it.
var accessWordList = []accessWord{
	{"read", map[string]string{
		"contents":      "read",
		"metadata":      "read",
		"pull_requests": "read",
		"issues":        "read",
		"actions":       "read",
		"checks":        "read",
		"statuses":      "read",
		"attestations":  "read",
	}},
	{"admin-read", map[string]string{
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
	}},
	{"review", map[string]string{
		"contents":      "read",
		"metadata":      "read",
		"pull_requests": "write",
		"issues":        "read",
		"actions":       "write",
		"checks":        "read",
		"statuses":      "read",
		"attestations":  "read",
	}},
	{"push", map[string]string{
		"contents":      "write",
		"metadata":      "read",
		"pull_requests": "write",
		"issues":        "read",
		"actions":       "write",
		"checks":        "read",
		"statuses":      "read",
		"attestations":  "read",
	}},
	{"write", map[string]string{
		"contents":      "write",
		"metadata":      "read",
		"pull_requests": "write",
		"issues":        "read",
		"actions":       "write",
		"checks":        "read",
		"statuses":      "read",
		"attestations":  "read",
		"workflows":     "write",
	}},
}

// permissionsOfWord is the permission map accessWordList holds for word, not copied, and false for
// any string that is not one of the five words.
func permissionsOfWord(word string) (map[string]string, bool) {
	for _, w := range accessWordList {
		if w.word == word {
			return w.permissions, true
		}
	}
	return nil, false
}

// AccessWords is the five GitHub access words in order: read, admin-read, review, push, write.
// It returns a fresh slice each call.
func AccessWords() []string {
	words := make([]string, len(accessWordList))
	for i, w := range accessWordList {
		words[i] = w.word
	}
	return words
}

// AccessWord is the GitHub App permission map of word, as a fresh map each call, and false for
// any string that is not one of AccessWords.
func AccessWord(word string) (map[string]string, bool) {
	perms, ok := permissionsOfWord(word)
	return maps.Clone(perms), ok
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
	if _, ok = permissionsOfWord(word); !ok {
		return "", "", false
	}
	return name[:len(name)-len(word)-1], word, true
}

// appWordsDetail is the detail of a dotted github-app secret's own-name refusal
// (ReasonGitHubAppByName), naming its five access words in AccessWords order.
func appWordsDetail(app string) string {
	names := make([]string, len(accessWordList))
	for i, w := range accessWordList {
		names[i] = app + "." + w.word
	}
	return "ask for one of its access words: " + strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// wordNameFault is the fault of a name of an access word's shape (WordName): ReasonNameIsAccessWord,
// whether or not an App of the word's prefix is stored, and the zero ProfileFault for any other
// name. It is the one rule that refuses a stored secret (Loader.storedSecret, Profiles.SecretOfTags)
// and a file profile (ProfileNameFault) of such a name, and the one wording of its detail.
func wordNameFault(name string) ProfileFault {
	_, word, isWord := WordName(name)
	if !isWord {
		return ProfileFault{}
	}
	return ProfileFault{Reason: ReasonNameIsAccessWord, Detail: "the name ends in the GitHub access word " + word + ", which is reserved for a GitHub App's access words"}
}
