package privacy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

// repositoryAdmissionCaller is one of the daemon's caller kinds (githubrate.WithCaller,
// internal/daemon's rate reading): the start rule's read of GitHub's id for a repository's name,
// its token's mint included, which the reading counts its calls on the installation the token is
// of by.
const repositoryAdmissionCaller = "repository_admission"

// IssueReader is the daemon's own Dispatch read of one issue's row (dispatch.Client.IssueRow).
type IssueReader interface {
	IssueRow(ctx context.Context, key string) (dispatch.Issue, error)
}

// RepositoryReads is what AdmitsRepository reads beside the gate's own privacy reader. The daemon
// sets it once its workflow has opened (SetRepositoryReads), before any start, with its own Dispatch
// and GitHub credentials. A gate with no Issues, Recorded or GitHub holds every closing or private
// start as unread.
type RepositoryReads struct {
	// Issues reads the issue's row, whose ResolvedRepo is the repository Dispatch resolves it to now.
	Issues IssueReader
	// Recorded is the repository the start itself works for the issue: the record's (the daemon's
	// repositoryOf), or the one Dispatch resolved for an issue the workflow does not record.
	Recorded func(ctx context.Context, issue string) (ghrepo.Repository, error)
	// GitHub is the daemon's own GitHub client of repository's REST API (githubrest.RepositoryAPI),
	// on a token minted for that repository's owner.
	GitHub func(ctx context.Context, repository ghrepo.Repository) (githubrest.Client, error)
	// Same is whether two names are one repository through the deployment's repository_renames
	// (ghrepo.Renames.Same); nil compares the names without case alone.
	Same func(a, b string) bool
	// Serving is the name GitHub holds a repository under now through those renames
	// (ghrepo.Renames.Serving), which the id read asks; nil asks the name itself.
	Serving func(ghrepo.Repository) ghrepo.Repository
	// Log takes the line of each hold, once for each claim while its hold and code stay the same;
	// nil writes none.
	Log *slog.Logger
}

// SetRepositoryReads gives the start rule its reads (AdmitsRepository).
func (g *Gate) SetRepositoryReads(reads RepositoryReads) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repositories = reads
}

// AdmitsRepository is the start rule of a closing or private project (R3): each act that starts
// work for issue asks it first and starts only on "": the create of a pod (the supervisor's launch
// gate and the placement router's Spawn and Resume), the start of a role in a pod (the Sandbox
// runtime's launcher start), a publish to the role topic of the issue's claim (the outbox) and the
// delivery of a pending task (the supervisor's task hold). A held create or launch is tried again at
// the gate's next signal, a held publish waits on its row's backoff, and a held delivery stays
// pending.
//
// While the gate's last read is closing or private, each call makes its own reads for its one start
// and takes none of them from the record, the workflow's view or the gate's cache: the issue's row
// (its ResolvedRepo) and the privacy answer (its admitted_repositories), with the daemon's own
// Dispatch credential, and GitHub's answer for the resolved repository's name, with the daemon's
// own GitHub credential. The work starts only when the record names the repository Dispatch
// resolves the issue to, an admitted entry names that repository, and GitHub's id for the name
// equals that entry's id, each name taken through the deployment's repository_renames before it is
// compared (Same, Serving). GitHub's answer counts only where its full_name is the name asked, in
// any case: the read follows a redirect as Go's client does (githubrest.HTTPClient), so an old
// name's 301 answers the renamed repository, whose full_name differs, and that holds the start.
//
// Each of these holds it: an issue with no resolved repository, a record that names another
// repository than Dispatch's answer (until intake corrects the record), a repository no admitted
// entry names, and an id that differs from every admitted entry's for the name (a rename and a
// reuse of the name) hold as RepositoryNotAdmitted; any read that fails, a privacy answer that is no
// longer closing or private or carries no admitted set, and a gate with no reads hold as
// RepositoryUnread. After a last read of public, or with no reader, it reads nothing and holds
// nothing (R5); the gate's other holds decide such a start.
//
// A hold is logged once for the issue while it lasts; AdmitsClaim, which every act of a claim's
// start asks, logs it once for the claim.
func (g *Gate) AdmitsRepository(ctx context.Context, issue string) Reason {
	return g.AdmitsClaim(ctx, issue, "")
}

// AdmitsClaim is AdmitsRepository for a start of claim, an issue's claim token: the rule is the
// same, and its hold is logged once for that claim while it lasts (noteAdmission), whichever of the
// claim's acts asks, so the acts of one claim's start share one line and each claim of an issue
// writes its own. An empty claim logs by the issue, as AdmitsRepository does.
func (g *Gate) AdmitsClaim(ctx context.Context, issue, claim string) Reason {
	if g.reader == nil {
		return ""
	}
	switch g.Last().Privacy.State {
	case dispatch.PrivacyClosing, dispatch.PrivacyPrivate:
	default:
		return ""
	}
	g.mu.Lock()
	reads := g.repositories
	g.mu.Unlock()
	reason, repository, code := g.admits(ctx, reads, issue)
	g.noteAdmission(reads.Log, issue, claim, reason, repository, code)
	return reason
}

// admits is AdmitsRepository's rule for a closing or private last read: the hold, the repository
// Dispatch resolved the issue to ("" before that read answers) and the hold's code, an identifier
// that names no content.
func (g *Gate) admits(ctx context.Context, reads RepositoryReads, issue string) (Reason, string, string) {
	if reads.Issues == nil || reads.Recorded == nil || reads.GitHub == nil {
		return RepositoryUnread, "", "REPOSITORY_READS_UNSET"
	}
	same := reads.Same
	if same == nil {
		same = strings.EqualFold
	}
	row, err := reads.Issues.IssueRow(ctx, issue)
	if err != nil {
		return RepositoryUnread, "", dispatchCode(err, "ISSUE_UNREAD")
	}
	if row.ResolvedRepo == "" {
		return RepositoryNotAdmitted, "", "NO_RESOLVED_REPOSITORY"
	}
	resolved, err := ghrepo.Parse("the repository Dispatch resolves "+issue+" to", row.ResolvedRepo)
	if err != nil {
		return RepositoryNotAdmitted, "", "RESOLVED_REPOSITORY_MALFORMED"
	}
	name := resolved.String()
	recorded, err := reads.Recorded(ctx, issue)
	if err != nil {
		return RepositoryUnread, name, "RECORD_UNREAD"
	}
	if !same(recorded.String(), name) {
		return RepositoryNotAdmitted, name, "RECORD_NAMES_ANOTHER_REPOSITORY"
	}
	answer, err := g.reader.ProjectPrivacy(ctx, g.project)
	if err != nil {
		return RepositoryUnread, name, dispatchCode(err, "PRIVACY_UNREAD")
	}
	if answer.State != dispatch.PrivacyClosing && answer.State != dispatch.PrivacyPrivate {
		return RepositoryUnread, name, "NOT_CLOSING_OR_PRIVATE"
	}
	if answer.AdmittedRepositories == nil {
		return RepositoryUnread, name, "ADMITTED_REPOSITORIES_ABSENT"
	}
	if !slices.ContainsFunc(answer.AdmittedRepositories, func(admitted dispatch.AdmittedRepository) bool { return same(admitted.Repository, name) }) {
		return RepositoryNotAdmitted, name, "NOT_ADMITTED"
	}
	asked := resolved
	if reads.Serving != nil {
		asked = reads.Serving(resolved)
	}
	ctx = githubrate.WithCaller(ctx, repositoryAdmissionCaller)
	client, err := reads.GitHub(ctx, asked)
	if err != nil {
		return RepositoryUnread, name, "GITHUB_TOKEN_UNREAD"
	}
	id, err := readRepositoryID(ctx, client, asked)
	switch {
	case errors.Is(err, errRepositoryNamedOtherwise):
		return RepositoryNotAdmitted, name, "GITHUB_NAMES_ANOTHER_REPOSITORY"
	case err != nil:
		return RepositoryUnread, name, githubCode(err)
	case !slices.ContainsFunc(answer.AdmittedRepositories, func(admitted dispatch.AdmittedRepository) bool {
		return admitted.RepositoryID == id && same(admitted.Repository, name)
	}):
		return RepositoryNotAdmitted, name, "REPOSITORY_ID_DIFFERS"
	}
	return "", name, ""
}

// errRepositoryNamedOtherwise is GitHub's answer for a name whose repository GitHub names
// otherwise: the target of a renamed or moved repository's redirect, which the read follows.
var errRepositoryNamedOtherwise = errors.New("privacy: GitHub answered a repository it names otherwise")

// readRepositoryID is GitHub's id for name (GET /repos/{owner}/{name}) through client, whose API is
// name's REST base (githubrest.RepositoryAPI): only an answer whose full_name is name, in any case,
// and whose id is positive. An answer other than 2xx is the client's *githubrest.Answer.
func readRepositoryID(ctx context.Context, client githubrest.Client, name ghrepo.Repository) (int64, error) {
	var answer struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	}
	if err := client.Get(ctx, "", &answer); err != nil {
		return 0, err
	}
	if !strings.EqualFold(answer.FullName, name.String()) {
		return 0, fmt.Errorf("%w: asked %s, answered %s", errRepositoryNamedOtherwise, name, answer.FullName)
	}
	if answer.ID <= 0 {
		return 0, fmt.Errorf("privacy: GitHub's answer for %s carries no repository id", name)
	}
	return answer.ID, nil
}

// noteAdmission logs a hold once for each claim while its hold and code stay the same, with
// identifiers alone, and forgets the claim's hold once its start is admitted. A start that names
// no claim is keyed by its issue.
func (g *Gate) noteAdmission(log *slog.Logger, issue, claim string, reason Reason, repository, code string) {
	key := cmp.Or(claim, issue)
	g.mu.Lock()
	if reason == "" {
		delete(g.repositoryHolds, key)
		g.mu.Unlock()
		return
	}
	held := string(reason) + " " + code
	if g.repositoryHolds[key] == held {
		g.mu.Unlock()
		return
	}
	if g.repositoryHolds == nil {
		g.repositoryHolds = map[string]string{}
	}
	g.repositoryHolds[key] = held
	g.mu.Unlock()
	if log != nil {
		log.Warn("privacy: a start is held until its repository is admitted", "project", g.project, "issue", issue, "claim", claim,
			"repository", repository, "reason", reason, "code", code)
	}
}

// dispatchCode is a failed Dispatch read's identifier: Dispatch's refusal code, else fallback.
func dispatchCode(err error, fallback string) string {
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Code != "" {
		return refusal.Code
	}
	return fallback
}

// githubCode is a failed GitHub read's identifier: GitHub's status, else that it gave no answer.
func githubCode(err error) string {
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		return fmt.Sprintf("GITHUB_%d", answer.Status)
	}
	return "GITHUB_UNANSWERED"
}
