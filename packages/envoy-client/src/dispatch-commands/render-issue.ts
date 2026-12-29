import type {
  Agent,
  ClaimHolderLiveness,
  CommentEventPayload,
  DispatchEvent,
  GraphEdgeKind,
  GraphReferences,
  Issue,
  IssueAdvance,
  IssueClaim,
  IssueComponents,
  IssueCoverage,
  IssueDetails,
  IssueProgress,
  IssueReferenceClassesAnswer,
  IssueReferencesAnswer,
  IssueReferencesSummaryAnswer,
  IssueRouteStatus,
  MessageEventPayload,
  ReferenceDisclosureRow,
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
import { actorText, deletedMark, withEditedMark } from "../actor-text";
import { askAnswerText, textHead } from "../ask-answer";
import type { DispatchClient, IssueReferencePageRead } from "../dispatch-http";
import { humanEditHead } from "../human-edit";
import { LEFT_OUT, leftOutAt, orLeftOut, type ReadCut } from "./as-of";
import { approvalLine, documentListLines } from "./document-targets";
import { linkFor } from "./links";
import {
  type EdgeDirection,
  edgeLine,
  graphReferences,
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

const STRUCTURAL_EDGES_IN: readonly GraphEdgeKind[] = ["child_of", "blocked_by"];

const SET_ON_PURPOSE_EDGES_IN: readonly GraphEdgeKind[] = [
  ...STRUCTURAL_EDGES_IN,
  "part_of",
  "followed_by",
  "affects",
  "depends_on",
  ...POINTER_KINDS,
];

const MENTION_PAGES_UNSUPPORTED = "the server does not support mention pages";

export type RestCommand = (direction: EdgeDirection, offset: number) => string;

export type IssueReferencesRead =
  | {
      readonly refusal: string;
      readonly answer?: undefined;
      readonly incoming: GraphReferences | string;
    }
  | {
      readonly refusal?: undefined;
      readonly answer: IssueReferencesSummaryAnswer | IssueReferencesAnswer;
      readonly incoming: GraphReferences | string;
    };

function isReferencesSummary(
  references: IssueReferencesSummaryAnswer | IssueReferencesAnswer
): references is IssueReferencesSummaryAnswer {
  return "form" in references && references.form === "summary";
}

function referencedByReadsEveryEdgeIn(
  references: IssueReferencesAnswer
): references is IssueReferencesAnswer & { links?: undefined } {
  return references.links === undefined;
}

export function edgesSetOnPurposeIn(
  client: DispatchClient,
  issueRef: string,
  cut: ReadCut | undefined
): Promise<GraphReferences | string> {
  return graphReferences(client, { to: issueRef, kind: SET_ON_PURPOSE_EDGES_IN }, cut);
}

export async function readIssueReferences(
  client: DispatchClient,
  issueRef: string,
  references: IssueReferencesSummaryAnswer | IssueReferencesAnswer | string,
  setOnPurposeIn: GraphReferences | string,
  cut: ReadCut | undefined
): Promise<IssueReferencesRead> {
  if (typeof references === "string") return { refusal: references, incoming: setOnPurposeIn };
  return {
    answer: references,
    incoming:
      !isReferencesSummary(references) && referencedByReadsEveryEdgeIn(references)
        ? await graphReferences(client, { to: issueRef }, cut)
        : setOnPurposeIn,
  };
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

function outgoingLine(disclosed: ReferenceDisclosureRow): string {
  const also = disclosed.also_references ? " · also references this issue" : "";
  return `${referenceLinkLine(disclosed.row, "via")}${also}`;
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

interface ReferenceClassLines {
  readonly rows: readonly ReferenceDisclosureRow[];
  readonly cut: string | undefined;
}

function codePointOrder(left: string, right: string): number {
  let leftIndex = 0;
  let rightIndex = 0;
  while (leftIndex < left.length && rightIndex < right.length) {
    const leftPoint = left.codePointAt(leftIndex) ?? 0;
    const rightPoint = right.codePointAt(rightIndex) ?? 0;
    if (leftPoint !== rightPoint) return leftPoint - rightPoint;
    leftIndex += leftPoint > 0xffff ? 2 : 1;
    rightIndex += rightPoint > 0xffff ? 2 : 1;
  }
  return left.length - right.length;
}

function classLines(
  { deliberate: deliberateRows, mentions }: IssueReferenceClassesAnswer,
  direction: EdgeDirection,
  rest: RestCommand
): ReferenceClassLines {
  const deliberate = deliberateRows ?? [];
  const items = mentions.items ?? [];
  const next = mentions.offset + items.length;
  if (next < mentions.total) {
    return {
      rows: [...deliberate, ...items],
      cut: `- mentions: ${items.length} of ${mentions.total} listed here, newest first. The rest: ${rest(direction, next)}`,
    };
  }
  return {
    rows: [...deliberate, ...items].sort(
      (left, right) =>
        codePointOrder(left.row.node.kind, right.row.node.kind) ||
        codePointOrder(left.row.node.id, right.row.node.id)
    ),
    cut: undefined,
  };
}

function wholeClassLines(answer: IssueReferencesAnswer): {
  readonly references: ReferenceClassLines;
  readonly referencedBy: ReferenceClassLines;
} {
  const sections = issueReferenceSections(answer);
  return {
    references: {
      rows: sections.references.map(({ row, alsoReferences }) => ({
        row,
        also_references: alsoReferences,
      })),
      cut: undefined,
    },
    referencedBy: {
      rows: sections.referencedBy.map((row) => ({ row, also_references: false })),
      cut: undefined,
    },
  };
}

function referenceSections(
  read: IssueReferencesRead,
  outgoing: GraphReferences | string,
  rest: RestCommand
): { readonly references: readonly string[]; readonly referencedBy?: readonly string[] } {
  const incoming = read.incoming;
  if (read.refusal !== undefined) {
    if (typeof incoming === "string") return { references: [`- ${read.refusal}`] };
    return {
      references: [`- ${read.refusal}`],
      referencedBy: [
        ...(incoming.edges ?? []).map((edge) => edgeLine(edge, "in")),
        `- links from text, and links to this issue's documents: not read (${read.refusal}). The links set on purpose to the issue itself are all listed here.`,
      ],
    };
  }
  const answer = read.answer;
  if (!isReferencesSummary(answer) && referencedByReadsEveryEdgeIn(answer)) {
    return { references: memberLines(answer) };
  }
  const classes = isReferencesSummary(answer)
    ? {
        references: classLines(answer.out, "out", rest),
        referencedBy: classLines(answer.in, "in", rest),
      }
    : wholeClassLines(answer);
  const printedKinds = isReferencesSummary(answer) ? SET_ON_PURPOSE_EDGES_IN : STRUCTURAL_EDGES_IN;
  const edgesIn =
    typeof incoming === "string"
      ? []
      : (incoming.edges ?? []).filter((edge) => printedKinds.includes(edge.kind));
  const outgoingEdges = typeof outgoing === "string" ? [] : (outgoing.edges ?? []);
  const elsewhere = new Set([...outgoingEdges, ...edgesIn].map((edge) => graphNodeKey(edge.node)));
  const referencesLines = [
    ...classes.references.rows
      .filter(({ row }) => !elsewhere.has(graphNodeKey(row.node)))
      .map(outgoingLine),
    ...(classes.references.cut === undefined ? [] : [classes.references.cut]),
  ];
  const referencedBy = [
    ...classes.referencedBy.rows.map(({ row }) => referenceLinkLine(row, "to")),
    ...(typeof incoming === "string"
      ? [`- ${incoming}`]
      : edgesIn.map((edge) => edgeLine(edge, "in"))),
    ...(classes.referencedBy.cut === undefined ? [] : [classes.referencedBy.cut]),
  ];
  return {
    references: referencesLines.length === 0 ? ["- none"] : referencesLines,
    referencedBy: referencedBy.length === 0 ? ["- none"] : referencedBy,
  };
}

export function mentionsPageText(
  page: IssueReferencePageRead | string,
  direction: EdgeDirection,
  offset: number,
  rest: RestCommand
): { readonly text: string; readonly refused: boolean } {
  if (
    typeof page === "string" ||
    !("kind_class" in page) ||
    page.kind_class !== "mentions" ||
    page.order !== "newest"
  ) {
    const reason = typeof page === "string" ? page : MENTION_PAGES_UNSUPPORTED;
    return {
      text: `- mentions: not read (${reason}). Try again: ${rest(direction, offset)}`,
      refused: true,
    };
  }
  const section = direction === "in" ? "Referenced by" : "References";
  const items = page.items ?? [];
  if (items.length === 0) {
    return {
      text: `${section}, mentions after ${page.offset} of ${page.total}, newest first:\n- none`,
      refused: false,
    };
  }
  const next = page.offset + items.length;
  return {
    text: [
      `${section}, mentions ${page.offset + 1} to ${next} of ${page.total}, newest first:`,
      ...items.map((disclosed) =>
        direction === "in" ? referenceLinkLine(disclosed.row, "to") : outgoingLine(disclosed)
      ),
      ...(next < page.total ? [`- the rest: ${rest(direction, next)}`] : []),
    ].join("\n"),
    refused: false,
  };
}

export function issueSummary(
  issue: IssueDetails,
  events: readonly DispatchEvent[],
  references: IssueReferencesRead,
  pictures: readonly string[],
  outgoing: GraphReferences | string,
  linkBase: string | undefined,
  coverage: IssueCoverage | string,
  rest: RestCommand,
  agents?: LiveAgents,
  asOf?: string
): string {
  const asks = issue.open_asks ?? [];
  const labels = issue.labels ?? [];
  const links = issue.external_links ?? [];
  const sections = referenceSections(references, outgoing, rest);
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
    ...sections.references,
    "Events:",
    ...(events.length === 0 ? ["- none"] : events.map(eventLine)),
    ...pictures,
    ...graphSectionLines(references.incoming, outgoing, sections.referencedBy),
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
      return `status ${event.payload.status}`;
    case "issue.closed": {
      const close = event.payload.close;
      if (close?.disposition === "cancelled" && close.folded_into !== undefined) {
        return `status ${event.payload.status} · folded into dispatch://${close.folded_into}`;
      }
      return `status ${event.payload.status}`;
    }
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
