// packages/envoy-client/src/dispatch-commands/issue-listing.ts
//
// `dispatch issues`: one project's issues, one line each or one JSON object, and the row each line
// and each JSON member is made of. issues.ts holds the commands that write an issue, and
// `printsJson`, which says when this command's whole output is JSON.

import type { IssueRouteStatus, IssueSummary } from "@legion/contracts";
import { DEFAULT_ISSUE_PAGE_LIMIT } from "@legion/contracts";
import { AnswerCut } from "../dispatch-http";
import { pageSummaryText } from "../search-answer";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalBoolean,
  optionalNumber,
  optionalPriorityFilter,
  optionalString,
  stringArg,
} from "./context";
import { printsJson } from "./issues";
import {
  claimText,
  holdsSession,
  type LiveAgents,
  liveAgents,
  priorityText,
  progressText,
  routeText,
} from "./render-issue";

/** A Unicode format character (Cf), which `breaksRow` quotes. */
const FORMAT_CHARACTER = /\p{Cf}/u;

/** Whether a title, a label or a holder's name holds what can split an issue's one-line row or
 *  forge a part of it: the ` · ` that parts the row, the `, ` that parts the labels, a `"` that
 *  opens or closes a quoted part, any control or line-separating character (C0, DEL, C1 with
 *  U+0085, U+2028, U+2029), and any Unicode format character (Cf: a zero-width or bidirectional
 *  mark, which can hide or reorder what a row shows). Lookalikes of `·` are left out: the row
 *  prints the parent as a part of its own. Dispatch trims only a title's ends (`issue_create.go`,
 *  `issue_patch.go`) and a label's (`normalizeIssueLabels`), and an agent writes a session's
 *  title, which names a claim's holder, so a part holding any of them is printed quoted
 *  (`rowPart`), as a route's holder is: a title or a holder holding ` · child of ACME-9` then
 *  cannot read as a child's row, and a reader that skips what is in quotes skips each quoted part
 *  whole. */
function breaksRow(value: string): boolean {
  for (const character of value) {
    const code = character.codePointAt(0) ?? 0;
    if (code < 0x20 || (code >= 0x7f && code <= 0x9f) || code === 0x2028 || code === 0x2029) {
      return true;
    }
    if (character === "·" || character === "," || character === '"') return true;
    if (FORMAT_CHARACTER.test(character)) return true;
  }
  return false;
}

/** One part of a row as `breaksRow` says: as written, or quoted as JSON quotes it, with the three
 *  separators JSON leaves raw (U+0085, U+2028, U+2029) escaped too, so no quoted part splits the
 *  row for a reader that breaks lines on them. */
function rowPart(value: string): string {
  if (!breaksRow(value)) return value;
  return JSON.stringify(value).replace(
    /[\u0085\u2028\u2029]/g,
    (character) => `\\u${character.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

/** A member of a `dispatch issues` row's details: `{ [name]: value }`, null where Dispatch
 *  answered none, or nothing at all where a listing at a cut left the member out, since its null
 *  says something of the present (no route, nobody holds it, no reason) that the cut does not. */
function listedMember<K extends string>(
  name: K,
  value: string | null | undefined,
  atCut: boolean
): Partial<Record<K, string | null>> {
  if (value === undefined && atCut) return {};
  return { [name]: value ?? null } as Record<K, string | null>;
}

/** One issue of `dispatch issues` as the call's details carry it. A listing Dispatch answered at a
 *  cut (`atCut`), as it answers a token that carries one, leaves out where each route reaches
 *  (`Dispatch-As-Of-Absent`), and the row leaves those members out too (`listedMember`). */
function issueListingRow(row: IssueSummary, atCut: boolean) {
  return {
    key: row.key,
    title: row.title,
    status: row.status,
    priority: row.priority,
    // The priority the issue works at and the issue it takes it from, as Dispatch served them: a
    // Dispatch release that sends no `resolved_priority` sends no `priority_from` either, and the
    // JSON row then carries neither.
    resolved_priority: row.resolved_priority,
    priority_from: row.priority_from,
    parent: row.parent,
    labels: row.labels ?? [],
    open_asks: row.open_asks,
    claim: row.claim ?? null,
    route: row.route ?? null,
    ...listedMember("route_status", row.route_status, atCut),
    ...listedMember("route_holder", row.route_holder, atCut),
    ...listedMember("route_status_reason", row.route_status_reason, atCut),
    updated_at: row.updated_at,
    progress: row.progress,
  };
}

/**
 * What a line of `dispatch issues` says of the issue's route. A route that reaches a live session
 * changes nothing about the line; one that reaches nobody, or cannot be judged, is what the owner
 * audit reads. A listing read with a token that carries a cut answers as of that cut, and leaves
 * out where each route reaches (`Dispatch-As-Of-Absent`): its state is then absent, not null, and
 * the line names the route and says that the listing does not say whether it reaches anyone, so
 * it never reads as a route that reaches a live session.
 */
function listingRouteText(row: IssueSummary): string {
  const route = row.route ?? null;
  const status: string | null | undefined = row.route_status;
  if (route === null || status === "live" || status === null) return "";
  if (status === undefined) {
    return ` · route ${route} (the listing does not say whether it reaches anyone)`;
  }
  return ` · route ${routeText(row, { name: rowPart })}`;
}

/** One issue of `dispatch issues` as a line: its key, status, priority (`priorityText`) and
 *  title, its parent and labels, its open asks, its claim, its progress, and its route
 *  (`listingRouteText`). Each title, label and holder that could split the row is quoted
 *  (`rowPart`). */
function issueListingLine(row: IssueSummary, agents: LiveAgents | undefined): string {
  const claim = row.claim ?? null;
  const progress = progressText(row.progress, " · ");
  const labels = row.labels ?? [];
  const priority = priorityText(row);
  return (
    `${row.key} [${row.status}]${priority === undefined ? "" : ` ${priority}`} ` +
    rowPart(row.title) +
    // The help says each row carries its parent and labels: a root names no parent, so a reader
    // of the text tells the open roots from their children.
    (row.parent ? ` · child of ${row.parent}` : "") +
    (labels.length === 0 ? "" : ` · labels ${labels.map(rowPart).join(", ")}`) +
    (row.open_asks === 0
      ? ""
      : ` · ${row.open_asks} open ${row.open_asks === 1 ? "ask" : "asks"}`) +
    (claim === null ? "" : ` · claimed by ${claimText(claim, agents, { name: rowPart })}`) +
    (progress === "" ? "" : ` · ${progress}`) +
    listingRouteText(row)
  );
}

/** `dispatch issues`: one project's issues, filtered and paged as the arguments ask, as lines or,
 *  with `--json`, as one JSON object. */
export async function issuesCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, input } = context;
  const project = stringArg(args, "project");
  const status = optionalString(args, "status");
  const parent = optionalString(args, "parent");
  const label = optionalString(args, "label");
  const priority = optionalPriorityFilter(args, "priority");
  const updatedSince = optionalString(args, "updated_since");
  // The zod spec already refused anything but one of ISSUE_ROUTE_STATUSES.
  const routeStatus = optionalString(args, "route_status") as IssueRouteStatus | undefined;
  const filters = {
    project,
    ...(status === undefined ? {} : { status }),
    ...(parent === undefined ? {} : { parent }),
    ...(label === undefined ? {} : { label }),
    ...(priority === undefined ? {} : { priority }),
    ...(updatedSince === undefined ? {} : { updated_since: updatedSince }),
    ...(routeStatus === undefined ? {} : { route_status: routeStatus }),
  };
  // --all reads the whole filtered listing in one request, which Dispatch answers as a bare
  // array; argumentProblems has already refused it beside --limit or --offset. Everything
  // else pages exactly as before, the tool's schema having refused a limit outside
  // 1..MAX_ISSUE_PAGE_LIMIT and a negative or fractional offset.
  // A token that carries a cut is answered at its cut whatever this read sends, and the listing
  // learns that cut from the answer (`AnswerCut`).
  const cut = new AnswerCut();
  const page =
    optionalBoolean(args, "all") === true
      ? await client.listAllIssues(filters, cut).then((issues) => ({
          issues,
          total: issues.length,
          limit: issues.length,
          offset: 0,
        }))
      : await client.listIssuePage(
          filters,
          {
            limit: optionalNumber(args, "limit") ?? DEFAULT_ISSUE_PAGE_LIMIT,
            offset: optionalNumber(args, "offset") ?? 0,
          },
          cut
        );
  const { total, limit, offset } = page;
  const issues = page.issues ?? [];
  const atCut = cut.cut !== undefined;
  const listing = {
    issues: issues.map((row) => issueListingRow(row, atCut)),
    total,
    offset,
    limit,
  };
  if (printsJson(input.tool, args)) {
    return { text: JSON.stringify(listing), details: listing };
  }
  const agents = await liveAgents(
    client,
    issues.some((row) => holdsSession(row.claim))
  );
  const isPartial = offset !== 0 || issues.length !== total;
  const showing = !isPartial
    ? ""
    : issues.length === 0
      ? `showing 0-0 of ${total}`
      : pageSummaryText(offset, issues.length, total);
  return {
    text:
      issues.length === 0
        ? `No issues in ${project}.${isPartial ? ` (${showing})` : ""}`
        : [
            `${issues.length} ${issues.length === 1 ? "issue" : "issues"} in ${project}` +
              (isPartial ? ` (${showing})` : ""),
            ...issues.map((row) => issueListingLine(row, agents)),
          ].join("\n"),
    details: listing,
  };
}
