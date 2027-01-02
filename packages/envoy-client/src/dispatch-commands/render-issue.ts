import type {
  Actor,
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
import type {
  AgentStateRow,
  IssueReachV2,
  IssueReadV2,
  IssueWorkflowSnapshot,
  ReferenceDirectionV2,
  ReferenceSummaryV2,
} from "@legion/contracts/dispatch-api-v2";
import { actorText, deletedMark, withEditedMark } from "../actor-text";
import { askAnswerText, textHead } from "../ask-answer";
import { commandLine } from "../dispatch-command";
import {
  DispatchCheckInsUnsupportedError,
  type DispatchClient,
  type IssueCheckIn,
  type IssueCheckInRead,
  type IssueWith,
} from "../dispatch-http";
import { dispatchIssueRef } from "../dispatch-owner";
import { messageFor } from "../errors";
import { humanEditHead } from "../human-edit";
import { nodeChangeHead } from "../node-change";
import { LEFT_OUT, leftOutAt, orLeftOut, type ReadCut } from "./as-of";
import { approvalLine, documentListLines } from "./document-targets";
import { dispatchAnswered } from "./failures";
import { indexOwedLines } from "./index-owed";
import { legionLines } from "./legion-state";
import { linkFor } from "./links";
import { oneLineJson } from "./one-line-json";
import {
  type EdgeDirection,
  edgeLine,
  graphReferences,
  graphSectionLines,
  inboundWords,
  referenceLines,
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
  sessions: readonly string[],
  cut?: ReadCut
): Promise<LiveAgents | undefined> {
  if (sessions.length === 0) {
    return undefined;
  }
  if (cut !== undefined) {
    cut.leave(LEFT_OUT.liveness);
    return undefined;
  }
  try {
    const agents = await client.agentStates(sessions);
    return {
      titles: new Map(agents.map((agent) => [agent.session_id, agent.title])),
      liveness: new Map(agents.map((agent) => [agent.session_id, agentLiveness(agent)])),
    };
  } catch {
    return undefined;
  }
}

function agentLiveness(agent: AgentStateRow): ClaimHolderLiveness {
  return {
    holder_state: agent.state,
    ...(agent.last_seen ? { last_seen: new Date(agent.last_seen).toISOString() } : {}),
  };
}

export function sessionsOf(actors: readonly (Actor | null | undefined)[]): readonly string[] {
  return actors.flatMap((actor) => (actor?.kind === "session" ? [actor.id] : []));
}

export type RoutedIssue = Pick<Issue, "route"> &
  Partial<Pick<IssueReachV2, "route_status" | "route_holder" | "route_status_reason">>;

interface Reaching {
  readonly reach?: IssueReachV2;
}

export function routeOf({ route, reach }: Pick<Issue, "route"> & Reaching): RoutedIssue {
  return { route, ...reach };
}

function isRouteStatus(value: string): value is IssueRouteStatus {
  return ISSUE_ROUTE_STATUSES.some((status) => status === value);
}

function routeHeldBySession(issue: RoutedIssue): boolean {
  return issue.route_status === "live" && issue.route?.startsWith("role:") === true;
}

export function sessionsNamedBy(issue: RoutedIssue & Pick<Issue, "claim">): readonly string[] {
  const holders = sessionsOf([issue.claim?.actor]);
  if (holders.length === 0 && !routeHeldBySession(issue)) return [];
  return issue.route_holder == null ? holders : [...holders, issue.route_holder];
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

interface ListedReferences {
  readonly references: ReferenceRows;
  readonly referencedBy: ReferenceRows;
}

export type IssueReferencesRead = { readonly incoming: GraphReferences | string } & (
  | { readonly refusal: string }
  | { readonly members: readonly string[] }
  | { readonly listed: ListedReferences; readonly kindsIn: readonly GraphEdgeKind[] }
);

export function edgesSetOnPurposeIn(
  client: DispatchClient,
  issueRef: string,
  cut: ReadCut | undefined
): Promise<GraphReferences | string> {
  return graphReferences(client, { to: issueRef, kind: SET_ON_PURPOSE_EDGES_IN }, cut);
}

export async function readIssueReferences(
  client: DispatchClient,
  issueKey: string,
  references: ReferenceSummaryV2 | IssueReferencesAnswer | string,
  setOnPurposeIn: GraphReferences | string,
  cut: ReadCut | undefined
): Promise<IssueReferencesRead> {
  if (typeof references === "string") return { refusal: references, incoming: setOnPurposeIn };
  if (!("members" in references)) {
    return {
      listed: {
        references: summaryRows(references.links, "out", issueKey),
        referencedBy: summaryRows(references.linked_from, "in", issueKey),
      },
      kindsIn: SET_ON_PURPOSE_EDGES_IN,
      incoming: setOnPurposeIn,
    };
  }
  if (references.links === undefined) {
    return {
      members: memberLines(references),
      incoming: await graphReferences(client, { to: dispatchIssueRef(issueKey) }, cut),
    };
  }
  return {
    listed: wholeRows(references),
    kindsIn: STRUCTURAL_EDGES_IN,
    incoming: setOnPurposeIn,
  };
}

export function referenceLinkLine({ kinds, node, via }: ReferenceLink, near: "via" | "to"): string {
  const address = node.ref ?? node.id;
  const target =
    node.deleted_at == null
      ? withEditedMark(address, node.edited_at)
      : `${address} · ${deletedMark(node.deleted_at, node.deleted_by)}`;
  const words = near === "to" ? inboundWords(kinds ?? []) : (kinds ?? []).join(",");
  return `- ${words} ${node.kind} ${target} · ${near} ${via.kind} ${via.id}`;
}

interface ReferenceRow extends ReferenceLink {
  readonly also_references?: boolean;
}

export function outgoingLine(row: ReferenceRow): string {
  const also = row.also_references ? " · also references this issue" : "";
  return `${referenceLinkLine(row, "via")}${also}`;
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

interface ReferenceRows {
  readonly rows: readonly ReferenceRow[];
  readonly cut: string | undefined;
}

function byText(left: string, right: string): number {
  return left < right ? -1 : Number(left > right);
}

export function mentionsCommand(
  issueKey: string,
  direction: EdgeDirection,
  offset: number
): string {
  return commandLine("dispatch_read", { issue: issueKey, references: direction, offset });
}

function summaryRows(
  links: ReferenceDirectionV2,
  direction: EdgeDirection,
  issueKey: string
): ReferenceRows {
  const deliberate = links.deliberate ?? [];
  if (links.mentions === null) {
    return {
      rows: deliberate,
      cut: `- mentions: not read, the whole list took too long. A mention can join a node listed here too. This command reads the nodes that only a mention joins, under the same time limit, so it can fail too: ${mentionsCommand(issueKey, direction, 0)}`,
    };
  }
  const items = links.mentions.items ?? [];
  const { total } = links.mentions;
  if (items.length < total) {
    return {
      rows: [...deliberate, ...items],
      cut: `- mentions: ${items.length} of ${total} listed here, newest first. The rest: ${mentionsCommand(issueKey, direction, items.length)}`,
    };
  }
  return {
    rows: [...deliberate, ...items].sort(
      (left, right) =>
        byText(left.node.kind, right.node.kind) || byText(left.node.id, right.node.id)
    ),
    cut: undefined,
  };
}

function wholeRows(answer: IssueReferencesAnswer): ListedReferences {
  const sections = issueReferenceSections(answer);
  return {
    references: {
      rows: sections.references.map(({ row, alsoReferences }) => ({
        ...row,
        also_references: alsoReferences,
      })),
      cut: undefined,
    },
    referencedBy: { rows: sections.referencedBy, cut: undefined },
  };
}

function referenceSections(
  read: IssueReferencesRead,
  inside: readonly string[],
  outgoing: GraphReferences | string
): { readonly references: readonly string[]; readonly referencedBy?: readonly string[] } {
  const incoming = read.incoming;
  if ("refusal" in read) {
    const references = [`- ${read.refusal}`];
    if (typeof incoming === "string") {
      return { references, referencedBy: [...referenceLines(incoming, "in"), ...inside] };
    }
    return {
      references,
      referencedBy: [
        ...(incoming.edges ?? []).map((edge) => edgeLine(edge, "in")),
        ...inside,
        `- links from text, and links to this issue's documents: not read (${read.refusal}). The links set on purpose to the issue itself are all listed here.`,
      ],
    };
  }
  if ("members" in read) return { references: read.members };
  const { listed, kindsIn } = read;
  const edgesIn =
    typeof incoming === "string"
      ? []
      : (incoming.edges ?? []).filter((edge) => kindsIn.includes(edge.kind));
  const structuralIn = edgesIn.filter((edge) => STRUCTURAL_EDGES_IN.includes(edge.kind));
  const outgoingEdges = typeof outgoing === "string" ? [] : (outgoing.edges ?? []);
  const elsewhere = [...outgoingEdges, ...structuralIn];
  const saidElsewhere = ({ node, kinds }: ReferenceRow) => {
    const edges = elsewhere.filter((edge) => graphNodeKey(edge.node) === graphNodeKey(node));
    return (
      edges.length > 0 &&
      (kinds ?? []).every((kind) => kind === "mentions" || edges.some((edge) => edge.kind === kind))
    );
  };
  const referencesLines = [
    ...listed.references.rows.filter((row) => !saidElsewhere(row)).map(outgoingLine),
    ...(listed.references.cut === undefined ? [] : [listed.references.cut]),
  ];
  const referencedBy = [
    ...listed.referencedBy.rows.map((row) => referenceLinkLine(row, "to")),
    ...(typeof incoming === "string"
      ? [`- ${incoming}`]
      : edgesIn.map((edge) => edgeLine(edge, "in"))),
    ...inside,
    ...(listed.referencedBy.cut === undefined ? [] : [listed.referencedBy.cut]),
  ];
  return {
    references: referencesLines.length === 0 ? ["- none"] : referencesLines,
    referencedBy: referencedBy.length === 0 ? ["- none"] : referencedBy,
  };
}

export type CheckInRead = IssueCheckInRead | string | undefined;

export async function readIssueCheckIn(
  client: DispatchClient,
  key: string,
  cut: ReadCut | undefined
): Promise<CheckInRead> {
  if (cut !== undefined) return cut.leave(LEFT_OUT.checkIn);
  try {
    return await client.issueCheckIn(key);
  } catch (error) {
    if (error instanceof DispatchCheckInsUnsupportedError) {
      return "not shown: this Dispatch does not give an issue's check-in";
    }
    if (dispatchAnswered(error, 404)) return undefined;
    return `unavailable: ${messageFor(error)}`;
  }
}

const MINUTE_MS = 60_000;

function checkInAge(ms: number): string {
  const minutes = Math.max(0, Math.floor(ms / MINUTE_MS));
  if (minutes < 60) return `${minutes} min`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return rest === 0 || hours >= 10 ? `${hours} h` : `${hours} h ${rest} min`;
}

const CHECK_IN_MARK_WORDS: Readonly<Partial<Record<IssueCheckIn["mark"]["kind"], string>>> = {
  silent: "Silent",
  not_reminded: "Not reminded",
};

function checkInMarkText({ mark, now }: IssueCheckIn): string {
  if (mark === undefined) return "";
  const words = CHECK_IN_MARK_WORDS[mark.kind];
  if (words === undefined) return "";
  const elapsed = Date.parse(now) - Date.parse(mark.since ?? "");
  return Number.isNaN(elapsed) ? ` · ${words}` : ` · ${words} ${checkInAge(elapsed)}`;
}

function checkInLine(checkIn: IssueCheckIn): string {
  const title = checkIn.session_title ? ` (${checkIn.session_title})` : "";
  const due = checkIn.next_due_at === null ? "" : ` · next due ${checkIn.next_due_at}`;
  return `dispatch://${checkIn.issue_key}/comment/${checkIn.thread_id} · ${checkIn.session_id}${title} · every ${checkIn.interval_hours} h · ${checkIn.state}${due}${checkInMarkText(checkIn)}`;
}

function checkInSection(read: CheckInRead): string[] {
  if (read === undefined) return [];
  if (typeof read === "string") return [`Check-in: ${read}`];
  return read.check_in === null ? [] : [`Check-in: ${checkInLine(read.check_in)}`];
}

function taskWaitLines(read: IssueWorkflowSnapshot | string | undefined): string[] {
  if (read === undefined) return [];
  if (typeof read === "string") return [`Task waits: ${read}`];
  const lines: string[] = [];
  for (const { current, task_wait: wait } of read.people.waits) {
    if (!current || wait == null) continue;
    const job = wait.own_job === undefined ? "" : ` · own job: ${wait.own_job ? "yes" : "no"}`;
    lines.push(
      `- ${wait.task_key} · attempt ${wait.attempt} · launch ${wait.launch} · session ${wait.session} · wait ${wait.id} · ${oneLineJson(wait.waiting_on)} · declared ${wait.declared_at} · due ${wait.wake_at}${job}`
    );
  }
  return lines.length === 0 ? lines : ["Task waits:", ...lines];
}

export function issueSummary(
  issue: IssueWith<"artifacts" | "open_asks" | "progress"> & Reaching,
  events: readonly DispatchEvent[],
  references: IssueReferencesRead,
  inside: readonly string[],
  pictures: readonly string[],
  outgoing: GraphReferences | string,
  linkBase: string | undefined,
  coverage: IssueCoverage | string,
  legion: IssueReadV2 | string,
  agents?: LiveAgents,
  asOf?: string,
  checkIn?: CheckInRead,
  workflow?: IssueWorkflowSnapshot | string
): string {
  const asks = issue.open_asks ?? [];
  const labels = issue.labels ?? [];
  const links = issue.external_links ?? [];
  const sections = referenceSections(references, inside, outgoing);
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
    `Claimed by: ${issue.claim === null ? "nobody" : claimText(issue.claim, agents, { read: issue.reach ?? {}, asOf })}`,
    ...(priority === undefined ? [] : [`Priority: ${priority}`]),
    `Labels: ${labels.length === 0 ? "none" : labels.join(", ")}`,
    ...legionLines(legion, labels),
    componentsLine(issue.components, asOf),
    advancesLine(issue),
    `Route: ${routeText(routeOf(issue), { titles: agents?.titles, asOf })}`,
    repositoryLine(issue),
    dueDateLine(issue),
    `Progress: ${progressText(issue.progress, ", ") || "none"}`,
    ...(specApproval === undefined
      ? []
      : [`Spec ${specApproval.replace(/^Approval/, "approval")}`]),
    ...(typeof coverage === "string"
      ? [`Coverage: ${coverage}`]
      : [
          ...(coverage.gaps ?? []).map((gap) => `Coverage: ${gap}`),
          ...indexOwedLines(coverage.index_owed),
        ]),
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
    ...taskWaitLines(workflow),
    ...checkInSection(checkIn),
    "References:",
    ...sections.references,
    "Events:",
    ...(events.length === 0 ? ["- none"] : events.map(eventLine)),
    ...pictures,
    ...graphSectionLines(references.incoming, outgoing, sections.referencedBy),
  ].join("\n");
}

export function logSummary(issue: IssueWith, events: readonly DispatchEvent[]): string {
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
    case "node.changed":
      return textHead(event.payload.nodes.map(nodeChangeHead).join("; "));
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
      if (close?.disposition === "cancelled") {
        return `status ${event.payload.status} · closed as cancelled${close.reason === undefined ? "" : `: ${textHead(close.reason)}`}`;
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
  if (event.type === "node.changed") {
    const [only, ...others] = event.payload.nodes;
    return only === undefined || others.length > 0 ? undefined : only.address;
  }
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
  const under =
    event.type === "ask.opened" || event.type === "comment.created"
      ? event.payload.under
      : undefined;
  return `- #${event.seq} ${event.type}${ref === undefined ? "" : ` ${ref}`}${under === undefined ? "" : ` under ${under}`} · ${eventActorText(event.actor)} · ${event.created_at}${head === undefined || head === "" ? "" : ` · ${head}`}`;
}

export function childrenSummary(issue: IssueWith<"children">): string {
  return [
    `Key: ${issue.key}`,
    "Children:",
    ...((issue.children ?? []).length === 0
      ? ["- none"]
      : (issue.children ?? []).map((child) => `- ${child.key}: ${child.title} (${child.status})`)),
  ].join("\n");
}
