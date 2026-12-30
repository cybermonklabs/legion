package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/going-lines", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Going:    goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight:    sightOwn,
		Resource: "going-lines", Kind: kindComputation, NoRequestKey: true,
		Description: "Name the first line of the command bar for the words a person typed: search when they name a thing to find, " +
			"ask when they ask a question, do when they ask to change what Dispatch holds, and file when they ask only " +
			"for new issues. An issue key alone is search with no decision. Other words cost no chat-model call: one " +
			"typed-decision call of three questions asked together, what the words ask to write, whether they tell the " +
			"assistant to do something, and whether they ask a question, and beside it the change planner's choice of the " +
			"catalogue's writes, one typed-decision call and then more as the words ask for more writes. The server keeps " +
			"no cache and no budget for them, so a page asks only after a pause in typing, and never twice for the same " +
			"words. When the decision gives no answer within 500 ms the line is ask and decided is false. For a do line " +
			"whose choice came within 450 ms of the words, changes names each write that the change planner chose for " +
			"them, in the order chosen: its operation in the command bar's catalogue and what it does, in the first " +
			"clause of its route's description. planner is true when the words ask for more writes than changes names, so " +
			"that only the run's full plan holds them all, and more is how many more writes the decision counted. Its " +
			"count stops at four, which stands for four or more, so more is then the fewest there are. These say what the " +
			"line understood, not what the run will do: only the run's plan states its changes, and nothing is written " +
			"before it is approved. A line of another kind, or a choice that did not come in time, names no change. " +
			"context is the page, as a command-bar run takes it. It writes nothing.",
		Handler:     s.postGoingLine,
		GoingExempt: goingWriteReadAsPost,
		Body:        requestBody{Kind: bodyJSON, Type: goingLineInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: goingLine{}},
		Scope:       scopeDeployment,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, goingWordsBlankRefusal, valuePastBoundRefusal, bodyProjectMalformedRefusal,
		},
	}
})
