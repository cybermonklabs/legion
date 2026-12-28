import { createHash } from "node:crypto";
import type {
  Agent,
  ClaimHolderLiveness,
  CommentEventPayload,
  DispatchEvent,
  GraphEdge,
  GraphEdgeKind,
  Issue,
  IssueAdvance,
  IssueClaim,
  IssueComponents,
  IssueCoverage,
  IssueDetails,
  IssueProgress,
  IssueReferencesAnswer,
  IssueRouteStatus,
  MessageEventPayload,
  ReferenceLink,
} from "@legion/contracts";
import {
  actorLabel,
  claimHolds,
  claimTakeableAt,
  graphNodeKey,
  ISSUE_ROUTE_STATUSES,
  issueReferenceSections,
  POINTER_KINDS,
} from "@legion/contracts";
import { DEFAULT_ISSUE_BACKLINKS_LIMIT } from "@legion/contracts/dispatch-tools-constants";
import { actorText, deletedMark, withEditedMark } from "../actor-text";
import { askAnswerText, textHead } from "../ask-answer";
import type { DispatchClient } from "../dispatch-http";
import { dispatchIssueRef } from "../dispatch-owner";
import { humanEditHead } from "../human-edit";
import { LEFT_OUT, leftOutAt, orLeftOut, type ReadCut } from "./as-of";
import { approvalLine, documentListLines } from "./document-targets";
import { linkFor } from "./links";
import {
  edgeLine,
  graphReferences,
  type GraphSection,
  graphSectionLines,
  inboundWords,
} from "./render-graph";

function componentsLine(components: IssueComponents, asOf: string | undefined): string {
  const ids = components.ids ?? [];
  const unknown = components.unknown ?? [];
  const inherited =
    components.inherited_from === null ? "" : ` (inherited from ${components.inherited_from})`;
  const retired = unknown.length === 0 ? "" : ` (retired: ${unknown.join(", ")})`;
  switch (components.mode) {
    case "explicit":
      if (asOf !== undefined) return `Components: ${leftOutAt(asOf)}${inherited}`;
      return `Components: ${ids.length === 0 ? "none live" : ids.join(", ")}${inherited}${retired}`;
    case "none":
      return `Components: none — ${components.reason ?? ""}${inherited}`;
    case "inherit":
      return "Components: unassigned";
    default:
      return `Components: ${components.mode}${inherited}${asOf === undefined ? retired : ""}`;
  }
}

export function advanceText(advance: IssueAdvance): string {
  return `${advance.id} (${advance.inherited ? "inherited" : "own"})`;
}

function advancesLine(issue: {
  readonly advances?: readonly IssueAdvance[] | null;
  readonly advances_revision?: number;
}): string {
  if (issue.advances === undefined) {
    return "Advances: unknown (this Dispatch server predates priorities; upgrade it)";
  }
  const advances = issue.advances ?? [];
  const set = advances.length === 0 ? "no priority" : advances.map(advanceText).join(", ");
  const revision =
    issue.advances_revision === undefined ? "" : `; revision ${issue.advances_revision}`;
  return `Advances: ${set}${revision}`;
}

export function claimText(
  claim: IssueClaim,
  agents: LiveAgents | undefined,
  {
    read = {},
    name = (label) => label,
    asOf,
  }: {
    read?: ClaimHolderLiveness;
    name?: (label: string) => string;
    asOf?: string | undefined;
  } = {}
): string {
  const titles = agents?.titles;
  if (asOf !== undefined) {
    const marker = claim.actor.kind === "session" ? ` · liveness ${leftOutAt(asOf)}` : "";
    return `${name(actorLabel(claim.actor, titles))} since ${claim.at}${marker}`;
  }
  const liveness = holderLiveness(claim, agents, read);
  const holding = claimHolds(claim, titles, liveness);
  const takeableAt = claimTakeableAt(liveness);
  const unresponsive =
    liveness.holder_state === "unresponsive" && liveness.last_seen != null
      ? ` · unresponsive since ${liveness.last_seen}${takeableAt === null ? "" : `, takeable at ${takeableAt}`}`
      : " · unresponsive";
  const marker =
    holding === "unknown"
      ? " · liveness unknown"
      : holding === "lapsed"
        ? " · not running"
        : holding === "unresponsive"
          ? unresponsive
          : "";
  return `${name(actorLabel(claim.actor, titles))} since ${claim.at}${marker}`;
}

function holderLiveness(
  claim: IssueClaim,
  agents: LiveAgents | undefined,
  read: ClaimHolderLiveness
): ClaimHolderLiveness {
  if (claim.actor.kind !== "session") return read;
  const row = agents?.liveness.get(claim.actor.id);
  if (row === undefined) return read;
  const holderState = read.holder_state ?? row.holder_state;
  const lastSeen = read.last_seen ?? row.last_seen;
  const takeableAt = read.takeable_at ?? row.takeable_at;
  return {
    ...(holderState === undefined ? {} : { holder_state: holderState }),
    ...(lastSeen === undefined ? {} : { last_seen: lastSeen }),
    ...(takeableAt === undefined ? {} : { takeable_at: takeableAt }),
  };
}

export interface LiveAgents {
  readonly titles: ReadonlyMap<string, string>;
  readonly liveness: ReadonlyMap<string, ClaimHolderLiveness>;
}

export async function liveAgents(
  client: DispatchClient,
  needed: boolean,
  cut?: ReadCut
): Promise<LiveAgents | undefined> {
  if (!needed) {
    return undefined;
  }
  if (cut !== undefined) {
    cut.leave(LEFT_OUT.liveness);
    return undefined;
  }
  try {
    const agents = await client.listAgents();
    return {
      titles: new Map(agents.map((agent) => [agent.session_id, agent.title])),
      liveness: new Map(agents.map((agent) => [agent.session_id, agentLiveness(agent)])),
    };
  } catch {
    return undefined;
  }
}

function agentLiveness(agent: Agent): ClaimHolderLiveness {
  return {
    ...(agent.state === undefined ? {} : { holder_state: agent.state }),
    ...(agent.last_seen > 0 ? { last_seen: new Date(agent.last_seen).toISOString() } : {}),
  };
}

export function holdsSession(claim: IssueClaim | null | undefined): boolean {
  return claim?.actor.kind === "session";
}

export type RoutedIssue = Pick<Issue, "route"> &
  Partial<Pick<IssueDetails, "route_status" | "route_holder" | "route_status_reason">>;

function isRouteStatus(value: string): value is IssueRouteStatus {
  return ISSUE_ROUTE_STATUSES.some((status) => status === value);
}

export function routeHeldBySession(issue: RoutedIssue): boolean {
  return issue.route_status === "live" && issue.route?.startsWith("role:") === true;
}

export function routeText(
  issue: RoutedIssue,
  {
    titles,
    name = (label) => label,
    asOf,
  }: {
    titles?: ReadonlyMap<string, string> | undefined;
    name?: (label: string) => string;
    asOf?: string | undefined;
  } = {}
): string {
  if (issue.route === null) return "none";
  if (asOf !== undefined) {
    return `${issue.route} (whether it reaches anyone is ${leftOutAt(asOf)})`;
  }
  const holder = issue.route_holder ?? null;
  const holderLabel = holder === null ? null : name(titles?.get(holder) ?? holder);
  const reach: Record<IssueRouteStatus, string> = {
    live: routeHeldBySession(issue) && holder !== null ? ` (held by ${holderLabel})` : "",
    holder_unresponsive: issue.route.startsWith("role:")
      ? ` (its holder${holderLabel === null ? "" : ` ${holderLabel}`} is unresponsive: messages wait for it)`
      : " (that session is unresponsive: messages wait for it)",
    no_holder: issue.route.startsWith("role:")
      ? " (nobody holds it right now)"
      : " (that session is not running right now)",
    unknown:
      issue.route_status_reason === "refilling"
        ? " (the Envoy listener's agent list is refilling, so whether it reaches anyone is unknown; try again in a moment)"
        : " (the Envoy listener did not answer, so whether it reaches anyone is unknown)",
  };
  const status = issue.route_status;
  return issue.route + (status != null && isRouteStatus(status) ? reach[status] : "");
}

export function progressText(progress: IssueProgress | undefined, sep: string): string {
  if (progress === undefined) return "";
  const parts: string[] = [];
  if (progress.tasks !== null) parts.push(`tasks ${progress.tasks.done}/${progress.tasks.total}`);
  if (progress.children !== null) {
    parts.push(`children ${progress.children.done}/${progress.children.total}`);
  }
  return parts.join(sep);
}

export function priorityText(issue: {
  readonly priority: number | null;
  readonly resolved_priority?: number | null;
  readonly priority_from?: string | null;
}): string | undefined {
  if (issue.resolved_priority === undefined) {
    return issue.priority === null ? undefined : `P${issue.priority}`;
  }
  if (issue.resolved_priority === null) return undefined;
  const from = issue.priority_from ?? null;
  return `P${issue.resolved_priority}${from === null ? "" : ` (from ${from})`}`;
}

function repositoryLine(issue: {
  readonly repo?: string | null;
  readonly resolved_repo?: string | null;
}): string {
  if (issue.resolved_repo === undefined) {
    return "Repository: unknown (this Dispatch server predates repository fields; upgrade it)";
  }
  if (issue.resolved_repo === null) return "Repository: none";
  if (issue.repo !== null && issue.repo !== undefined) return `Repository: ${issue.repo} (own)`;
  return `Repository: ${issue.resolved_repo} (inherited or project default)`;
}

function dueDateLine(issue: { readonly due_date?: string | null }): string {
  if (issue.due_date === undefined) {
    return "Due date: unknown (this Dispatch server predates due dates; upgrade it)";
  }
  return `Due date: ${issue.due_date ?? "none"}`;
}

export function olderServerWarnings(issue: {
  readonly key: string;
  readonly resolved_repo?: string | null;
  readonly advances?: readonly IssueAdvance[] | null;
  readonly due_date?: string | null;
}): { readonly warnings?: readonly string[] } {
  const warnings = [
    ...(issue.resolved_repo !== undefined
      ? []
      : [
          `dispatch: warning: Dispatch issue is missing resolved_repo: this Dispatch server predates repository fields, so ${issue.key}'s repository is unknown; upgrade the server`,
        ]),
    ...(issue.advances !== undefined
      ? []
      : [
          `dispatch: warning: Dispatch issue is missing advances: this Dispatch server predates priorities, so the priorities ${issue.key} advances are unknown; upgrade the server`,
        ]),
    ...(issue.due_date !== undefined
      ? []
      : [
          `dispatch: warning: Dispatch issue is missing due_date: this Dispatch server predates due dates, so ${issue.key}'s due date is unknown; upgrade the server`,
        ]),
  ];
  return warnings.length === 0 ? {} : { warnings };
}

const SET_ON_PURPOSE_EDGES_IN: readonly GraphEdgeKind[] = [
  "child_of",
  "blocked_by",
  "part_of",
  "followed_by",
  "affects",
  "depends_on",
  ...POINTER_KINDS,
];

export function readPurposefulBacklinks(
  client: DispatchClient,
  issue: string
): Promise<GraphSection | string> {
  return graphReferences(client, { to: dispatchIssueRef(issue), kind: SET_ON_PURPOSE_EDGES_IN });
}

function fullPurposefulBacklinksCommand(issue: string): string {
  const query = new URLSearchParams({
    to: dispatchIssueRef(issue),
    kind: SET_ON_PURPOSE_EDGES_IN.join(","),
  });
  return `dispatch api --path '/api/v1/references?${query}'`;
}

function referenceLinkLine({ kinds, node, via }: ReferenceLink, near: "via" | "to"): string {
  const address = node.ref ?? node.id;
  const target =
    node.deleted_at == null
      ? withEditedMark(address, node.edited_at)
      : `${address} · ${deletedMark(node.deleted_at, node.deleted_by)}`;
  const words = near === "to" ? inboundWords(kinds ?? []) : (kinds ?? []).join(",");
  return `- ${words} ${node.kind} ${target} · ${near} ${via.kind} ${via.id}`;
}

function memberLines(references: Pick<IssueReferencesAnswer, "members" | "truncated">): string[] {
  const members = references.members ?? [];
  return [
    ...(members.length === 0
      ? ["- none"]
      : members.map(
          ({ artifact, depth, via }) =>
            `- ${artifact.project}/${artifact.slug} · depth ${depth} via ${via.kind} ${via.id}`
        )),
    ...(references.truncated ? ["- more references beyond 8 hops"] : []),
  ];
}

function issueReferenceGraph(
  references: IssueReferencesAnswer | string,
  incoming: GraphSection | string
) {
  const sections =
    typeof references === "string" || references.links === undefined
      ? undefined
      : issueReferenceSections(references);
  return {
    references: sections?.references,
    backlinks:
      typeof incoming === "string" ? [] : [...(sections?.referencedBy ?? []), ...(incoming.edges ?? [])],
  };
}

export function backlinkPageCommand(issue: string, limit: number, offset: number, cursor?: string): string {
  const issueArg = /^[a-z0-9]+-\d+$/i.test(issue) ? issue : `'${issue.replaceAll("'", "'\\''")}'`;
  return `dispatch read --issue ${issueArg} --view backlinks --limit ${limit} --offset ${offset}${cursor === undefined ? "" : ` --cursor ${cursor}`}`;
}

function backlinkTag(rows: readonly (ReferenceLink | GraphEdge)[]): string {
  // Preserve row order while ignoring the order in which a server serialized object keys.
  const ordered = JSON.stringify(rows, (_key, value: unknown) =>
    value !== null && typeof value === "object" && !Array.isArray(value)
      ? Object.fromEntries(Object.entries(value).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : value
  );
  return createHash("sha256").update(ordered).digest("hex");
}

function backlinkCursor(issue: string, offset: number, tag: string): string {
  return createHash("sha256").update(JSON.stringify([issue, offset, tag])).digest("hex");
}

function pageBacklinks(
  rows: readonly (ReferenceLink | GraphEdge)[],
  limit: number,
  offset: number
) {
  const page = rows.slice(offset, offset + limit);
  return {
    lines: page.map((row) => ("via" in row ? referenceLinkLine(row, "to") : edgeLine(row, "in"))),
    omitted: Math.max(0, rows.length - offset - page.length),
  };
}

export function issueBacklinksPage(
  issue: string,
  references: IssueReferencesAnswer,
  incoming: GraphSection,
  limit: number,
  offset: number,
  cursor: string | undefined
) {
  const { backlinks } = issueReferenceGraph(references, incoming);
  const tag = backlinkTag(backlinks);
  if (offset > 0 && (offset >= backlinks.length || cursor !== backlinkCursor(issue, offset, tag))) {
    throw new Error(`The backlink continuation is stale. Start again with ${backlinkPageCommand(issue, limit, 0)}`);
  }
  const page = pageBacklinks(backlinks, limit, offset);
  const end = offset + page.lines.length;
  return {
    text: [
      `Backlinks for ${issue} (${backlinks.length} total, offset ${offset})`,
      ...(page.omitted === 0
        ? []
        : [`Next page: ${backlinkPageCommand(issue, limit, end, backlinkCursor(issue, end, tag))}`]),
      "Referenced by:",
      ...(page.lines.length === 0 ? ["- none"] : page.lines),
    ].join("\n"),
    details: { issue, view: "backlinks", total: backlinks.length, limit, offset },
  };
}

export function issueSummary(
  issue: IssueDetails,
  events: readonly DispatchEvent[],
  references: IssueReferencesAnswer | string,
  pictures: readonly string[],
  graph: {
    readonly incoming: GraphSection | string;
    readonly outgoing: GraphSection | string;
    readonly purposefulOnly?: boolean;
  },
  linkBase: string | undefined,
  coverage: IssueCoverage | string,
  agents?: LiveAgents,
  asOf?: string
): string {
  const asks = issue.open_asks ?? [];
  const labels = issue.labels ?? [];
  const links = issue.external_links ?? [];
  const { references: outgoingLinks, backlinks } = issueReferenceGraph(references, graph.incoming);
  let referencesLines: string[];
  if (outgoingLinks === undefined) {
    referencesLines =
      typeof references === "string" ? [`- ${references}`] : memberLines(references);
  } else {
    const outgoingEdges = typeof graph.outgoing === "string" ? [] : (graph.outgoing.edges ?? []);
    const elsewhere = new Set(outgoingEdges.map((edge) => graphNodeKey(edge.node)));
    for (const row of backlinks.slice(0, DEFAULT_ISSUE_BACKLINKS_LIMIT)) {
      if (!("via" in row)) elsewhere.add(graphNodeKey(row.node));
    }
    referencesLines = outgoingLinks
      .filter(({ row }) => !elsewhere.has(graphNodeKey(row.node)))
      .map(({ alsoReferences, row }) => {
        const also = alsoReferences ? " · also references this issue" : "";
        return `${referenceLinkLine(row, "via")}${also}`;
      });
  }
  const page = pageBacklinks(backlinks, DEFAULT_ISSUE_BACKLINKS_LIMIT, 0);
  const referencedBy = typeof graph.incoming === "string" ? [`- ${graph.incoming}`] : page.lines;
  const backlinkNotice: string[] = [];
  if (graph.purposefulOnly) {
    if (typeof graph.incoming !== "string") {
      backlinkNotice.push(
        `Backlinks: ${page.omitted} omitted from the links set on purpose. Read all of those links with ${fullPurposefulBacklinksCommand(issue.key)}`
      );
    }
    backlinkNotice.push(
      `The complete backlink list is unavailable. Retry the scoped read with ${backlinkPageCommand(issue.key, DEFAULT_ISSUE_BACKLINKS_LIMIT, 0)}`
    );
  } else if (page.omitted > 0) {
    const offset = page.lines.length;
    const cursor = backlinkCursor(issue.key, offset, backlinkTag(backlinks));
    const next = backlinkPageCommand(issue.key, DEFAULT_ISSUE_BACKLINKS_LIMIT, offset, cursor);
    backlinkNotice.push(
      `Backlinks: ${page.omitted} backlink${page.omitted === 1 ? "" : "s"} omitted. Continue with ${next}`
    );
  }
  const spec = issue.artifacts?.find((artifact) => artifact.primary);
  const specApproval =
    spec === undefined ? undefined : approvalLine(spec, typeof issue.closed_at === "string");
  if (issue.priority === undefined) throw new Error("Dispatch issue is missing priority");
  if (issue.assignee === undefined) throw new Error("Dispatch issue is missing assignee");
  if (issue.components === undefined) throw new Error("Dispatch issue is missing components");
  if (issue.claim === undefined) throw new Error("Dispatch issue is missing claim");
  if (issue.external_links === undefined) {
    throw new Error("Dispatch issue is missing external_links");
  }
  const priority = priorityText(issue);
  return [
    `Title: ${issue.title}`,
    `Key: ${issue.key}`,
    `Link: ${linkFor(`/issues/${encodeURIComponent(issue.key)}`, linkBase)}`,
    ...backlinkNotice,
    `Status: ${issue.status}`,
    `Assignee: ${issue.assignee ?? "unassigned"}`,
    `Claimed by: ${issue.claim === null ? "nobody" : claimText(issue.claim, agents, { read: issue, asOf })}`,
    ...(priority === undefined ? [] : [`Priority: ${priority}`]),
    `Labels: ${labels.length === 0 ? "none" : labels.join(", ")}`,
    componentsLine(issue.components, asOf),
    advancesLine(issue),
    `Route: ${routeText(issue, { titles: agents?.titles, asOf })}`,
    repositoryLine(issue),
    dueDateLine(issue),
    `Progress: ${progressText(issue.progress, ", ") || "none"}`,
    ...(specApproval === undefined
      ? []
      : [`Spec ${specApproval.replace(/^Approval/, "approval")}`]),
    ...(typeof coverage === "string"
      ? [`Coverage: ${coverage}`]
      : (coverage.gaps ?? []).map((gap) => `Coverage: ${gap}`)),
    "External links:",
    ...(links.length === 0
      ? ["- none"]
      : links.map((link) => `- ${link.url}${link.kind === undefined ? "" : ` (${link.kind})`}`)),
    "Documents:",
    ...documentListLines(issue.artifacts ?? [], asOf),
    "Open asks:",
    ...(asks.length === 0
      ? ["- none"]
      : asks.map((ask) => {
          const question: string | undefined = ask.question;
          return `- ${ask.id}: ${orLeftOut(question, asOf)}`;
        })),
    "References:",
    ...(referencesLines.length === 0 ? ["- none"] : referencesLines),
    "Events:",
    ...(events.length === 0 ? ["- none"] : events.map(eventLine)),
    ...pictures,
    ...graphSectionLines(
      graph.incoming,
      graph.outgoing,
      referencedBy.length === 0 ? ["- none"] : referencedBy
    ),
  ].join("\n");
}

export function logSummary(issue: IssueDetails, events: readonly DispatchEvent[]): string {
  return [
    `Key: ${issue.key}`,
    "Events:",
    ...(events.length === 0 ? ["- none"] : events.map(eventLine)),
  ].join("\n");
}

function postEventHead(payload: CommentEventPayload | MessageEventPayload): string | undefined {
  if (payload.deleted_at != null) return deletedMark(payload.deleted_at, payload.deleted_by);
  if (payload.body === undefined) return undefined;
  return withEditedMark(textHead(payload.body), payload.edited_at);
}

function eventHead(event: DispatchEvent): string | undefined {
  switch (event.type) {
    case "ask.opened":
    case "ask.anchor_refreshed":
    case "ask.edited":
    case "ask.handed_back":
    case "ask.resolved":
      return textHead(event.payload.question);
    case "ask.answered": {
      const previousAnswer = event.payload.previous_answer;
      return `${textHead(event.payload.question)} -> ${textHead(askAnswerText(event.payload.answer))}${previousAnswer === undefined ? "" : ` (was: ${textHead(askAnswerText(previousAnswer))})`}`;
    }
    case "ask.asked_of":
      return `${textHead(event.payload.question)} -> asked of ${event.payload.asked_of ?? "the assignee of its issue"}`;
    case "comment.created":
    case "comment.answered":
    case "comment.anchor_refreshed":
    case "comment.edited":
    case "comment.resolved":
    case "comment.reopened":
    case "comment.deleted":
    case "suggestion.accepted":
    case "suggestion.rejected":
    case "message.created":
    case "message.answered":
    case "message.edited":
    case "message.deleted":
      return postEventHead(event.payload);
    case "artifact.version":
      return textHead(
        `${event.payload.name} v${event.payload.version.number}${event.payload.version.summary ? `: ${event.payload.version.summary}` : ""}`
      );
    case "artifact.approved":
    case "artifact.changes_requested": {
      const { name, version, kind, reason } = event.payload;
      const verb = event.type === "artifact.approved" ? "approved" : "changes requested";
      const reviewer =
        kind === "plan_review"
          ? " by plan review"
          : kind === "parent_owner"
            ? " by the parent architect"
            : kind === "person"
              ? " by a person"
              : "";
      return textHead(`${name} v${version} ${verb}${reviewer}${reason ? `: ${reason}` : ""}`);
    }
    case "artifact.human_edited":
      return textHead(humanEditHead(event.payload));
    case "artifact.removed":
    case "artifact.restored":
      return textHead(event.payload.artifact.name);
    case "issue.created": {
      const forced = event.payload.forced;
      const head = `status ${event.payload.status}`;
      if (forced === undefined) return head;
      return forced.past.length === 0
        ? `${head} · forced, the near-copy check did not answer`
        : `${head} · forced past ${forced.past.join(", ")}`;
    }
    case "issue.updated":
    case "issue.closed":
      return `status ${event.payload.status}`;
    case "issue.pull_request_attribution_changed": {
      const { repo, number, from, to, source, reason } = event.payload;
      return `Pull request ${repo}#${number} moved from ${from ?? "no issue"} to ${to ?? "no issue"}, decided by ${source}${reason ? `: ${reason}` : ""}`;
    }
    default:
      return undefined;
  }
}

function eventRef(event: DispatchEvent): string | undefined {
  const payload: unknown = event.payload;
  const id =
    typeof payload === "object" && payload !== null && "id" in payload ? payload.id : undefined;
  if (typeof id !== "string" || id === "" || event.issue_key === null) return undefined;
  const kind = event.type.startsWith("message.")
    ? "message"
    : event.type.startsWith("comment.") || event.type.startsWith("suggestion.")
      ? "comment"
      : event.type.startsWith("ask.")
        ? "ask"
        : undefined;
  return kind === undefined ? undefined : `dispatch://${event.issue_key}/${kind}/${id}`;
}

function eventActorText(actor: DispatchEvent["actor"]): string {
  const title = actor.kind === "session" ? actor.origin?.session_title : undefined;
  return title === undefined || title === "" ? actorText(actor) : `${actorText(actor)} (${title})`;
}

function eventLine(event: DispatchEvent): string {
  const head = eventHead(event);
  const ref = eventRef(event);
  return `- #${event.seq} ${event.type}${ref === undefined ? "" : ` ${ref}`} · ${eventActorText(event.actor)} · ${event.created_at}${head === undefined || head === "" ? "" : ` · ${head}`}`;
}

export function childrenSummary(issue: IssueDetails): string {
  return [
    `Key: ${issue.key}`,
    "Children:",
    ...((issue.children ?? []).length === 0
      ? ["- none"]
      : (issue.children ?? []).map((child) => `- ${child.key}: ${child.title} (${child.status})`)),
  ].join("\n");
}
