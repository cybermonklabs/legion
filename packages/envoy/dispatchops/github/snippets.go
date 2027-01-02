package github

import (
	"github.com/sjawhar/envoy/commitid"
	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/github/ownerrules"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// SnippetCacheControl is on every answer and every refusal of a snippet operation's handler, so no
// cache keeps lines past the authority that they were read under.
const SnippetCacheControl = "private, no-store"

// SnippetOutput is the answer of both snippet operations. RepositoryID and ValidityMS are sent with
// lines alone.
type SnippetOutput struct {
	CacheControl string `header:"Cache-Control"`
	RepositoryID string `header:"X-Dispatch-Snippet-Repository-ID"`
	ValidityMS   string `header:"X-Dispatch-Snippet-Validity-Ms"`
	Body         wire.GitHubSnippetAnswer
}

// Lines are the lines that a snippet operation reads, counted from 1: From alone where To is left out.
type Lines struct {
	From int                   `query:"from" minimum:"1" maximum:"2147483647"`
	To   routing.Optional[int] `query:"to" minimum:"1" maximum:"2147483647"`
}

const snippetReadText = "Read the lines of a GitHub file link as snippet {commit, path, lines}, or snippet null. " +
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

const snippetAnswerText = "Answers with lines include the numeric repository id and " +
	"remaining authority in whole milliseconds. No ETag permits reuse without a current authority check. " +
	"Unreadable, oversized, nontext and out-of-range files all answer null. " +
	"Invalid repository names are 400 INVALID_REPOSITORY. Invalid blobs or line ranges are 400 INVALID_QUERY."

var snippetRead = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory,
	WriteNote: "Writes only GitHub file/ref caches, visibility decisions, reader proofs and finite read claims, which cache GitHub state and change no Dispatch project or document, " +
		"and, for a verified browser person whose linked GitHub account's access token has expired, that token's refresh in github_connections (github.Connections.Refresh): " +
		"the claim of the connection, then the rotated sealed token pair, reconnect_required with both tokens removed, or the claim's release where GitHub spent nothing. " +
		"No read-only token reaches the refresh: snippetReader links a verified browser person's account alone."}

func snippetPolicy(resource string, versions routing.Versions) routing.Policy {
	return routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: versions,
		Sight: routing.SightFiltered,
		OwnerRules: []ownerrule.Rule{
			ownerrules.OwnerReadsSnippetAuthority, ownerrules.OwnerClaimsSnippetRead,
			ownerrules.OwnerReadsSnippetCache, ownerrules.OwnerPublishesSnippetRead,
		},
		Read:     snippetRead,
		Resource: resource, Kind: routing.KindSingleton,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, repositoryPathInvalidRefusal,
			{Condition: apicode.GitHubSnippetLinkInvalid, Code: apicode.InvalidQuery},
		},
	}
}

func snippetAnswers() routing.AnswerForm {
	return routing.AnswerForm{
		NoETag: "Every answer requires current authority and carries its remaining lifetime.",
		Headers: map[string]string{
			"Cache-Control": SnippetCacheControl,
			contracts.GitHubSnippetRepositoryIDHeader: "Present with lines. The numeric GitHub repository id as a decimal string.",
			contracts.GitHubSnippetValidityMSHeader:   "Present with lines. Remaining authority in milliseconds, rounded down. Measure from request start, not response arrival.",
		},
	}
}
