// Package actors runs each issue's roles and its project's controller in Agent Substrate actors,
// behind runtime.Runtime. One issue actor holds every role of its issue, one controller actor the
// project's controller. PID 1 of each actor is `legion launcher --actor`: it proves its actor with
// an actor token, the daemon adopts it for its issue on the actor link, and each role's launcher
// then says hello with the same token and takes the role's starts.
//
// The daemon owns each actor through its owner record (Owners), written before each call to
// Agent Substrate that changes the actor. It reads no actor's state on a timer: what it knows of a
// running actor comes from the owner record and from the actor's launcher links.
package actors

import (
	"crypto/rand"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// maxNameLength is Agent Substrate's limit on an actor name, a DNS-1123 label (k8s-short-name).
const maxNameLength = 63

var (
	nameShape    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	suffixShape  = regexp.MustCompile(`^[a-z][a-z2-7]{7}$`)
	issueKey     = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
	projectShape = regexp.MustCompile(`^[A-Z][A-Z0-9]*$`)
)

// controllerPrefix begins the name of a project's controller actor. Read at its last `-`, the name
// gives CONTROLLER, which is no issue key.
const controllerPrefix = "controller"

// suffixLetters are the letters of an actor name's random suffix: lowercase base32.
const suffixLetters = "abcdefghijklmnopqrstuvwxyz234567"

// Atespace is the atespace of project's actors: `legion-` and the project key in lowercase. It is
// the same rule as agent-infra's shared/substrate/atespaces, which Legion cannot import, so a test
// pins it.
func Atespace(project string) (string, error) {
	if !projectShape.MatchString(project) {
		return "", fmt.Errorf("actor atespace: %q is not a project key", project)
	}
	return "legion-" + strings.ToLower(project), nil
}

// newSuffix reads an actor name's suffix from random: eight lowercase base32 characters, the first
// a letter, so that the suffix is never all digits.
func newSuffix(random io.Reader) (string, error) {
	var raw [8]byte
	if _, err := io.ReadFull(random, raw[:]); err != nil {
		return "", fmt.Errorf("actor name suffix: %w", err)
	}
	suffix := make([]byte, len(raw))
	suffix[0] = suffixLetters[int(raw[0])%26]
	for i := 1; i < len(raw); i++ {
		suffix[i] = suffixLetters[int(raw[i])%len(suffixLetters)]
	}
	return string(suffix), nil
}

// issueActorName is the name of a new actor of the issue: the issue key in lowercase and the
// suffix. A name over Agent Substrate's 63 characters is refused.
func issueActorName(issue, suffix string) (string, error) {
	if !issueKey.MatchString(issue) {
		return "", fmt.Errorf("actor name: %q is not an issue key", issue)
	}
	return checkedName(strings.ToLower(issue)+"-"+suffix, suffix)
}

// controllerActorName is the name of a new controller actor: `controller-` and the suffix.
func controllerActorName(suffix string) (string, error) {
	return checkedName(controllerPrefix+"-"+suffix, suffix)
}

func checkedName(name, suffix string) (string, error) {
	switch {
	case !suffixShape.MatchString(suffix):
		return "", fmt.Errorf("actor name %s: suffix %q is not eight lowercase base32 characters that begin with a letter", name, suffix)
	case len(name) > maxNameLength:
		return "", fmt.Errorf("actor name %s: %d characters, over Agent Substrate's %d", name, len(name), maxNameLength)
	case !nameShape.MatchString(name):
		return "", fmt.Errorf("actor name %s: not a DNS-1123 label", name)
	}
	return name, nil
}

// newActorName is a fresh name for the actor of kind and key.
func newActorName(kind OwnerKind, key string) (string, error) {
	suffix, err := newSuffix(rand.Reader)
	if err != nil {
		return "", err
	}
	if kind == OwnerController {
		return controllerActorName(suffix)
	}
	return issueActorName(key, suffix)
}

// IssueOfActorName is the issue whose actor name holds: the name without its last `-<suffix>`, in
// uppercase. A controller's actor name, or a name of no issue, is false.
func IssueOfActorName(name string) (string, bool) {
	prefix, suffix, found := cutLast(name, "-")
	if !found || !suffixShape.MatchString(suffix) {
		return "", false
	}
	issue := strings.ToUpper(prefix)
	return issue, issueKey.MatchString(issue)
}

func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// ownerOf is the kind and key of the actor a claim's roles run in: the controller's claim runs in
// its project's controller actor, keyed by the project; an issue role's in its issue's actor.
func ownerOf(project string, token claim.Token) (OwnerKind, string, error) {
	want, err := claim.ProjectToken(project)
	if err != nil {
		return "", "", fmt.Errorf("project %s: %w", project, err)
	}
	if token.IsController() {
		if token != claim.ControllerToken(want) {
			return "", "", fmt.Errorf("claim %s is not the controller of the project %s", token, project)
		}
		return OwnerController, project, nil
	}
	issue, ok := token.IssueKey()
	if !ok {
		return "", "", fmt.Errorf("claim %s is neither the controller's nor an issue role's", token)
	}
	if tokenProject, _ := token.Project(); tokenProject != want {
		return "", "", fmt.Errorf("claim %s is not of the project %s", token, project)
	}
	return OwnerIssue, issue, nil
}
