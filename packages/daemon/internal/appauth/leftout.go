package appauth

import (
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
)

// leftOutDirectory is the key one line of a directory left out of a role's gh bundle is said
// under: the App role, the owner, lowercased as a scope's is, and the reason (leaveOutReason).
type leftOutDirectory struct {
	role   AppRole
	owner  string
	reason string
}

// saidLeftOut holds every directory already said to be left out of a bundle, so the line is said
// once for the life of the process however many bundles are built after it, as a Manager says a
// grant shortfall once (sayShortfalls). It is the package's own, not a bundle's or a Manager's:
// the API builds a controller's bundle per request (internal/api's controllerGitHubCredential),
// and an owner whose lease cannot be minted fails at every one of them.
var (
	saidLeftOutMu sync.Mutex
	saidLeftOut   = map[leftOutDirectory]bool{}
)

// sayLeftOut says on log, at warn, that owner's directory is left out of role's gh bundle for
// reason (leaveOutReason, or noDirectoryReason for a name that is no directory's), with status,
// the mint's own failure or the refusal of the name, once per App role, owner and reason for
// the life of the process (saidLeftOut): the role's other owners are served, and what its
// bundle does not hold is said once rather than at every launch and every refresh, while a
// reason that changes is news and costs one line. It carries no token: a mint's failure names
// the ask and GitHub's answer to it and never a token (exchange, mintFromCommand), and the
// refusal of a name carries the name alone. A caller that holds no logger of its own
// (sandbox.Options.Log is one) says it on slog.Default.
func sayLeftOut(log *slog.Logger, role AppRole, owner, reason string, status error) {
	key := leftOutDirectory{role: role, owner: strings.ToLower(strings.TrimSpace(owner)), reason: reason}
	saidLeftOutMu.Lock()
	said := saidLeftOut[key]
	saidLeftOut[key] = true
	saidLeftOutMu.Unlock()
	if said {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	log.Warn("appauth: an owner's directory is left out of the role's gh bundle",
		"app", string(role), "owner", owner, "reason", reason, "status", status.Error())
}

// noDirectoryReason is the reason an owner is left out of a bundle because its name is no
// directory's (bundleDirs), beside the reasons a mint's failure gives (leaveOutReason).
const noDirectoryReason = "no directory name"

// leaveOutReason is why a mint's failure is GitHub's definitive answer about the owner's
// installation, which leaves that owner's directory out of a bundle (mintBundle), and "" for
// every failure that is not one. Four answers are: the App is installed on no such account
// (ErrNotInstalled, the secrets broker's release naming no installation among it, which it gives
// a suspended one); the installation's account suspended it (errInstallationSuspended, read
// from the suspended_at of the installation itself before any token is asked of it, and never
// from a 403 to the token request, which is also GitHub's secondary rate limit); the
// installation is granted none of what the lease asks for (errGrantedNone); and GitHub
// refuses the narrowing the request carried, a permission or a repository
// (ErrNarrowingRefused, NarrowingRefused).
//
// Nothing else is: GitHub's own trouble — an outage (a 5xx, a 408, a 429), no answer at all, any
// rate limit, the 403 of its secondary limit among them (TransientError) — and every failure the
// daemon cannot read as an answer about the installation fail the bundle. That costs a retry and
// nothing more: a refresh that fails keeps the role's last tokens, which last the hour, and is
// tried again a minute later, where a directory left out on a blip narrows a role's reach with
// nothing for anyone to read it by.
func leaveOutReason(err error) string {
	cause, left := leaveOutCause(err)
	if !left {
		return ""
	}
	return leaveOutReasons[cause]
}

// leaveOutCause is which answer about the owner's installation err is, and false for every
// failure that is no such answer, GitHub's trouble first (TransientError). Every branch reads
// it, so the words a cause is said in decide nothing.
func leaveOutCause(err error) (leaveOut, bool) {
	var trouble *TransientError
	switch {
	case errors.As(err, &trouble):
		return 0, false
	case errors.Is(err, ErrNotInstalled):
		return leaveOutNotInstalled, true
	case errors.Is(err, errInstallationSuspended):
		return leaveOutSuspended, true
	case errors.Is(err, errGrantedNone):
		return leaveOutGrantedNone, true
	case errors.Is(err, ErrNarrowingRefused):
		return leaveOutNarrowingRefused, true
	}
	return 0, false
}

// leaveOut is one answer about an owner's installation that leaves that owner's directory out of
// a bundle (leaveOutCause).
type leaveOut int

const (
	leaveOutNotInstalled leaveOut = iota + 1
	leaveOutSuspended
	leaveOutGrantedNone
	leaveOutNarrowingRefused
)

// leaveOutReasons is how each cause is said on log (sayLeftOut, sayRepositoriesLeftOut). A
// deployment's checks read these words in the daemon's log, so they are a variable: a test
// changes one and shows that no bundle changes with it
// (TestTheRetryReadsTheRefusalAndNotItsWords).
var leaveOutReasons = map[leaveOut]string{
	leaveOutNotInstalled:     "not installed",
	leaveOutSuspended:        "suspended",
	leaveOutGrantedNone:      "granted none",
	leaveOutNarrowingRefused: "narrowing refused",
}

// The reasons a repository of the claim is left out of its owner's lease
// (sayRepositoriesLeftOut): the owner's installation minted no lease naming it alone
// (heldEntry), or the owner's lease was refused even without the repositories outside its
// installation and the issue's own owner holds the lease of the issue's repository alone
// (mintBundle).
const (
	outsideInstallationReason = "outside the installation"
	issueAloneReason          = "the issue's repository alone"
)

// sayRepositoriesLeftOut says on log, at warn, each repository of hold that kept does not name,
// by its owner/name, with reason and status, once per App role, repository and reason for the life
// of the process, as sayLeftOut says a directory (saidLeftOut holds both).
func sayRepositoriesLeftOut(log *slog.Logger, role AppRole, hold dirLease, kept []string, reason string, status error) {
	if log == nil {
		log = slog.Default()
	}
	for _, repository := range hold.repositories {
		if slices.Contains(kept, repository) {
			continue
		}
		name := hold.owner + "/" + repository
		key := leftOutDirectory{role: role, owner: name, reason: reason}
		saidLeftOutMu.Lock()
		said := saidLeftOut[key]
		saidLeftOut[key] = true
		saidLeftOutMu.Unlock()
		if !said {
			log.Warn("appauth: a repository of the claim is left out of the role's gh bundle",
				"app", string(role), "repository", name, "reason", reason, "status", status.Error())
		}
	}
}
