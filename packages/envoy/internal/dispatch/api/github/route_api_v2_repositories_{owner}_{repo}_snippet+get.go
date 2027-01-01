package github

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	dispatchgithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Sight: core.SightFilteredForAPI,
		OwnerRules: []store.OwnerRule{
			dispatchgithub.OwnerReadsSnippetAuthority, dispatchgithub.OwnerClaimsSnippetRead,
			dispatchgithub.OwnerReadsSnippetCache, dispatchgithub.OwnerPublishesSnippetRead,
		},
		Read: core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI,
			WriteNote: "Writes only GitHub file/ref caches, visibility decisions, reader proofs and finite read claims, which cache GitHub state and change no Dispatch project or document, " +
				"and, for a verified browser person whose linked GitHub account's access token has expired, that token's refresh in github_connections (github.Connections.Refresh): " +
				"the claim of the connection, then the rotated sealed token pair, reconnect_required with both tokens removed, or the claim's release where GitHub spent nothing. " +
				"No read-only token reaches the refresh: snippetReader links a verified browser person's account alone."},
		Description: "Read the lines of a GitHub file link as snippet {commit, path, lines}, or snippet null. " +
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
			"Cache hits never renew evidence. Denials and null visibility retry after one minute. " +
			"Both API versions send Cache-Control: private, no-store. Answers with lines include the numeric repository id and " +
			"remaining authority in whole milliseconds. No ETag permits reuse without a current authority check. " +
			"Unreadable, oversized, nontext and out-of-range files all answer null. " +
			"Invalid repository names are 400 INVALID_REPOSITORY. Invalid blobs or line ranges are 400 INVALID_QUERY.",
		Handler:  (&Server{Server: s}).getGitHubSnippet,
		Resource: "snippet", Kind: core.KindSingletonForAPI,
		Query: gitHubSnippetQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: gitHubSnippetAnswer{},
			NoETag: "Every answer requires current authority and carries its remaining lifetime.",
			Headers: map[string]string{
				"Cache-Control": "private, no-store",
				contracts.GitHubSnippetRepositoryIDHeader: "Present with lines. The numeric GitHub repository id as a decimal string.",
				contracts.GitHubSnippetValidityMSHeader:   "Present with lines. Remaining authority in milliseconds, rounded down. Measure from request start, not response arrival.",
			},
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.GitHubSnippetLinkInvalid, Code: apicode.InvalidQuery},
		},
	}
})
