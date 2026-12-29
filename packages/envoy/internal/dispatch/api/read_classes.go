package api

import (
	"github.com/sjawhar/envoy/internal/contracts"
)

const asOfCallerRow = "GET /api/v1/whoami"

const asOfCallerV2Row = "GET /api/v2/me"

func asOfCallerRows(name string) bool {
	return name == asOfCallerRow || name == asOfCallerV2Row
}

const asOfMemberReadsRow = "GET /api/v1/reference-reads"
const asOfMemberReadsV2Row = "GET /api/v2/reference-reads"

func asOfMemberReadsRows(name string) bool {
	return name == asOfMemberReadsRow || name == asOfMemberReadsV2Row
}

func callerIntrospectionRoutes(name string) bool {
	switch name {
	case "GET " + OpenAPIV2Path, "POST /api/v2/me/capability-checks", "GET /api/v2/me/invocations/{id}":
		return true
	}
	return false
}

const asOfMemberReadsDescription = "This route keeps no history of its own and answers no as_of; it refuses as_of with 400 QUERY_KEY_UNKNOWN. " +
	"A read-only token that carries a cut reaches each single read named, which answers it as its own route answers that token: " +
	"at the cut where that route answers as_of, otherwise 403 " + contracts.DispatchAsOfTokenNotServed + " in that member's body."

const asOfSearchAtACut = "At a cut the search reads the text that each item had at the cut: the keyword legs read the keyword table of past text, " +
	"and the document keyword leg reads each document's newest version at the cut. " +
	"A search at a past time finds comments and documents by their words alone. " +
	"Their hits have no own-window meaning score and no block_id. " +
	"A search at a cut of only comments, documents or both takes no meaning slot and makes no embedding call. " +
	"Its keyword answer has no degraded marker, even with no configured embedder. " +
	"Issues, asks and messages still match by words and meaning. " +
	"Their meaning legs use an item's window only when the item did not change after the cut. " +
	"The window must have been embedded by then with the query's model. " +
	"A post deleted after the cut gives no hit and no snippet. " +
	"Its keyword legs match what websearch_to_tsquery matches, so a keyword hit holds each plain word of a query that writes no OR, and its meaning legs hold their hits to none of the query's words; total counts every match, with no cap and no total_capped. " +
	"Until the fill of the keyword table reaches the cut, a search at the cut is 409 " + contracts.DispatchAsOfSearchNotFilled + ". " +
	"Its " + contracts.DispatchAsOfFilledThroughHeader + " header names the time that the fill reached, where the fill reached a time."

const (
	asOfDeletedMessageAtACut = "A message deleted after the cut reads as deleted, with its deleted_at, and the answer leaves out its body and names it in " +
		contracts.DispatchAsOfAbsentHeader + "."
)

func asOfPostHistoryAtACut(post string) string {
	return "At a cut the route answers only the entries that the " + post + "'s edits and deletes at or before the cut wrote, newest first, paged by ?before= as now. " +
		"deleted_at and deleted_by are the " + post + "'s present values, so a " + post + " deleted after the cut answers as a deleted " + post + " answers now."
}

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,
