// Package snippets declares the read of the lines that a GitHub file link names. Package github of
// internal/dispatch/api holds the handler (SnippetOperations). GET /repositories/{owner}/{repo}/snippet,
// which reads the same lines, declares the policy and the texts that stand here too.
package snippets

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("snippets", routing.Policy{})

var Read = routing.Declare(Operations, routing.Operation[ReadInput, Answer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/snippets",
		Description: ReadText + "repo names the repository, owner/name. " +
			"An answer that names its caller in Dispatch-Caller sends Cache-Control: private, no-store. " +
			"One that names none, such as the 401 without a sign-in, sends no Cache-Control. " + AnswerText,
	},
	Policy: routing.Policy{
		Versions:   routing.OnlyV2,
		Resource:   "snippets",
		Kind:       routing.KindSingleton,
		Caller:     routing.Caller{Kind: routing.CallerSignedIn},
		Sight:      routing.SightFiltered,
		OwnerRules: OwnerRules,
		Read:       ReadClass,
		Refusals:   Refusals,
	},
	Answers: routing.AnswerForm{NoETag: NoETag, Headers: Headers},
})

// ReadInput names the repository, as owner/name, the ref and the path of its file, as a link names them
// after blob/, and the lines, counted from 1: From alone where To is left out.
type ReadInput struct {
	routing.Chain
	Repo string                `query:"repo" required:"true"`
	Blob string                `query:"blob" required:"true"`
	From int                   `query:"from" required:"true" minimum:"1" maximum:"2147483647"`
	To   routing.Optional[int] `query:"to" minimum:"1" maximum:"2147483647"`
}

// Answer is the lines, or no snippet. RepositoryID and ValidityMS are sent with lines alone.
type Answer struct {
	CacheControl string `header:"Cache-Control"`
	RepositoryID string `header:"X-Dispatch-Snippet-Repository-ID"`
	ValidityMS   string `header:"X-Dispatch-Snippet-Validity-Ms"`
	Body         GitHubSnippetAnswer
}

type GitHubSnippetAnswer struct {
	Snippet *GitHubSnippetLines `json:"snippet"`
}

type GitHubSnippetLines struct {
	Commit string   `json:"commit"`
	Path   string   `json:"path"`
	Lines  []string `json:"lines"`
}

// CacheControl keeps lines out of every cache, where they would outlive the authority that they were
// read under.
const CacheControl = "private, no-store"

// NoETag is why no answer carries an ETag.
const NoETag = "Every answer requires current authority and carries its remaining lifetime."

var (
	Headers = map[string]string{
		"Cache-Control": CacheControl,
		contracts.GitHubSnippetRepositoryIDHeader: "Present with lines. The numeric GitHub repository id as a decimal string.",
		contracts.GitHubSnippetValidityMSHeader:   "Present with lines. Remaining authority in milliseconds, rounded down. Measure from request start, not response arrival.",
	}
	OwnerRules = []ownerrule.Rule{
		github.OwnerReadsSnippetAuthority, github.OwnerClaimsSnippetRead,
		github.OwnerReadsSnippetCache, github.OwnerPublishesSnippetRead,
	}
	Refusals = []apicode.Refusal{
		{Condition: apicode.RepositoryPathInvalid, Code: apicode.InvalidRepository},
		{Condition: apicode.GitHubSnippetLinkInvalid, Code: apicode.InvalidQuery},
	}
	ReadClass = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory,
		WriteNote: "Writes only GitHub file/ref caches, visibility decisions, repository generations, reader proofs and finite read claims, which cache GitHub state and change no Dispatch project or document, " +
			"and, for a verified browser person whose linked GitHub account's access token has expired, that token's refresh in github_connections (github.Connections.Refresh): " +
			"the claim of the connection, then the rotated sealed token pair, reconnect_required with both tokens removed, or the claim's release where GitHub spent nothing. " +
			"No read-only token reaches the refresh: snippetReader links a verified browser person's account alone."}
)

const ReadText = "Read the lines of a GitHub file link as snippet {commit, path, lines}, or snippet null. " +
	"blob contains the ref and path. A ref of " + commitid.Words + ", names a commit, and uppercase digits are read as lowercase. Other refs use the shortest " +
	"split that resolves to a commit containing the file, including branch names with slashes. " +
	"One GraphQL request resolves all candidates and reads repository identity, visibility and file bytes together. " +
	"from and to count lines from 1. Omit to for one line. " +
	"Every request first requires a visible Dispatch project that names this repository. Project metadata is only a filter. " +
	"PUBLIC requires GitHub-confirmed public visibility. PRIVATE and INTERNAL also require a verified browser principal " +
	"with a linked GitHub account and a current proof under that user's token. Machine and header identities are public-only. " +
	"Missing visibility grants nothing. Immutable bytes use a shared bounded PostgreSQL cache, independently of authority. " +
	"Branches stay fresh for 15 seconds. Durable claims share cold reads and authority rechecks across processes. " +
	"Visibility lasts 24 hours. Private proofs last one hour at most, capped by token expiry. Invalidation generations end older evidence. " +
	"Cache hits never renew evidence. Denials and null visibility retry after one minute. "

const AnswerText = "Answers with lines include the numeric repository id and " +
	"remaining authority in whole milliseconds. No ETag permits reuse without a current authority check. " +
	"Unreadable, oversized, nontext and out-of-range files all answer null. " +
	"Invalid repository names are 400 INVALID_REPOSITORY. Invalid blobs or line ranges are 400 INVALID_QUERY."
