import type { Json200, Op } from "../../api/paths";

/**
 * The Overview's shapes, read out of the generated document and never declared here.
 *
 * An earlier version of this file hand-wrote the response. That assertion, with the cast in
 * `overview-reads.ts`, stood between the page and the contract: it declared `openByReason` a
 * plain array where the document says `["array", "null"]`, so the compiler could not see that
 * `row.openByReason.length` dereferences a null the server really sends (a merge row leaves it
 * unset, and Go encodes a nil slice as null). Deriving every type from the document is what
 * makes that disagreement a type error rather than a page that throws on its first real
 * response.
 */
export type OverviewRead = Json200<Op<"/api/v2/overview", "get">>;

export type Claims = OverviewRead["claims"];
export type Coverage = Claims["merged"];
export type IssueRow = NonNullable<OverviewRead["rows"]>[number];
export type DoneIssue = NonNullable<OverviewRead["doneByIssue"]>[number];
export type NotMergedGroup = NonNullable<
  NonNullable<OverviewRead["notMerged"]>["groups"]
>[number];
