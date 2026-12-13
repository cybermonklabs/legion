/**
 * Each judge takes what the browser spec counted and answers its breaches and its UNKNOWNs. A
 * breach names the page, the class, the read and its count; an UNKNOWN names what the measure
 * could not count, where the window had to make it.
 *
 * A TAB WHOSE RENDERER CRASHED. The browser spec sees the crash by Playwright's
 * `page.on("crash")` alone, never by a timeout, and then reads and waits on that tab no more.
 * `judgeCrash` makes the crash a breach that names the page and the class or step. It reports a
 * known crash-reason line when matched, otherwise the matcher's limitation. Each class window and
 * group the tab could not then measure is UNKNOWN, with that crash as its one cause (`crashOf`).
 * What the tab measured before the crash, and every other tab, are judged as in a run with no crash.
 *
 * A TAB WHOSE RENDERER STOPPED ANSWERING. A tab whose renderer,
 * with no crash, answers no call of the browser spec's after the load in the load's time, and then
 * no probe of its own in `HANG_PROBE_MS`, stopped answering. Each call of the context's clock
 * waits on every page the context holds open, so the browser spec bounds each call after the load
 * that waits on the pages (`withinBound`), probes each open page once a bound passes
 * (`unansweredPages`), closes each that does not answer, and then steps, reads and waits on it no
 * more. `judgeLost` judges it as a silence: it breaks no bound and is no `crashOf`, and each class
 * window and group the tab could not then measure is UNKNOWN, naming where it stopped answering,
 * so its UNKNOWNs exit 2.
 *
 * THE OWNER OF A READ, for a window that the test hook makes. A hook window is judged by the owner
 * its event names: the owner
 * that Dispatch's broker gives the event (`EventOwnerKey`,
 * `packages/envoy/internal/dispatch/events/broker.go`), which `eventOwnerOf` reads
 * off the frame. It is the event's issue (`issue_key`) where it names one, else its document
 * (`artifact_id`), else its project. An event of none of them is owned by its priority (the
 * payload's `id` of `priority.updated`), by its access group (the payload's `name` of
 * `access_group.changed`), by its references publication (the payload's `artifact_id` of
 * `references.published`, keyed `references:<artifact id>`, not document ownership), or else by
 * the session it addresses: the payload's `target` in the route form `session:<id>`, or the
 * `session_id` of `user_agent_state.updated`. A message to a role has no owner.
 * The owner of a read is read off its route (`ownerOfRead`). The first path
 * parameter of the template that follows an `issues`, `projects`, `artifacts`, `asks`, `agents` or
 * `priorities` segment names an issue, a project, a document, an ask, a session or a priority
 * (`/api/v1/issues/{key}/comments` is a read of issue `key`, `/api/v1/asks/{id}` a read of ask
 * `id`, `/api/v1/agents/{session_id}/messages` a read of session `session_id`,
 * `/api/v1/priorities/{id}/history` a read of priority `id`). A template with none is narrowed by
 * its query's `issue`, `project` or `artifact` where it carries one. Else a query of one `id` and
 * of `kind` `artifact` or `issue` names that document or that issue
 * (`/api/v1/references/questions?id=X&kind=artifact` is a read of document `X`). Every other read
 * is a whole list, such as the Inbox, the roster (`/api/v1/agents`), the agents' states
 * (`/api/v1/me/agents/state`), the priorities (`/api/v1/priorities`), or an issues list narrowed
 * to no owner. No GET route reads one access group or one references publication, so every read
 * of an `access_group.changed` or `references.published` window is another owner's. The references
 * routes read a node's graph edges, a document's references or its question map, not the
 * publication keyed `references:<artifact id>`. The spec reads, once for each id, the issue that
 * holds each ask and each document a hook window's reads name, from the server as the reader
 * (`ownerIssueRead`), as it reads a shown read (`readShownAnswer`): an answer naming no issue
 * leaves an id unresolved, and a lookup that fails makes the affected hook window UNKNOWN through
 * `ownerUnknowns`. A read is the event's own when it names the event's issue. It is the
 * event's own when it names the document the event's frame names (`artifact_id`, not the
 * payload's `artifact_id` of a references publication). It is the event's own when it names an
 * ask or a document that the server placed in the event's issue. For an event of
 * a project and no issue, it is the event's own when it names that project. For an event of a
 * session or of a priority, it is the event's own when it names that session or that priority, so
 * a read of another session is another owner's read. A conversation read of a session that a
 * `message.*` event's `target` or `thread_target` names is also the event's own, whatever the
 * event's owner, since the server's conversation read of that session lists the message
 * (`agentConversationRootsCTE`, `packages/envoy/internal/dispatch/api/messages.go`). A read of an
 * unresolved ask or document is another owner's read. So an issues list of P is no read of an
 * event of issue A: it is a list wider than A. A whole list is always another owner's read.
 */

import { type EventType, isEventType } from "@legion/contracts";

import type { TabWorkPage } from "./pages";
import {
  parseReadKey,
  pathOf,
  type ReadAnswer,
  type RequestKind,
  routeOf,
  type TabAnswer,
} from "./reads";
import type { EventReading, SpanRead } from "./window";

/** Every group of bounds, in the order the report prints them. */
export const TAB_WORK_GROUPS = [
  "requests",
  "hidden",
  "polls",
  "lists",
  "live",
  "sign-in",
  "sockets",
] as const;

export type TabWorkGroup = (typeof TAB_WORK_GROUPS)[number];

/** Whether `name` names a group. */
export function isTabWorkGroup(name: string): name is TabWorkGroup {
  return (TAB_WORK_GROUPS as readonly string[]).includes(name);
}

/** The steps of a run that the five tabs go through beside the class windows, in the run's
 *  order: the class windows come between the calibration and the hidden step. */
export const TAB_STEPS = [
  "the load",
  "the quiet step",
  "the calibration",
  "the hidden step",
] as const;

export type TabStep = (typeof TAB_STEPS)[number];

/** Where a tab's renderer can crash: in a step of the run, or in the window of a class. */
export type CrashWhere = TabStep | EventType;

/** Whether `name` names a step of the run or a class. */
export function isCrashWhere(name: string): name is CrashWhere {
  return (TAB_STEPS as readonly string[]).includes(name) || isEventType(name);
}

/** A crash of a tab's renderer, as `page.on("crash")` saw it: the page, and the step or class
 *  window it crashed in. */
export interface RendererCrash {
  readonly page: TabWorkPage;
  readonly where: CrashWhere;
}

/** One breach of a bound. */
export interface Breach {
  readonly group: TabWorkGroup;
  readonly page: TabWorkPage | null;
  readonly classType: EventType | null;
  readonly read: string | null;
  readonly count: number;
  readonly why: string;
  /** Whether the window was made with the test hook, which the breach says. */
  readonly hookWindow: boolean;
  /** The crash of the page's renderer this breach names (`judgeCrash`); absent on every other. */
  readonly crash?: RendererCrash;
  /** The settle this breach names, with the stalled pages and the bound's readings. */
  readonly busy?: BusySettle;
}

/** One thing a group could not count. */
export interface GroupUnknown {
  readonly group: TabWorkGroup | "run";
  readonly page: TabWorkPage | null;
  readonly classType: EventType | null;
  readonly why: string;
  /** The crash of a tab's renderer that is this UNKNOWN's one cause (`judgeCrash`), or that kept
   *  every uncounted answer of a list read unread (`judgeLists`); absent where the cause is any
   *  other, a zero count with no crash among them. */
  readonly crashOf?: RendererCrash;
  /** The busy settle that is this UNKNOWN's one cause (`judgeStop`), or that cut off every
   *  uncounted answer of a list read unread (`judgeLists`). */
  readonly busyOf?: BusySettleCause;
}

/** A group's judgment: its breaches, its UNKNOWNs, and what it lists apart and judges not. */
export interface GroupVerdict {
  readonly group: TabWorkGroup;
  readonly breaches: readonly Breach[];
  readonly unknowns: readonly GroupUnknown[];
  readonly listedApart: readonly string[];
}

function verdict(
  group: TabWorkGroup,
  breaches: Breach[],
  unknowns: GroupUnknown[],
  listedApart: string[] = []
): GroupVerdict {
  return { breaches, group, listedApart, unknowns };
}

function breach(
  group: TabWorkGroup,
  page: TabWorkPage | null,
  why: string,
  count: number,
  extra: { classType?: EventType | null; read?: string | null; hookWindow?: boolean } = {}
): Breach {
  return {
    classType: extra.classType ?? null,
    count,
    group,
    hookWindow: extra.hookWindow ?? false,
    page,
    read: extra.read ?? null,
    why,
  };
}

// ---------------------------------------------------------------------------------------------
// Owners

/** Whose a read is: an issue's, a project's, a document's, an ask's, a session's, a priority's,
 *  or a whole list's. No route reads one access group or one references publication. */
export type ReadOwner =
  | {
      readonly ownerKind: "issue" | "project" | "artifact" | "ask" | "session" | "priority";
      readonly ownerKey: string;
    }
  | { readonly ownerKind: "list" };

const OWNER_SEGMENTS: Readonly<Record<string, Exclude<ReadOwner["ownerKind"], "list">>> = {
  agents: "session",
  artifacts: "artifact",
  asks: "ask",
  issues: "issue",
  priorities: "priority",
  projects: "project",
};

const OWNER_QUERY: Readonly<Record<string, "issue" | "project" | "artifact">> = {
  artifact: "artifact",
  issue: "issue",
  project: "project",
};

/** The owner a query's `kind` names with its one `id`. */
const OWNER_QUERY_KINDS: Readonly<Record<string, "issue" | "artifact">> = {
  artifact: "artifact",
  issue: "issue",
};

/** The owner of the read `key` (`readKey`'s form: `GET /path?query`). */
export function ownerOfRead(key: string): ReadOwner {
  const { method, url } = parseReadKey(key);
  const match = routeOf(method, url.pathname);
  if (match !== undefined) {
    const segments = match.operation.pathSegments;
    for (let at = 1; at < segments.length; at += 1) {
      const part = segments[at] ?? "";
      const kind = OWNER_SEGMENTS[segments[at - 1] ?? ""];
      if (kind !== undefined && part.startsWith("{") && part.endsWith("}")) {
        const ownerKey = match.pathValues[part.slice(1, -1)];
        if (ownerKey !== undefined) return { ownerKey, ownerKind: kind };
      }
    }
  }
  for (const [name, kind] of Object.entries(OWNER_QUERY)) {
    const ownerKey = url.searchParams.get(name);
    if (ownerKey !== null && ownerKey !== "") return { ownerKey, ownerKind: kind };
  }
  const kind = OWNER_QUERY_KINDS[url.searchParams.get("kind") ?? ""];
  const ids = url.searchParams.getAll("id");
  const ownerKey = ids[0];
  if (kind !== undefined && ids.length === 1 && ownerKey !== undefined && ownerKey !== "") {
    return { ownerKey, ownerKind: kind };
  }
  return { ownerKind: "list" };
}

/** The owner Dispatch's broker gives an event (`EventOwnerKey`,
 *  `packages/envoy/internal/dispatch/events/broker.go`). */
export interface EventOwner {
  readonly ownerKind:
    | "issue"
    | "artifact"
    | "project"
    | "priority"
    | "access_group"
    | "references"
    | "session";
  readonly ownerKey: string;
}

/** A session's route (`model.ParseRoute`'s `sessionRoutePattern`): `session:<id>`. */
const SESSION_ROUTE = /^session:([A-Za-z0-9_-]+)$/u;

/** `value` where it is a text that is not empty, else null. */
function nonEmpty(value: unknown): string | null {
  return typeof value === "string" && value !== "" ? value : null;
}

/** The route an ownerless event addresses: its payload's `target`, or the session of
 *  `user_agent_state.updated`'s `session_id`. */
function addressedRoute(event: EventReading): string | null {
  if (event.eventType !== "user_agent_state.updated") {
    return nonEmpty(field(event.payload, "target"));
  }
  const sessionId = nonEmpty(field(event.payload, "session_id"));
  return sessionId === null ? null : `session:${sessionId}`;
}

/** The owner the broker gives `event`, as `EventOwnerKey` does: its issue, else its document
 *  (`artifact_id`), else its project. An event of none of them is owned by its priority (the
 *  payload's `id` of `priority.updated`), its access group (the payload's `name` of
 *  `access_group.changed`), its references publication (the payload's `artifact_id` of
 *  `references.published`, not the frame's document ownership), or else the session it addresses
 *  (`addressedRoute` in the route form `session:<id>`). Null where the broker gives it no owner,
 *  as a message to a role. A frame carries an empty `project` for an event of no project. */
export function eventOwnerOf(event: EventReading): EventOwner | null {
  const issue = nonEmpty(event.issueKey);
  if (issue !== null) return { ownerKey: issue, ownerKind: "issue" };
  const artifact = nonEmpty(event.artifactId);
  if (artifact !== null) return { ownerKey: artifact, ownerKind: "artifact" };
  const project = nonEmpty(event.projectKey);
  if (project !== null) return { ownerKey: project, ownerKind: "project" };
  if (event.eventType === "priority.updated") {
    const id = nonEmpty(field(event.payload, "id"));
    return id === null ? null : { ownerKey: id, ownerKind: "priority" };
  }
  if (event.eventType === "access_group.changed") {
    const name = nonEmpty(field(event.payload, "name"));
    return name === null ? null : { ownerKey: name, ownerKind: "access_group" };
  }
  if (event.eventType === "references.published") {
    const artifactId = nonEmpty(field(event.payload, "artifact_id"));
    return artifactId === null ? null : { ownerKey: artifactId, ownerKind: "references" };
  }
  const session = SESSION_ROUTE.exec(addressedRoute(event) ?? "")?.[1];
  return session === undefined ? null : { ownerKey: session, ownerKind: "session" };
}

/** The sessions a message event addresses, whatever its owner: the server's conversation read of
 *  each lists the message (`agentConversationRootsCTE`,
 *  `packages/envoy/internal/dispatch/api/messages.go`). */
function messageSessions(event: EventReading): string[] {
  if (!event.eventType.startsWith("message.")) return [];
  return ["target", "thread_target"].flatMap((name) => {
    const session = SESSION_ROUTE.exec(nonEmpty(field(event.payload, name)) ?? "")?.[1];
    return session === undefined ? [] : [session];
  });
}

/** The issue that holds each ask and document the reads of hook windows name, as the server
 *  answered the reader, under `ownerIssueRead`'s `id`. An answer naming no issue leaves an id
 *  unresolved as another owner's read. A lookup that fails (`readShownAnswer`) instead makes the
 *  affected hook window UNKNOWN through `ownerUnknowns`. */
export type OwnerIssues = ReadonlyMap<string, string>;

function heldId(kind: "ask" | "artifact", id: string): string {
  return `${kind}:${id}`;
}

/** The read of the server that answers which issue holds an ask or a document: the id
 *  `OwnerIssues` holds that issue under, the owner's kind, and the path to read. */
export interface OwnerIssueRead {
  readonly id: string;
  readonly kind: "ask" | "artifact";
  readonly path: string;
}

/** The read that answers which issue holds the ask or the document `owner` names; undefined for
 *  an owner of another kind. */
export function ownerIssueRead(owner: ReadOwner): OwnerIssueRead | undefined {
  if (owner.ownerKind === "ask") {
    return {
      id: heldId("ask", owner.ownerKey),
      kind: "ask",
      path: pathOf("getApiV1AsksById", { id: owner.ownerKey }),
    };
  }
  if (owner.ownerKind === "artifact") {
    return {
      id: heldId("artifact", owner.ownerKey),
      kind: "artifact",
      path: pathOf("getApiV1ArtifactsById", { id: owner.ownerKey }),
    };
  }
  return undefined;
}

/** The field `name` of `value`, or undefined where `value` is no object. */
export function field(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;
}

/** The issue the server's answer to `ownerIssueRead`'s path names: the ask's `ask.issue_key`, the
 *  document's `issue_key`. Null for a refusal, such as 403 or 404, and for an answer that names
 *  none, such as a project document's. */
export function issueOfOwnerAnswer(kind: "ask" | "artifact", answer: TabAnswer): string | null {
  if (answer.status !== 200) return null;
  const held = field(kind === "ask" ? field(answer.body, "ask") : answer.body, "issue_key");
  return typeof held === "string" && held !== "" ? held : null;
}

/** Whether the read `key` is a read of `event`'s own issue, document, project, session or
 *  priority, with the issue `ownerIssues` places each ask and document in. A read of a session or
 *  of a priority is the event's own when it names the owner the broker gives the event
 *  (`eventOwnerOf`), and a session's conversation read also when a message event addresses it
 *  (`messageSessions`). No read belongs to a references publication: its payload's artifact id is
 *  not frame document ownership. */
export function isOwnersRead(key: string, event: EventReading, ownerIssues: OwnerIssues): boolean {
  const owner = ownerOfRead(key);
  if (owner.ownerKind === "list") return false;
  if (
    owner.ownerKind === "session" &&
    messageSessions(event).includes(owner.ownerKey) &&
    SESSION_CONVERSATION_OPERATIONS.includes(operationIdOf(key) ?? "")
  ) {
    return true;
  }
  if (owner.ownerKind === "session" || owner.ownerKind === "priority") {
    const eventOwner = eventOwnerOf(event);
    return eventOwner?.ownerKind === owner.ownerKind && eventOwner.ownerKey === owner.ownerKey;
  }
  if (owner.ownerKind === "project") {
    return (
      event.issueKey === null && event.projectKey !== null && owner.ownerKey === event.projectKey
    );
  }
  if (owner.ownerKind === "artifact" && owner.ownerKey === event.artifactId) return true;
  const issue =
    owner.ownerKind === "issue"
      ? owner.ownerKey
      : ownerIssues.get(heldId(owner.ownerKind, owner.ownerKey));
  return event.issueKey !== null && issue === event.issueKey;
}

// ---------------------------------------------------------------------------------------------
// Broad rules

/** A rule that lets an event's window read a read its event did not change, with its reason. */
export interface BroadRule {
  readonly rule: string;
  readonly reason: string;
  readonly names: (event: EventReading, key: string) => boolean;
}

/** The project an issue key belongs to: its key up to the last `-`. */
function projectOfIssue(issueKey: string): string {
  return issueKey.slice(0, Math.max(0, issueKey.lastIndexOf("-")));
}

export const BROAD_RULES: readonly BroadRule[] = [
  {
    names: (event, key) => {
      if (event.eventType !== "project.access_changed" || event.projectKey === null) return false;
      const owner = ownerOfRead(key);
      return (
        owner.ownerKind === "list" ||
        // A session's read and a priority's read belong to no one project, so a change of access
        // names them as it names a whole list.
        owner.ownerKind === "session" ||
        owner.ownerKind === "priority" ||
        (owner.ownerKind === "project" && owner.ownerKey === event.projectKey) ||
        (owner.ownerKind === "issue" && projectOfIssue(owner.ownerKey) === event.projectKey) ||
        owner.ownerKind === "artifact" ||
        owner.ownerKind === "ask"
      );
    },
    reason: "a change of access can change any read of the project",
    rule: "project.access_changed",
  },
  {
    names: (event, key) => {
      if (event.eventType !== "artifact.version") return false;
      const named = field(event.payload, "artifact_id");
      if (typeof named === "string" && named !== "") return false;
      const owner = ownerOfRead(key);
      if (owner.ownerKind === "artifact") return true;
      return (
        owner.ownerKind === "issue" &&
        owner.ownerKey === event.issueKey &&
        parseReadKey(key).route.includes("/artifacts")
      );
    },
    reason: "a version that names no document can change each document read of its issue",
    rule: "artifact.version with no artifact_id",
  },
];

/** The hook-window rule, which the printed list of broad rules holds beside them. */
export const HOOK_WINDOW_RULE = {
  reason:
    "a hook event changes no row, so the server's answers cannot say which reads of its owner it would change: the owner is the one Dispatch's broker gives the event (its issue, else its document, else its project; else its priority, its access group, its references publication or the session it addresses; a message event also owns the conversation read of each session its target or thread_target names, since the server's conversation read of that session lists the message whatever its owner: agentConversationRootsCTE, packages/envoy/internal/dispatch/api/messages.go), and a request to a read of that owner (no route reads one access group or one references publication; a publication's payload artifact_id is not document ownership) is counted and printed, not judged changed or unchanged, and still at most one for each shown read; a request to another owner's read or to a whole list, the roster among them, counts against the bound as in any window",
  rule: "a window the test hook makes is judged by the owner its event names",
} as const;

/** The printed list of broad rules, each with its reason. */
export function broadRuleLines(): string[] {
  return [...BROAD_RULES, HOOK_WINDOW_RULE].map(
    (rule) => `broad rule ${rule.rule}: ${rule.reason}`
  );
}

// ---------------------------------------------------------------------------------------------
// requests

/** One read a page requested in one class window. */
export interface WindowRead {
  readonly key: string;
  readonly requests: number;
  readonly answer: ReadAnswer;
}

/** One page's line of one class window, as `requests` judges it. */
export interface RequestsWindow {
  readonly page: TabWorkPage;
  readonly classType: EventType;
  readonly source: "write" | "hook";
  /** The class event, as the observer received it; null where the window had none. */
  readonly event: EventReading | null;
  /** The requests the page made at its load. */
  readonly loadRequests: number;
  /** Why the class's window is UNKNOWN, or null where it counted. */
  readonly windowUnknown: string | null;
  readonly reads: readonly WindowRead[];
  /** The issue that holds each ask and document a hook window's reads name, which the hook-window
   *  rule reads to know a read of the event's own issue. */
  readonly ownerIssues: OwnerIssues;
}

/** How `requests` reads one read of a window: the bound it is held to, and whether it is judged
 *  by the server's answers. */
export type ReadJudgment = "owner" | "changed" | "unchanged" | "unchanged-broad" | "new";

/** What a breach of `requests` says of a read judged each way; of an unchanged read, a hook window
 *  names the published event instead. */
const REQUESTS_BREACHES: Readonly<Record<ReadJudgment, string>> = {
  changed: "more than one request to a read that the event changed",
  new: "more than one request to a new read",
  owner: "more than one request to a read of the published event's owner",
  unchanged: "a request to a read that the event did not change",
  "unchanged-broad": "more than one request to a read a broad rule names",
};

/** How the read `read` of `window` is judged (the hook-window rule, the broad rules, the answer). */
export function readJudgment(window: RequestsWindow, read: WindowRead): ReadJudgment {
  if (read.answer === "new") return "new";
  if (
    window.source === "hook" &&
    window.event !== null &&
    isOwnersRead(read.key, window.event, window.ownerIssues)
  ) {
    return "owner";
  }
  if (read.answer === "changed") return "changed";
  const event = window.event;
  return event !== null && BROAD_RULES.some((rule) => rule.names(event, read.key))
    ? "unchanged-broad"
    : "unchanged";
}

/** The `requests` group: for each page, class and shown read, at most 1 request where the read's
 *  answer changed; 0 where it did not, unless a broad rule names it (then at most 1); at most 1 to
 *  each new read; and in a hook window, at most 1 to each read of the event's owner, which is not
 *  judged changed or unchanged. UNKNOWN where the page made no request at its load, or where the
 *  class's window is UNKNOWN. */
export function judgeRequests(windows: readonly RequestsWindow[]): GroupVerdict {
  const breaches: Breach[] = [];
  const unknowns: GroupUnknown[] = [];
  const unknownPages = new Set<TabWorkPage>();
  for (const window of windows) {
    if (window.loadRequests === 0 && !unknownPages.has(window.page)) {
      unknownPages.add(window.page);
      unknowns.push({
        classType: null,
        group: "requests",
        page: window.page,
        why: "the page made no request at its load",
      });
    }
    if (window.windowUnknown !== null) {
      unknowns.push({
        classType: window.classType,
        group: "requests",
        page: window.page,
        why: window.windowUnknown,
      });
      continue;
    }
    const hookWindow = window.source === "hook";
    for (const read of window.reads) {
      const judged = readJudgment(window, read);
      const allowed = judged === "unchanged" ? 0 : 1;
      if (read.requests <= allowed) continue;
      const why =
        judged === "unchanged" && hookWindow
          ? "a request to a read that a published event did not change"
          : REQUESTS_BREACHES[judged];
      breaches.push(
        breach("requests", window.page, why, read.requests, {
          classType: window.classType,
          hookWindow,
          read: read.key,
        })
      );
    }
  }
  return verdict("requests", breaches, unknowns);
}

// ---------------------------------------------------------------------------------------------
// hidden

/** One tab's hidden step: all five tabs hidden as `setHidden` does, ten product writes, the clock
 *  run 5 minutes, and the tab shown again. */
export interface HiddenTab {
  readonly page: TabWorkPage;
  /** The read of each request the tab sent while hidden. */
  readonly requestsWhileHidden: readonly string[];
  /** The views and agent streams its open sockets held at 5 minutes. */
  readonly viewsAtFiveMinutes: number;
  readonly agentStreamsAtFiveMinutes: number;
  /** Whether it sent a subscribe frame at its load. */
  readonly subscribedAtLoad: boolean;
  /** The shown reads the ten writes changed, by the server's answers before and after. */
  readonly changedWhileHidden: readonly string[];
  /** Each read it requested once shown, how many times, and their bytes: `bytes` counts the
   *  requests whose response size was read, and `unknownSizes`, absent where that is all of them,
   *  how many are UNKNOWN (`accountSpan`). */
  readonly readsAfterShow: readonly {
    readonly key: string;
    readonly requests: number;
    readonly bytes: number;
    readonly unknownSizes?: number;
  }[];
}

/** The `hidden` group: a hidden tab sends 0 requests and at 5 minutes holds 0 views and 0 agent
 *  streams; shown again, it reads each read that changed while it was hidden once, and no read
 *  more than once. UNKNOWN where the ten writes changed none of its reads, or it sent no subscribe
 *  frame at its load. */
export function judgeHidden(tabs: readonly HiddenTab[]): GroupVerdict {
  const breaches: Breach[] = [];
  const unknowns: GroupUnknown[] = [];
  for (const tab of tabs) {
    const unknown = (why: string) =>
      unknowns.push({ classType: null, group: "hidden", page: tab.page, why });
    if (tab.changedWhileHidden.length === 0) {
      unknown("the tab had no read that the 10 writes changed");
    }
    if (!tab.subscribedAtLoad) unknown("the tab sent no subscribe frame at its load");
    const sent = new Map<string, number>();
    for (const key of tab.requestsWhileHidden) sent.set(key, (sent.get(key) ?? 0) + 1);
    for (const [key, count] of sent) {
      breaches.push(breach("hidden", tab.page, "a request while hidden", count, { read: key }));
    }
    if (tab.viewsAtFiveMinutes > 0) {
      breaches.push(
        breach("hidden", tab.page, "live views held at 5 minutes hidden", tab.viewsAtFiveMinutes)
      );
    }
    if (tab.agentStreamsAtFiveMinutes > 0) {
      breaches.push(
        breach(
          "hidden",
          tab.page,
          "agent streams held at 5 minutes hidden",
          tab.agentStreamsAtFiveMinutes
        )
      );
    }
    const afterShow = new Map(tab.readsAfterShow.map((read) => [read.key, read.requests]));
    for (const key of tab.changedWhileHidden) {
      if ((afterShow.get(key) ?? 0) === 0) {
        breaches.push(
          breach(
            "hidden",
            tab.page,
            "no read, once shown, of a read that changed while hidden",
            0,
            {
              read: key,
            }
          )
        );
      }
    }
    for (const read of tab.readsAfterShow) {
      if (read.requests > 1) {
        breaches.push(
          breach("hidden", tab.page, "more than one request to a read once shown", read.requests, {
            read: read.key,
          })
        );
      }
    }
  }
  return verdict("hidden", breaches, unknowns);
}

// ---------------------------------------------------------------------------------------------
// polls

/** One tab's reads over the quiet step: 5 minutes of its clock with every tab shown and no write. */
export interface PollsTab {
  readonly page: TabWorkPage;
  readonly reads: readonly Pick<SpanRead, "key" | "kind" | "requests">[];
}

function isDispatchKind(kind: RequestKind): boolean {
  return kind === "dispatch" || kind === "auth";
}

/** The `polls` group: 0 requests to a Dispatch route over the quiet step; the GitHub reads are
 *  listed apart, by route, and are no breach. UNKNOWN where the issue page, measured, made no
 *  GitHub read, so its clock did not run. */
export function judgePolls(tabs: readonly PollsTab[]): GroupVerdict {
  const breaches: Breach[] = [];
  const listedApart: string[] = [];
  for (const tab of tabs) {
    for (const read of tab.reads) {
      if (isDispatchKind(read.kind)) {
        breaches.push(
          breach("polls", tab.page, "a request on a timer", read.requests, { read: read.key })
        );
      } else if (read.kind === "github") {
        listedApart.push(`${tab.page} GitHub ${read.key}: ${read.requests}`);
      }
    }
  }
  const issueGithub = tabs.some(
    (tab) => tab.page === "issue" && tab.reads.some((read) => read.kind === "github")
  );
  const issueMeasured = tabs.some((tab) => tab.page === "issue");
  const unknowns: GroupUnknown[] =
    issueGithub || !issueMeasured
      ? []
      : [
          {
            classType: null,
            group: "polls",
            page: "issue",
            why: "the issue page made no GitHub read in the 5 minutes: its clock did not run",
          },
        ];
  return verdict("polls", breaches, unknowns, listedApart);
}

// ---------------------------------------------------------------------------------------------
// lists

/** The list families `lists` bounds, each by the OpenAPI operation ids that read it. A row of
 *  `e2e/__tests__/tab-work-bounds.test.ts` holds each id to the operations of the committed
 *  OpenAPI entries (`API_OPERATIONS`). */
export const LIST_FAMILIES: readonly {
  readonly family: string;
  readonly operationIds: readonly string[];
}[] = [
  {
    family: "the roster",
    operationIds: [
      "getApiV1Agents",
      "getApiV2Agents",
      "getApiV1AgentsStates",
      "getApiV2AgentsStates",
    ],
  },
  {
    family: "the credential pending list",
    operationIds: ["getApiV1CredentialRequests", "getApiV2CredentialRequests"],
  },
  { family: "the Inbox", operationIds: ["getApiV1Inbox", "getApiV2Asks"] },
  {
    family: "the project's issues, which the board reads",
    operationIds: ["getApiV1Issues", "getApiV2Issues", "getApiV2ProjectsByKeyIssues"],
  },
  {
    family: "an issue's comments",
    operationIds: ["getApiV1IssuesByKeyComments", "getApiV2IssuesByKeyComments"],
  },
];

/** The OpenAPI operation ids of a session's conversation read, which a message event that
 *  addresses the session changes. The same test row as `LIST_FAMILIES` holds each id to the
 *  committed OpenAPI entries. */
export const SESSION_CONVERSATION_OPERATIONS: readonly string[] = [
  "getApiV1AgentsBySessionIdMessages",
  "getApiV2AgentsBySessionIdMessages",
];

/** The OpenAPI operation id of the read `key`, or undefined for a read of no route. */
function operationIdOf(key: string): string | undefined {
  const { method, url } = parseReadKey(key);
  return routeOf(method, url.pathname)?.operation.operationId;
}

/** The most items a list read may ask for and be answered. */
export const LIST_LIMIT = 200;

/** The list family the read `key` belongs to, or undefined for a read of none. */
export function listFamilyOf(key: string): string | undefined {
  const operationId = operationIdOf(key);
  return LIST_FAMILIES.find(
    (family) => operationId !== undefined && family.operationIds.includes(operationId)
  )?.family;
}

/** The items a list's answer holds: an array's length, or the longest array an object holds at
 *  its top; null for an answer that holds none. */
export function listItems(body: unknown): number | null {
  if (Array.isArray(body)) return body.length;
  if (typeof body !== "object" || body === null) return null;
  const lengths = Object.values(body)
    .filter((value) => Array.isArray(value))
    .map((value) => (Array.isArray(value) ? value.length : 0));
  return lengths.length === 0 ? null : Math.max(...lengths);
}

/** What became of the original answer to one request of a list read: the items it held, or no
 *  count where its request failed, the body holds no list, or its body could not be read.
 *  `crashedAt` names where the requesting page's renderer crashed, only where that crash kept
 *  the answer from being read, and `busyOf` the busy settle that stopped the run, only where that
 *  stop cut the answer off unread on a page still read (`unreadAnswer`). */
export type ListAnswer =
  | { readonly itemsAnswered: number }
  | {
      readonly itemsAnswered: null;
      readonly crashedAt?: CrashWhere;
      readonly busyOf?: BusySettleCause;
    };

/** One request of a list read a page made, and what became of its answer. */
export type ListRead = { readonly page: TabWorkPage; readonly key: string } & ListAnswer;

/** The answer of a list request whose body was read (`text`): the items it holds, or no count
 *  where the body is no JSON or holds no list. An answer that was read has no crash as a cause. */
export function listAnswerOf(text: string): ListAnswer {
  let body: unknown;
  try {
    body = JSON.parse(text);
  } catch {
    return { itemsAnswered: null };
  }
  // The count reads response bytes the measure already captured, not live page state, so no wait
  // comes before it.
  const items = listItems(body);
  return items === null ? { itemsAnswered: null } : { itemsAnswered: items };
}

/** The answer of a list request that went unread, taken at the moment its read failed or was cut
 *  off, with `loss` the requesting page's first loss at that moment: a crash then is its cause,
 *  and a page gone silent or stopped answering gives it none. A page still read gives it none
 *  either, unless `busy` names the busy settle that stopped the run at that cutoff: that settle is
 *  then its cause. So a crash or a busy settle that comes after an answer was lost is no cause of
 *  it. */
export function unreadAnswer(loss: LostTab | undefined, busy?: BusySettleCause): ListAnswer {
  if (loss?.cause === "crash") return { crashedAt: loss.where, itemsAnswered: null };
  if (loss === undefined && busy !== undefined) {
    return { busyOf: busyCause(busy), itemsAnswered: null };
  }
  return { itemsAnswered: null };
}

/** What `judgeLists` holds of one page's read of a list family. */
interface ListTally {
  /** The first request of the read, which names its page and key. */
  readonly read: ListRead;
  requests: number;
  /** The most items one answer held; null where no answer was counted. */
  most: number | null;
  uncounted: number;
  /** Where the page's renderer crashed, or undefined for no crash, for each uncounted answer. */
  readonly causes: Set<CrashWhere | undefined>;
  /** The busy settle that stopped the run, for each uncounted answer it cut off unread. */
  readonly busy: BusySettleCause[];
}

/** The `lists` group: each read of a list family carries a `limit` of at most 200 and answers at
 *  most 200 items. A read is judged once for each page, its breach counting every request of it
 *  and the most items one answer held. A read with any answer left uncounted is UNKNOWN for its
 *  page, naming the read, however many of its other answers were counted, since an uncounted
 *  answer may have held more than 200 items: its cause is the page's renderer crash only where
 *  that crash kept every uncounted answer of the read unread, and the busy settle that stopped the
 *  run only where that stop cut off every uncounted answer of the read. UNKNOWN where no page read
 *  any of the families. */
export function judgeLists(reads: readonly ListRead[]): GroupVerdict {
  const breaches: Breach[] = [];
  const unknowns: GroupUnknown[] = [];
  const byRead = new Map<string, ListTally>();
  for (const read of reads) {
    if (listFamilyOf(read.key) === undefined) continue;
    const id = `${read.page} ${read.key}`;
    const seen: ListTally = byRead.get(id) ?? {
      busy: [],
      causes: new Set<CrashWhere | undefined>(),
      most: null,
      read,
      requests: 0,
      uncounted: 0,
    };
    seen.requests += 1;
    if (read.itemsAnswered === null) {
      seen.uncounted += 1;
      seen.causes.add(read.crashedAt);
      if (read.busyOf !== undefined) seen.busy.push(read.busyOf);
    } else {
      seen.most = Math.max(seen.most ?? 0, read.itemsAnswered);
    }
    byRead.set(id, seen);
  }
  for (const { busy, causes, most, read, requests, uncounted } of byRead.values()) {
    const family = listFamilyOf(read.key);
    const limit = parseReadKey(read.key).url.searchParams.get("limit");
    const asked = limit === null ? Number.NaN : Number(limit);
    if (!Number.isFinite(asked) || asked > LIST_LIMIT) {
      breaches.push(
        breach(
          "lists",
          read.page,
          limit === null
            ? `a read of ${family} with no limit`
            : `a read of ${family} with limit ${limit}`,
          requests,
          { read: read.key }
        )
      );
    }
    if (most !== null && most > LIST_LIMIT) {
      breaches.push(
        breach("lists", read.page, `${family} answered more than ${LIST_LIMIT} items`, most, {
          read: read.key,
        })
      );
    }
    if (uncounted > 0) {
      const [cause] = causes;
      const crashedAt = causes.size === 1 ? cause : undefined;
      const [busyOf] = busy;
      const why = `${family}: ${uncounted} of ${requests} answers to ${read.key} went uncounted`;
      if (crashedAt !== undefined) {
        unknowns.push({
          classType: null,
          crashOf: { page: read.page, where: crashedAt },
          group: "lists",
          page: read.page,
          why: `${why}: the renderer crashed at ${crashedAt} before they were read`,
        });
      } else if (
        busyOf !== undefined &&
        busy.length === uncounted &&
        busy.every((item) => sameBusySettle(item, busyOf))
      ) {
        unknowns.push({
          busyOf,
          classType: null,
          group: "lists",
          page: read.page,
          why: `${why}: a busy settle stopped the run at ${busyOf.where} during ${busyOf.what} before they were read`,
        });
      } else {
        unknowns.push({ classType: null, group: "lists", page: read.page, why });
      }
    }
  }
  if (byRead.size === 0) {
    unknowns.push({
      classType: null,
      group: "lists",
      page: null,
      why: "no page read any of the bounded lists",
    });
  }
  return verdict("lists", breaches, unknowns);
}

// ---------------------------------------------------------------------------------------------
// live

/** One tab's live sockets over the run, and the frames it received of each class event. */
export interface LiveTab {
  readonly page: TabWorkPage;
  readonly liveSocketsOpened: number;
  /** The most `/ws/live` sockets it held open at once, and how many were open at the end; null at
   *  the end where the measure lost the tab before it, so the end was not observed. */
  readonly mostOpenAtOnce: number;
  readonly openAtEnd: number | null;
  /** Why the end was not observed: a tab loss, or the run's stop. An absent cause on a lost tab
   *  means a renderer crash. */
  readonly lostBy?: LostTab["cause"] | "stop";
  /** Whether it subscribed to the whole events view. */
  readonly subscribedEventsView: boolean;
  /** For each class window: the frames of its event the tab received, and whether the event
   *  changed any of the tab's shown reads. */
  readonly classFrames: readonly {
    readonly classType: EventType;
    readonly eventFrames: number;
    readonly changedShownReads: number;
  }[];
}

/** What a `live` breach says where the tab or run ended before the measurement did. */
const LOST_BEFORE_THE_END: Readonly<Record<NonNullable<LiveTab["lostBy"]>, string>> = {
  crash: "the renderer crashed",
  hung: "the renderer stopped answering",
  silent: "the tab went silent",
  stop: "the run stopped",
};

/** The `live` group: each tab holds exactly 1 `/ws/live` socket, no tab subscribes to the whole
 *  events view, and a tab receives 0 frames of a class event that changed none of its shown
 *  reads. UNKNOWN where a tab opened no `/ws/live` socket. A tab whose renderer crashed or stopped
 *  answering, or that went silent, is judged on what it did before, and holds no bound at an end
 *  it never reached. */
export function judgeLive(tabs: readonly LiveTab[]): GroupVerdict {
  const breaches: Breach[] = [];
  const unknowns: GroupUnknown[] = [];
  for (const tab of tabs) {
    if (tab.liveSocketsOpened === 0) {
      unknowns.push({
        classType: null,
        group: "live",
        page: tab.page,
        why: "the tab opened no /ws/live socket",
      });
      continue;
    }
    const atEnd = tab.openAtEnd;
    if (tab.mostOpenAtOnce > 1 || (atEnd !== null && atEnd !== 1)) {
      const lost = LOST_BEFORE_THE_END[tab.lostBy ?? "crash"];
      const end = atEnd === null ? `; ${lost} before the end` : `, ${atEnd} at the end`;
      breaches.push(
        breach(
          "live",
          tab.page,
          `/ws/live sockets: ${tab.mostOpenAtOnce} open at once${end}`,
          tab.mostOpenAtOnce
        )
      );
    }
    if (tab.subscribedEventsView) {
      breaches.push(breach("live", tab.page, "a subscription to the whole events view", 1));
    }
    for (const frames of tab.classFrames) {
      if (frames.eventFrames > 0 && frames.changedShownReads === 0) {
        breaches.push(
          breach(
            "live",
            tab.page,
            "frames of an event that changed none of the tab's shown reads",
            frames.eventFrames,
            {
              classType: frames.classType,
            }
          )
        );
      }
    }
  }
  return verdict("live", breaches, unknowns);
}

// ---------------------------------------------------------------------------------------------
// sign-in

/** The span of the signed-out clock the bound of the settled signed-out tabs holds over. */
export const SIGNED_OUT_CLOCK_MS = 5 * 60_000;

/** Why the signed-out clock's run stopped before its 5 minutes: every settled tab's count passed
 *  the measure's cap, or the run's real time ran out. */
export type SignedOutStop = "cap" | "real time";

const SIGNED_OUT_STOPS: Readonly<Record<SignedOutStop, string>> = {
  cap: "the cap",
  "real time": "the real-time bound",
};

/** A `window.confirm` the sign-in step accepted: the page asks before it signs out where another
 *  tab does not answer in 300 ms, and the step's act is a reader who signs out. */
export interface AcceptedConfirm {
  /** The tab that asked, as `whoamiByTab` counts them. */
  readonly tab: 1 | 2;
  /** The change whose act the page asked in. */
  readonly change: string;
  readonly message: string;
}

/** The sign-in step's counts: in a context of two tabs at `/`, the `/auth/whoami` requests of each
 *  tab for each change of sign-in; then the requests of two settled signed-out tabs while a third
 *  opens and the clocks run 5 minutes, or until the run stops early. */
export interface SignInSteps {
  /** Each confirm the step accepted, in the order the pages asked. */
  readonly acceptedConfirms: readonly AcceptedConfirm[];
  readonly changes: readonly { readonly change: string; readonly whoamiByTab: readonly number[] }[];
  /** Each settled signed-out tab's requests since the third tab opened, counted when the run of
   *  the clock stopped, or once its 5 minutes ran. */
  readonly settledSignedOutWhoami: readonly number[];
  /** How much of `SIGNED_OUT_CLOCK_MS` the clock ran in whole steps; a step the run gave up on
   *  counts none of its time. */
  readonly signedOutClockMs: number;
  /** Why the run stopped early, or null where the clock ran the whole 5 minutes. */
  readonly signedOutStop: SignedOutStop | null;
}

/** The `sign-in` group: each tab sends at most 1 `/auth/whoami` for each change; the two settled
 *  signed-out tabs send 0 while a third opens. UNKNOWN where neither tab sent one for a change. A
 *  run of the signed-out clock that stopped early is no UNKNOWN where a tab counted requests: the
 *  bound is 0, so that tab's count is a breach of at least that count, which names where the clock
 *  stopped and why. A tab that counted none in a run that stopped early is UNKNOWN, since its 5
 *  minutes were not observed and nothing broke its bound. Each confirm the step accepted is listed
 *  apart, and is no breach and no UNKNOWN: it is the reader's act, not a count. */
export function judgeSignIn(steps: SignInSteps): GroupVerdict {
  const breaches: Breach[] = [];
  const unknowns: GroupUnknown[] = [];
  for (const { change, whoamiByTab } of steps.changes) {
    if (whoamiByTab.every((count) => count === 0)) {
      unknowns.push({
        classType: null,
        group: "sign-in",
        page: null,
        why: `neither tab sent a /auth/whoami when ${change}`,
      });
    }
    whoamiByTab.forEach((count, tab) => {
      if (count > 1) {
        breaches.push(
          breach("sign-in", null, `tab ${tab + 1} when ${change}: /auth/whoami requests`, count)
        );
      }
    });
  }
  const stop = steps.signedOutStop;
  const ran = `${steps.signedOutClockMs / 1000} s of ${SIGNED_OUT_CLOCK_MS / 1000} s`;
  steps.settledSignedOutWhoami.forEach((count, tab) => {
    const what = `settled signed-out tab ${tab + 1} while a third opened`;
    if (stop !== null && count === 0) {
      unknowns.push({
        classType: null,
        group: "sign-in",
        page: null,
        why: `${what}: no /auth/whoami request in the ${ran} the clock ran before ${SIGNED_OUT_STOPS[stop]} stopped it, so its 5 minutes were not observed`,
      });
    } else if (count > 0) {
      const why =
        stop === null
          ? `${what}: /auth/whoami requests`
          : `${what}: /auth/whoami requests, at least ${count} (the clock stopped at ${ran}: ${SIGNED_OUT_STOPS[stop]})`;
      breaches.push(breach("sign-in", null, why, count));
    }
  });
  const listedApart = steps.acceptedConfirms.map(
    ({ change, message, tab }) =>
      `tab ${tab} when ${change}: the page asked to sign out with another tab unanswered (window.confirm), and the step accepted: ${message}`
  );
  return verdict("sign-in", breaches, unknowns, listedApart);
}

// ---------------------------------------------------------------------------------------------
// sockets

/** The `sockets` group: each page holds 0 `/ws/doc` sockets, since no page edits a document.
 *  Never UNKNOWN of its own: 0 sockets is a pass, and a tab
 *  whose renderer crashed or stopped answering, or that went silent, is UNKNOWN by `judgeLost`. */
export function judgeSockets(
  pages: readonly { readonly page: TabWorkPage; readonly docSockets: number }[]
): GroupVerdict {
  const breaches = pages
    .filter((page) => page.docSockets > 0)
    .map((page) => breach("sockets", page.page, "/ws/doc sockets", page.docSockets));
  return verdict("sockets", breaches, []);
}

// ---------------------------------------------------------------------------------------------
// A tab lost to a renderer crash, to silence, or to a renderer that stopped answering

/** A tab's renderer crash, with a known crash-reason line from Chromium's log,
 *  or null if none matched. */
export interface TabCrash extends RendererCrash {
  readonly words: string | null;
}

/** What an unmatched crash reason says in the verdict and diagnostic. */
export const UNMATCHED_CRASH_REASON =
  "no known crash-reason line matched the captured Chromium log";

/** What the measure waits for on a tab before the tab is silent, and how long in real time: the
 *  window's marker on a tab that holds the events view, and a heartbeat on a tab that holds a
 *  `/ws/live` socket. */
export const SILENCE_WAITS = {
  heartbeat: { ms: 90_000, what: "heartbeat on its /ws/live socket" },
  // A tab's marker can wait behind its own work. A tab that has stopped answering is caught
  // before any window, by the heartbeat wait of the quiet step or by
  // the bound on a call of the clock (`HANG_PROBE_MS`), so the marker wait is the load's and costs
  // time only on a tab that is busy.
  marker: { ms: 600_000, what: "frame of the marker" },
} as const;

/** A tab that went silent with no crash: in the step or class window `where`, it received no
 *  frame of what the measure waited for (`missed`, one of `SILENCE_WAITS`) in that wait's time. */
export interface TabSilence {
  readonly page: TabWorkPage;
  readonly where: CrashWhere;
  readonly missed: keyof typeof SILENCE_WAITS;
}

/** How long a probe of one page may go unanswered before the page has stopped answering, once a
 *  call of the browser spec's that waits on the pages passed the load's bound. The probe,
 *  `page.evaluate(() => true)` (or `Date.now()` for a settle), needs only one turn of its main
 *  thread. The longest the measure has seen a main thread held is one render pass of the issue page at
 *  `production-10x`, about 80 s (`LOAD_TIMEOUT_MS`, e2e/tab-work.e2e.ts): 120 s waits out such a
 *  pass with room. A probe is sent only after a call has waited the load's whole bound, so it
 *  costs time only where a page already holds the run. */
export const HANG_PROBE_MS = 120_000;

/** A tab whose renderer stopped answering with no crash: in the step or class window `where`, a
 *  call of the measure that waits on it passed the load's bound, and it answered no probe in
 *  `HANG_PROBE_MS`. */
export interface TabHang {
  readonly page: TabWorkPage;
  readonly where: CrashWhere;
  /** A settle's bound readings, where its page-clock probe caused this hang loss. */
  readonly boundDetail?: string;
}

/** A tab's cumulative main-thread task time, in milliseconds, with the Node wall time of its
 *  answer. A failed or missing read is never a zero task time. */
export type TaskTimeRead =
  | { readonly state: "read"; readonly ms: number; readonly answeredAtMs: number }
  | {
      readonly state: "missing" | "rejected" | "no-task-duration" | "unanswered";
      readonly detail?: string;
    };

/** One open tab's probe at a settle's bound. A rejected page-clock read is an answer for the
 *  hang rule, but cannot establish whether the tab is stalled. */
export interface SettleProbe {
  readonly page: TabWorkPage;
  readonly answered: boolean;
  readonly clockMs: number | null;
  readonly clockRead: "read" | "rejected" | "unanswered";
  readonly clockDetail?: string;
  readonly taskTime: TaskTimeRead;
}

/** The identity shared by a busy settle's breach and the UNKNOWNs it causes. */
export interface BusySettleCause {
  readonly what: string;
  readonly where: CrashWhere;
  readonly pages: readonly TabWorkPage[];
}

/** `busy`'s identity alone, without the readings a `BusySettle` carries. */
export function busyCause(busy: BusySettleCause): BusySettleCause {
  return { pages: busy.pages, what: busy.what, where: busy.where };
}

/** Whether `a` and `b` name one busy settle: the same call at the same step or class window,
 *  with the same stalled pages in any order. */
export function sameBusySettle(a: BusySettleCause, b: BusySettleCause): boolean {
  return (
    a.what === b.what &&
    a.where === b.where &&
    a.pages.length === b.pages.length &&
    a.pages.every((page) => b.pages.includes(page))
  );
}

/** A stalled tab whose task-time change met the busy-settle threshold. */
export interface BusySettleTab {
  readonly page: TabWorkPage;
  readonly clockMs: number;
  readonly taskMs: number;
  readonly readWallMs: number;
}

/** One busy settle, even where several tabs are stalled and busy. */
export interface BusySettle extends BusySettleCause {
  readonly boundMs: number;
  readonly waitedMs: number;
  readonly targetMs: number;
  readonly stalled: readonly BusySettleTab[];
  readonly probes: readonly SettleProbe[];
}

/** The plain readings of a settle that reached its wall-time bound. Closed or crashed tabs are
 *  absent from `probes`: only the tabs the context still holds open are probed. */
export interface SettleAtBound {
  readonly what: string;
  readonly where: CrashWhere;
  readonly boundMs: number;
  readonly waitedMs: number;
  readonly targetMs: number;
  readonly starts: ReadonlyMap<TabWorkPage, TaskTimeRead>;
  readonly probes: readonly SettleProbe[];
}

/** The bound's judgment, and `readings`, all the details its breach or UNKNOWN prints. */
export type SettleJudgment =
  | {
      readonly busy: true;
      readonly settle: BusySettle;
      readonly why: string;
      readonly readings: string;
    }
  | { readonly busy: false; readonly why: string; readonly readings: string };

function taskReadText(read: TaskTimeRead): string {
  if (read.state === "read") return `${read.ms} ms`;
  return `${read.state}${read.detail === undefined ? "" : ` (${read.detail})`}`;
}

/** Judges only the readings: at least one stalled tab, every open tab answered, and every
 *  stalled tab's task-time change at least half the wall time waited. Exactly half counts. */
export function judgeSettle(input: SettleAtBound): SettleJudgment {
  const { what, where, boundMs, waitedMs, targetMs, starts, probes } = input;
  const stalled: BusySettleTab[] = [];
  const details = [
    `${what} at ${where}: wall-time bound ${boundMs} ms, waited ${waitedMs} ms, target page-clock ${targetMs} ms`,
    ...probes.map((probe) => {
      const clock =
        probe.clockRead === "read"
          ? `page-clock ${probe.clockMs} ms`
          : `page-clock ${probe.clockRead}${probe.clockDetail === undefined ? "" : ` (${probe.clockDetail})`}`;
      return `${probe.page}: probe ${probe.answered ? "answered" : "unanswered"}, ${clock}, probe TaskDuration ${taskReadText(probe.taskTime)}`;
    }),
  ];
  let stalledCount = 0;
  let missingTaskTime = false;
  let belowHalf = false;
  for (const probe of probes) {
    if (probe.clockRead !== "read" || probe.clockMs === null || probe.clockMs >= targetMs) continue;
    stalledCount += 1;
    const start: TaskTimeRead = starts.get(probe.page) ?? { state: "missing" };
    const clock = `${probe.page}: stalled, page-clock ${probe.clockMs} ms < target ${targetMs} ms`;
    if (start.state !== "read" || probe.taskTime.state !== "read") {
      missingTaskTime = true;
      details.push(
        `${clock}, task time unavailable: start TaskDuration ${taskReadText(start)}, probe TaskDuration ${taskReadText(probe.taskTime)}`
      );
      continue;
    }
    const taskMs = probe.taskTime.ms - start.ms;
    const readWallMs = probe.taskTime.answeredAtMs - start.answeredAtMs;
    details.push(`${clock}, task time ${taskMs} ms, read-to-read wall time ${readWallMs} ms`);
    if (!(taskMs >= waitedMs / 2)) belowHalf = true;
    stalled.push({ clockMs: probe.clockMs, page: probe.page, readWallMs, taskMs });
  }
  let reason: string | null = null;
  if (probes.some((probe) => !probe.answered)) {
    reason = "a tab did not answer the probe";
  } else if (probes.some((probe) => probe.clockRead !== "read" || probe.clockMs === null)) {
    reason = "a page-clock probe gave no time";
  } else if (stalledCount === 0) {
    reason = "no tab is stalled";
  } else if (missingTaskTime) {
    reason = "a stalled tab has no task-time change";
  } else if (belowHalf) {
    reason = "a stalled tab's task time is below half the wall time waited";
  }
  const readings = details.join("; ");
  if (reason !== null) {
    return { busy: false, readings, why: `not a busy settle: ${reason}; ${readings}` };
  }
  return {
    busy: true,
    readings,
    settle: {
      boundMs,
      pages: stalled.map((tab) => tab.page),
      probes,
      stalled,
      targetMs,
      waitedMs,
      what,
      where,
    },
    why: `busy settle: ${readings}`,
  };
}

/** What a call raced against a bound came to: its value where it settled first, and nothing
 *  where the bound passed first. */
export type Bounded<T> =
  | { readonly settled: true; readonly value: T }
  | { readonly settled: false };

/** Races `call` against `ms` of real time: its value where it settles first, and its error thrown
 *  where it fails first. Where the bound passes first, the call runs on, and the caller may wait
 *  on it again. The bound's timer ends with the race, so none outlives it. */
export async function withinBound<T>(call: Promise<T>, ms: number): Promise<Bounded<T>> {
  const passed = Promise.withResolvers<Bounded<T>>();
  // The bound is the caller's, which it names and justifies: the race ends at the first of the
  // call and the bound, so a call that answers is never held to it.
  const timer = setTimeout(() => passed.resolve({ settled: false }), ms);
  try {
    return await Promise.race([
      call.then((value): Bounded<T> => ({ settled: true, value })),
      passed.promise,
    ]);
  } finally {
    clearTimeout(timer);
  }
}

/** Runs `work` under an absolute deadline of `ms` of real time, armed before the work starts and
 *  never restarted by its progress: its value where it settles first, and its error thrown where
 *  it fails first. Where the deadline passes first, the answer says the work did not settle, and
 *  the signal `work` was given aborts with an error naming the deadline, so a fetch the work
 *  carries ends with its body rather than running on. Nothing waits on the work again. */
export async function withinDeadline<T>(
  ms: number,
  work: (signal: AbortSignal) => Promise<T>
): Promise<Bounded<T>> {
  const controller = new AbortController();
  const passed = Promise.withResolvers<Bounded<T>>();
  const timer = setTimeout(() => {
    // The answer is settled before the abort, so the work's own rejection of it cannot win.
    passed.resolve({ settled: false });
    controller.abort(new Error(`no answer in ${ms / 1000} s`));
  }, ms);
  try {
    return await Promise.race([
      work(controller.signal).then((value): Bounded<T> => ({ settled: true, value })),
      passed.promise,
    ]);
  } finally {
    clearTimeout(timer);
  }
}

/** The pages of `pages` that answer no `probe` within `ms`, in the order given, each probed at once
 *  on a bound of its own. A probe that fails is an answer: a page that is closed, crashed or
 *  navigating away answered, and only a page that answers nothing stopped answering. */
export async function unansweredPages<P>(
  pages: readonly P[],
  probe: (page: P) => Promise<unknown>,
  ms: number
): Promise<P[]> {
  const answered = await Promise.all(
    pages.map(async (page) => {
      const answer = probe(page).then(
        () => undefined,
        () => undefined
      );
      return (await withinBound(answer, ms)).settled;
    })
  );
  return pages.filter((_, at) => answered[at] === false);
}

/** A tab the measure lost before the run's end, and how: its renderer crashed, it went silent, or
 *  its renderer stopped answering. Only a crash is a breach and the cause (`crashOf`) of the
 *  UNKNOWNs it makes. */
export type LostTab =
  | (TabCrash & { readonly cause: "crash" })
  | (TabSilence & { readonly cause: "silent" })
  | (TabHang & { readonly cause: "hung" });

/** What a tab the measure lost makes of the run: the breach that names a crash, and none for a
 *  silence or a hang; an UNKNOWN for each class window and group the tab could not measure; and
 *  what the tab's line says of the loss. */
export interface LostJudgment {
  readonly breach: Breach | null;
  readonly unknowns: readonly GroupUnknown[];
  readonly why: string;
}

/** What a crash of one tab's renderer makes of the run: the breach that names it, and an UNKNOWN
 *  with the crash as its one cause for each class window and group the tab could not measure. */
export interface CrashJudgment extends LostJudgment {
  readonly breach: Breach;
}

/** Whether `lost`, where a tab's renderer crashed or stopped answering or it went silent, cut
 *  short the tab's step or class window `where`, of a run that entered `steps` in that order: the
 *  loss came in `where`, or before it. */
export function cutByCrash(
  lost: RendererCrash | undefined,
  steps: readonly CrashWhere[],
  where: CrashWhere
): boolean {
  if (lost === undefined) return false;
  const at = steps.indexOf(lost.where);
  return at !== -1 && steps.indexOf(where) >= at;
}

/** What each UNKNOWN of a lost tab says: where its renderer crashed, where it went silent and
 *  what it received no frame of, or where its renderer stopped answering. */
function lostWhy(lost: LostTab): string {
  if (lost.cause === "crash") return `the renderer crashed at ${lost.where}`;
  if (lost.cause === "hung") {
    const detail = lost.boundDetail === undefined ? "" : `; ${lost.boundDetail}`;
    return `the renderer stopped answering at ${lost.where}${detail}`;
  }
  const wait = SILENCE_WAITS[lost.missed];
  return `the tab went silent at ${lost.where}: it received no ${wait.what} in ${wait.ms / 1000} s`;
}

/** How the error of a loss the run never entered says the tab was lost. */
const LOST_HOW: Readonly<Record<LostTab["cause"], string>> = {
  crash: "crashed",
  hung: "stopped answering",
  silent: "went silent",
};

/** The UNKNOWN of each class window and group a lost tab could not measure, in a run that entered
 *  `steps` (its steps and class windows) in that order. The step or class window the tab was lost
 *  in is cut short, and so is each one after it, since the measure reads the tab no more: each
 *  class window of them is UNKNOWN for `requests`, the quiet step for `polls` and the hidden step
 *  for `hidden`, and `lists`, `live` and `sockets`, which count over the whole run, are UNKNOWN for
 *  the tab wherever it was lost. A crash is each UNKNOWN's one cause (`crashOf`); a silence or a
 *  hang is no cause of one. */
function lostUnknowns(lost: LostTab, steps: readonly CrashWhere[]): GroupUnknown[] {
  if (!steps.includes(lost.where)) {
    throw new Error(
      `the tab ${lost.page} ${LOST_HOW[lost.cause]} at ${lost.where}, which the run never entered`
    );
  }
  const at: RendererCrash = { page: lost.page, where: lost.where };
  const why = lostWhy(lost);
  const cut = steps.filter((where) => cutByCrash(at, steps, where));
  const unknown = (group: TabWorkGroup, classType: EventType | null = null): GroupUnknown =>
    lost.cause === "crash"
      ? { classType, crashOf: at, group, page: lost.page, why }
      : { classType, group, page: lost.page, why };
  return [
    ...cut.filter(isEventType).map((classType) => unknown("requests", classType)),
    ...(cut.includes("the hidden step") ? [unknown("hidden")] : []),
    ...(cut.includes("the quiet step") ? [unknown("polls")] : []),
    unknown("lists"),
    unknown("live"),
    unknown("sockets"),
  ];
}

/** A tab whose renderer crashed, in a run that entered `steps` (its steps and class windows) in
 *  that order. The breach names the page and the class or step, with a known crash-reason line
 *  when matched, otherwise the matcher's limitation.
 *  It is a breach of `requests`, the group whose windows the five tabs are stepped through and
 *  whose bound every production run checks; a class is named where the tab crashed in its window.
 *  Each class window and group the crash cut short is UNKNOWN (`lostUnknowns`), naming the crash
 *  as its one cause (`crashOf`). The tab's parts before the crash are judged as any tab's, so
 *  their breaches and UNKNOWNs stand beside these. */
export function judgeCrash(crash: TabCrash, steps: readonly CrashWhere[]): CrashJudgment {
  const lost: LostTab = { ...crash, cause: "crash" };
  const unknowns = lostUnknowns(lost, steps);
  const words = crash.words === null ? ` (${UNMATCHED_CRASH_REASON})` : `: ${crash.words}`;
  const named: Breach = {
    ...breach("requests", crash.page, `${lostWhy(lost)}${words}`, 1, {
      classType: isEventType(crash.where) ? crash.where : null,
    }),
    crash: { page: crash.page, where: crash.where },
  };
  return { breach: named, unknowns, why: named.why };
}

/** A tab the measure lost, in a run that entered `steps` in that order: a crash as `judgeCrash`
 *  judges it; and a tab that went silent or whose renderer stopped answering, which breaks no
 *  bound, with an UNKNOWN that names where it was lost (and, for a silence, what it received no
 *  frame of), and no cause, for each class window and group the loss cut short. So a silence's
 *  and a hang's UNKNOWNs exit 2. */
export function judgeLost(lost: LostTab, steps: readonly CrashWhere[]): LostJudgment {
  if (lost.cause === "crash") return judgeCrash(lost, steps);
  return { breach: null, unknowns: lostUnknowns(lost, steps), why: lostWhy(lost) };
}

/** A failure that stopped the measured part of the run, separate from every tab's loss. The
 *  operation names its page only where it ran on one page. `error` is the error's first line. */
export interface RunStop {
  readonly where: CrashWhere;
  readonly what: string;
  readonly page: TabWorkPage | null;
  readonly error: string;
  readonly busy?: BusySettle;
}

/** What the stop prevented the still-read pages and the run from measuring. */
export type StopJudgment = LostJudgment;

/** One source of truth for a phase's completion or refusal cause. Entering a phase alone records
 *  neither: a phase absent from the map is still incomplete when a later operation stops the
 *  run. */
export type StepCompletion =
  | { readonly state: "completed" }
  | { readonly state: "skipped"; readonly why: string };

/** The UNKNOWNs of a run's stop. Completed steps stay measured, and skipped steps keep their own
 *  cause (`judgeSkipped`). Each still-read page's other planned window or step, and its whole-run
 *  groups, name the stop, with a busy settle as their one cause only where it stopped the run.
 *  Lost pages are judged separately by `judgeLost`, against the full plan rather than just the
 *  steps entered before the stop, so their never-run windows keep their own loss as their cause. */
export function judgeStop(
  stop: RunStop,
  pages: readonly TabWorkPage[],
  planned: readonly CrashWhere[],
  completion: ReadonlyMap<CrashWhere, StepCompletion>,
  lost: readonly LostTab[],
  signIn: boolean
): StopJudgment {
  const onPage =
    stop.page === null ? "no page is attributed" : `the operation was on the ${stop.page} page`;
  const why = `the run stopped at ${stop.where}: ${stop.what}; ${onPage}: ${stop.error}`;
  const unmeasured = planned.filter((where) => !completion.has(where));
  const busyOf = stop.busy === undefined ? undefined : busyCause(stop.busy);
  const unknown = (
    group: GroupUnknown["group"],
    page: TabWorkPage | null,
    classType: EventType | null = null
  ): GroupUnknown => ({
    ...(busyOf === undefined ? {} : { busyOf }),
    classType,
    group,
    page,
    why,
  });
  return {
    breach:
      stop.busy === undefined
        ? null
        : {
            ...breach(
              "requests",
              stop.busy.pages.length === 1 ? (stop.busy.pages[0] ?? null) : null,
              stop.error,
              1,
              { classType: isEventType(stop.busy.where) ? stop.busy.where : null }
            ),
            busy: stop.busy,
          },
    unknowns: [
      unknown("run", null),
      ...pages
        .filter((page) => !lost.some((item) => item.page === page))
        .flatMap((page) => [
          ...unmeasured
            .filter(isEventType)
            .map((classType) => unknown("requests", page, classType)),
          ...(unmeasured.includes("the quiet step") ? [unknown("polls", page)] : []),
          ...(unmeasured.includes("the hidden step") ? [unknown("hidden", page)] : []),
          unknown("lists", page),
          unknown("live", page),
          unknown("sockets", page),
        ]),
      ...(signIn ? [unknown("sign-in", null)] : []),
    ],
    why,
  };
}

/** Each skipped class window is UNKNOWN for requests, even without a later stop. Earlier tab
 *  losses keep their own causes; a loss after the refusal cannot replace it. A skipped calibration
 *  has no page's class coverage and is already reported as a run UNKNOWN. */
export function judgeSkipped(
  completion: ReadonlyMap<CrashWhere, StepCompletion>,
  pages: readonly TabWorkPage[],
  steps: readonly CrashWhere[],
  lost: readonly LostTab[]
): GroupUnknown[] {
  return [...completion].flatMap(([where, result]): GroupUnknown[] => {
    if (!isEventType(where) || result.state !== "skipped") return [];
    const classType: EventType = where;
    return pages
      .filter((page) => !lost.some((item) => item.page === page && cutByCrash(item, steps, where)))
      .map((page): GroupUnknown => ({ classType, group: "requests", page, why: result.why }));
  });
}

/** The run's own UNKNOWN for each read of `page`, in the step or class window `where` that the
 *  page measured to its end, whose response size could not be read for some of its requests. It
 *  names the page, the class of a class window, the read and the step. No bound counts bytes, so
 *  every group's judgment, and every request count and byte that was read, stands beside it; but a
 *  printed byte count the run could not observe exits 2, a crash of another page or not, since no
 *  crash is its cause. */
export function judgeBytes(
  page: TabWorkPage,
  where: CrashWhere,
  reads: readonly Pick<SpanRead, "key" | "requests" | "unknownSizes">[]
): GroupUnknown[] {
  const classType = isEventType(where) ? where : null;
  const span = classType === null ? where : "its class window";
  const unknowns: GroupUnknown[] = [];
  for (const read of reads) {
    if (read.unknownSizes === undefined) continue;
    unknowns.push({
      classType,
      group: "run",
      page,
      why: `${read.key}: the response size of ${read.unknownSizes} of its ${read.requests} requests in ${span} could not be read, so those bytes are UNKNOWN`,
    });
  }
  return unknowns;
}

/** `verdicts` with each lost tab's breach, a crash's, and its UNKNOWNs added to the verdict of its
 *  group, and a verdict made for a group the run did not judge, in the order of
 *  `TAB_WORK_GROUPS`. */
export function withCrashes(
  verdicts: readonly GroupVerdict[],
  lost: readonly LostJudgment[]
): GroupVerdict[] {
  return TAB_WORK_GROUPS.flatMap((group): GroupVerdict[] => {
    const judged = verdicts.find((item) => item.group === group);
    const breaches = lost
      .flatMap((item) => (item.breach === null ? [] : [item.breach]))
      .filter((item) => item.group === group);
    const unknowns = lost.flatMap((item) => item.unknowns).filter((item) => item.group === group);
    if (judged === undefined && breaches.length === 0 && unknowns.length === 0) return [];
    return [
      verdict(
        group,
        [...(judged?.breaches ?? []), ...breaches],
        [...(judged?.unknowns ?? []), ...unknowns],
        [...(judged?.listedApart ?? [])]
      ),
    ];
  });
}

/** Known crash-reason lines: `v8_oom.cc`, `javascript OOM`, `Out of memory`, `FATAL`, `Check failed`,
 *  or `chrome_debug_urls.cc`'s `Intentionally crashing` line. Linux's OOM-score permission warning
 *  reports a failed container adjustment, not why a process died. */
const CRASH_LINE =
  /v8_oom\.cc|javascript OOM|Out of memory|FATAL|Check failed|chrome_debug_urls\.cc.*Intentionally crashing/u;

/** The newest known crash-reason line in Chromium's log `text`, with its
 *  `[pid:tid:time:LEVEL:file:line] ` prefix stripped, or null if no known crash-reason line matched. */
export function crashWords(text: string): string | null {
  const line = text
    .split("\n")
    .filter((item) => CRASH_LINE.test(item))
    .at(-1);
  const words = line?.replace(/^\[[^\]]*\]\s*/u, "").trim() ?? "";
  return words === "" ? null : words;
}
