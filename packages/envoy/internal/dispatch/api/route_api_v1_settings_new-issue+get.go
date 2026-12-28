package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/settings/new-issue",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightFiltered,
	OwnerRules:  []store.OwnerRule{store.OwnerReadsNewIssueSettings},
	Description: "What the dashboard's search bar files a person's unmatched typed words as: {label, session}. PUT /api/v1/settings/new-issue sets both for the deployment. Until a pair is stored, DISPATCH_NEW_ISSUE_LABEL and DISPATCH_NEW_ISSUE_SESSION supply the values; unset fields are empty, and while any project is private so is the session for a caller who may not see it. Each upgraded process reads the stored pair, which survives a restart. An older server reads only its environment; wait until all processes are upgraded before writing the pair. Rolling back to an older server reads its environment but leaves the stored pair for a later upgrade. The bar writes the issue itself through the issue routes.",
	Handler:     (*server).getNewIssueSettings,
	Successor:   successorIs(http.MethodGet, "/settings/new-issue"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: newIssueSettings{}},
})
