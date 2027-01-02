package conversations

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func refuseCommentList(ctx context.Context, in *comments.ListInput) error {
	sent, owner := in.Address().Query(), ""
	for _, key := range []string{"issue", "artifact", "ids", "agent"} {
		switch {
		case !sent.Has(key), key == "agent" && (owner == "issue" || owner == "artifact"):
		case owner != "":
			return apicode.RefuseInput(key, apicode.InvalidInput, "%s and %s each name a list of their own: send one of issue, artifact, agent and ids, or agent beside issue or artifact", owner, key)
		default:
			owner = key
		}
	}
	threads := in.ReplyTo == "none"
	switch {
	case owner == "":
		return apicode.RefuseInput("issue", apicode.InvalidInput, "name whose comments to list: send one of issue, artifact, agent and ids")
	case slices.Contains(in.Include, "replies") && !threads && owner != "ids":
		return apicode.RefuseInput("include", apicode.InvalidInput, "include=replies needs reply_to=none or ids: this list has each reply as a row of its own")
	case in.ByActivity() && !threads:
		return apicode.RefuseInput("sort", apicode.InvalidInput, "sort by last_activity_at needs reply_to=none: it is the order of whole threads")
	case in.Among != "" && (!threads || owner != "issue"):
		return apicode.RefuseInput("among", apicode.InvalidInput, "among needs issue and reply_to=none: it is a view of an issue's threads")
	case in.Ask != "" && owner != "issue":
		return apicode.RefuseInput("ask", apicode.InvalidInput, "ask=none needs issue: it leaves out what stands under the questions of an issue")
	case in.Unread && (!threads || in.Agent == ""):
		return apicode.RefuseInput("unread", apicode.InvalidInput, "unread=true needs agent and reply_to=none: it keeps the threads in which an agent wrote something new")
	}
	return cmp.Or(
		apiform.RefuseFormAtCut(ctx, owner == "ids", "ids", "comments are read by their ids at the present only"),
		apiform.RefuseFormAtCut(ctx, in.Agent != "", "agent", "the conversations with an agent are read at the present only"),
		apiform.RefuseFormAtCut(ctx, in.ByActivity(), "sort", "the order of last_activity_at is read at the present only"),
		apiform.RefuseFormAtCut(ctx, in.Among != "", "among", "the views of an issue's threads are read at the present only"),
	)
}

// commentListingOf is the list that in names, where the viewer sees the issue or the document.
func commentListingOf(ctx context.Context, q core.Queryer, viewer model.Viewer, in *comments.ListInput) (commentListing, error) {
	var listing commentListing
	caller, _, admitted := core.AdmittedCallerIn(ctx)
	if !admitted {
		return listing, core.ErrNoAdmittedCaller
	}
	if in.Agent != "" {
		if err := core.RouteScopeRefusal(caller.Credential, routing.Scopes{model.ScopePerson}); err != nil {
			return listing, err
		}
		person, err := core.ActingPersonOf(ctx, q, caller, "")
		if err != nil {
			return listing, err
		}
		listing.withAgent(person, viewer, in)
	}
	// The condition of these two names the first comments of threads, and the replies come by them.
	byThread := in.Agent != ""
	switch {
	case in.Artifact != "":
		onText, err := listing.ofSeenDocument(ctx, q, viewer, in.Artifact)
		if err != nil {
			return listing, err
		}
		byThread = byThread || onText
	case in.Issue != "":
		if err := refuseUnseenIssue(ctx, q, viewer, in.Issue); err != nil {
			return listing, err
		}
		listing.ofIssue(in)
	case len(in.IDs) > 0:
		ids := make([]string, 0, len(in.IDs))
		for _, id := range in.IDs {
			if whole, valid := access.CanonicalID(id); valid {
				ids = append(ids, whole)
			}
		}
		listing.byID(caller, viewer, ids)
	}
	switch {
	case in.ReplyTo == "none":
		listing.firstAlone()
	case byThread:
		listing.wholeThreads()
	}
	if in.Agent != "" {
		readable := listing.readable(caller, viewer)
		listing.keep(readable("listed"))
		listing.replies = " and " + readable("reply")
	}
	return listing, nil
}

func refuseUnseenIssue(ctx context.Context, q core.Queryer, viewer model.Viewer, issue string) error {
	held := false
	if project, _ := contracts.IssueProject(issue); viewer.Reads(project) {
		var err error
		if held, err = core.IssueHeld(ctx, q, issue); err != nil {
			return err
		}
	}
	if !held {
		return core.IssueNotFoundV2(issue)
	}
	return nil
}

var seenDocumentQuery = `
	select issue_key, session_id from artifacts
	where id = $1::uuid and (` + access.EveryRowSeen("$2") + ` or ` + access.DocumentClause("artifacts", "$2") + `)`

// ofSeenDocument keeps the comments of a document that the viewer sees. onText is whether these are the threads on its text, as an
// issue's document has them, and not comments of its own.
func (listing *commentListing) ofSeenDocument(ctx context.Context, q core.Queryer, viewer model.Viewer, id string) (onText bool, err error) {
	document, valid := access.CanonicalID(id)
	if !valid {
		return false, core.ArtifactNotFound()
	}
	owner := model.Artifact{ID: document}
	err = q.QueryRow(ctx, seenDocumentQuery, document, access.VisibilityArgument(viewer)).Scan(&owner.IssueKey, &owner.SessionID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, core.ArtifactNotFound()
	case err != nil:
		return false, fmt.Errorf("read whose document %s is: %w", document, err)
	case owner.IssueKey != nil:
		listing.onTheTextOf(*owner.IssueKey, document)
		return true, nil
	}
	listing.ofDocument(document)
	return false, core.RefuseNoProjectDocument(core.ApiV2, owner)
}
