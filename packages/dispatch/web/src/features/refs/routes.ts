import {
  ASK_URGENCIES,
  decodeBlockId,
  hasControlCharacter,
  isSessionId,
  itemFromSearch,
  PLAIN_ISSUE_TABS,
  SESSION_ID_PATTERN,
  shortSessionId,
} from "@legion/contracts";
import { matchPath } from "react-router-dom";

import type { ArtifactOwner } from "../../api/client";
import { dispatchOrigins } from "../../api/origins";
import type { Artifact } from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { addressPath } from "../../lib/page-address";
import { agentsAddress } from "../agents/agent-search";
import { INBOX_ROW_TYPES } from "../inbox/list-row";
import { EVERYONE_FILTER_VALUE } from "../inbox/sections";
import {
  type BlockTarget,
  blockFragment,
  itemOfBlock,
  parseBlockReference,
  withBlock,
} from "./block-reference";
import { countReferenceRead } from "./reference-reads";
import { pageInBound, routeInBound } from "./target-id";

type DocumentItem = { kind: "ask" | "comment"; id: string };

export type IssueRoute =
  | { key: string; kind: "issue" }
  | ({ key: string; kind: "spec" } & BlockTarget)
  | { key: string; kind: "verification" }
  | { key: string; kind: "plan" }
  | { key: string; kind: "steps" }
  | { key: string; kind: "conversation" }
  | { key: string; kind: "activity" }
  | { key: string; kind: "decisions" }
  | { key: string; kind: "children" }
  | { key: string; kind: "artifacts" }
  /** The new issue page's Documents (part N's R2, R4), `/issues/<key>/documents`: not
   *  `documents`, which a project's route holds (`ProjectRoute`, `isProjectRoute`). Today's page
   *  has no tab there and draws Not found (`features/issue/IssuePage.tsx`). */
  | { key: string; kind: "issue-documents" }
  | { key: string; kind: "collaborators" }
  | { key: string; kind: "handoff"; handoffId: string }
  | { key: string; kind: "dashboard" }
  | { key: string; kind: "threads"; record?: string }
  | ({
      key: string;
      kind: "artifact";
      slug: string;
      version?: number;
    } & BlockTarget)
  | ({ key: string; kind: "ask"; id: string } & BlockTarget)
  | ({ key: string; kind: "comment"; id: string } & BlockTarget)
  | ({ key: string; kind: "message"; id: string } & BlockTarget);

/** `project` is the bare `/projects/:key`, which opens on `architecture` when the project has
 *  an architecture source and on `issues` otherwise (`ProjectPage`'s open-on rule); the Issues
 *  tab and its `?label=`/`?status=`/`?q=` filter URLs live at `/issues`. */
export type ProjectRoute =
  | { kind: "project"; project: string }
  | { kind: "architecture"; project: string }
  | { kind: "issues"; project: string }
  | { kind: "documents"; project: string }
  | ({
      kind: "document";
      project: string;
      slug: string;
      version?: number;
      item?: DocumentItem;
    } & BlockTarget);

export type DispatchRoute = IssueRoute | ProjectRoute;
export type ProjectDocumentRoute = Extract<ProjectRoute, { kind: "document" }>;
/** An artifact of an agent's conversation - a picture sent in a direct message on the Agents
 *  page - named by the agent's session id as written, at `/agents/<session id>/artifacts/<slug>`. */
export type AgentArtifactRoute = {
  kind: "agent-artifact";
  session: string;
  slug: string;
  version?: number;
};
/** A component of a project's architecture, `dispatch://<PROJECT>/component/<id>`, shown on the
 *  project's Architecture tab. */
export type ComponentRoute = { kind: "component"; project: string; id: string };
/**
 * A party a reference names: the agent whose session id it carries, the role a token names, or
 * the person a login names. A party is a reader rather than a record, so the reference graph
 * stores no node and no edge for one (Go's `refs.TargetOf`), and a person has no page at all
 * (`buildReferencePath`).
 */
export type PartyRoute =
  | { kind: "agent-session"; session: string }
  | { kind: "role"; role: string }
  | { kind: "person"; login: string };
export type DispatchReferenceRoute =
  | IssueRoute
  | ProjectDocumentRoute
  | AgentArtifactRoute
  | ComponentRoute
  | PartyRoute;
/** A reference that opens a page of this dashboard: every kind but a person, whom nothing
 *  shows (R5). It is what `buildReferencePath` takes, so a sink holding a reference a person
 *  typed has to answer for that kind itself - drawing its words where a link would be - rather
 *  than writing a path that names no page. */
export type PagedReferenceRoute = Exclude<DispatchReferenceRoute, { kind: "person" }>;
/**
 * The five fields the Inbox filters, sorts and groups by. Assignee is one of them, but it keeps
 * a vocabulary of its own in the address - repeated `?assignee=`, with `everyone` and
 * `unassigned` - because a person's email is not a word this page invented, so it rides in
 * `InboxRoute.assignees` rather than in that type's `filters`. These are the words the Inbox's
 * address reads and writes: this file's Inbox block (`InboxRoute`, `parseInboxSearch` and
 * `buildInboxPath`) is the grammar the Inbox runs until the later piece of INFRA-3135 that
 * converts the Inbox, and `features/inbox/inbox-route.ts` holds the same grammar for the Agents
 * page's link to the Inbox.
 */
export const INBOX_DIMENSIONS = ["priority", "urgency", "type", "project", "assignee"] as const;
export type InboxDimension = (typeof INBOX_DIMENSIONS)[number];

/** The four dimensions whose chosen values are comma lists in the address. */
export const INBOX_FILTER_FIELDS = ["priority", "urgency", "type", "project"] as const;
export type InboxFilterField = (typeof INBOX_FILTER_FIELDS)[number];

/** How the list is ordered, `?sort=`; `newest` is the default and is left out of the address. */
export const INBOX_SORTS = ["newest", ...INBOX_DIMENSIONS] as const;
export type InboxSort = (typeof INBOX_SORTS)[number];

/** How the list is banded, `?group=`; `priority` is the default and is left out of the address.
 *  `waiting-on` is the turn banding the Inbox had before it had any other, the one
 *  `?section=needs-you` narrows to: the address keeps that older name for the link that was
 *  already written, and Group by says `waiting-on` for the same idea. */
export const INBOX_GROUP_BYS = [...INBOX_DIMENSIONS, "waiting-on", "none"] as const;
export type InboxGroupBy = (typeof INBOX_GROUP_BYS)[number];

/** Which of the reader's two lists is shown, the View menu's **Show**: their Inbox - every
 *  undismissed row, read or not - or what they have dismissed out of it. `inbox` is the default
 *  and is left out of the address, where the other is `?show=dismissed`. */
export const INBOX_SHOWS = ["inbox", "dismissed"] as const;
export type InboxShow = (typeof INBOX_SHOWS)[number];

/** The value every filter uses for a row the field says nothing about: an issue with no
 *  priority, a thread with no urgency, a row belonging to no project. */
export const NO_FILTER_VALUE = "none";

/** The values the priority, urgency and type fields offer, in the order the control lists
 *  them. */
export const INBOX_PRIORITY_VALUES = ["P0", "P1", "P2", "P3", NO_FILTER_VALUE] as const;
export const INBOX_URGENCY_VALUES = [...ASK_URGENCIES, NO_FILTER_VALUE] as const;
export const INBOX_TYPE_VALUES = INBOX_ROW_TYPES;

/** Each filter field's vocabulary, the table the address reads: the words the address keeps for
 *  the field. The Filter panel reads the lists above directly (`features/inbox/InboxBar.tsx`'s
 *  `fieldOptions`), and this table holds them, so the field's control lists them in the same
 *  order. The address drops any other word, which would match no row: this file's Inbox block
 *  (`parseInboxSearch`), the grammar the Inbox runs until the later piece of INFRA-3135 that
 *  converts the Inbox, drops it, and so does `features/inbox/inbox-route.ts`, which holds the
 *  same grammar for the Agents page's link to the Inbox. `project` has no vocabulary, because a
 *  project key is whatever somebody created: the address keeps any non-empty word, and the
 *  control lists the keys its rows carry and then `none`. */
export const INBOX_FILTER_VOCABULARY: Readonly<
  Record<InboxFilterField, readonly string[] | undefined>
> = {
  priority: INBOX_PRIORITY_VALUES,
  project: undefined,
  type: INBOX_TYPE_VALUES,
  urgency: INBOX_URGENCY_VALUES,
};

/** The Inbox at `/`, optionally narrowed to one agent's asks (`?agent=<session id>`); with
 *  `section=needs-you` only the asks waiting on the viewer are shown. Every field below is
 *  absent while it holds its default, so a plain `/` is the Inbox as it opens. */
export interface InboxRoute {
  agent?: string;
  /** The row the Inbox has selected, the one its reading pane shows: an ask's id, or a thread's
   *  `reply:<thread id>` / `agent:<message id>` (`rowId`, `features/inbox/list-row.ts`). The
   *  address is the whole memory of that selection, so a link carries the reader's place. */
  item?: string;
  section?: "needs-you";
  /** The text the Inbox's search box narrows the list by, as typed. It is a field of the route
   *  rather than a search parameter of its own because `buildInboxPath` rebuilds the whole query
   *  string from this type and `usePaneSelection` navigates with it on every selection change, so
   *  a parameter outside the type would be dropped by the next `j`. */
  q?: string;
  /** Who the listed asks are for. Absent is the page's default, the reader's own work; an empty
   *  array is the cleared filter, every question; a value is a person's lowercase email or the
   *  literal `unassigned`. */
  assignees?: readonly string[];
  /** `?show=dismissed`, the View menu's **Show** switch on **Dismissed**: what the reader has
   *  dismissed out of their Inbox, newest dismissal first. Absent is the Inbox itself, every
   *  undismissed row, read or not. */
  show?: "dismissed";
  sort?: InboxSort;
  group?: InboxGroupBy;
  /** The chosen values of each filter field, one comma list per field in the address. A field
   *  with nothing chosen is absent, never an empty array. */
  filters?: Partial<Record<InboxFilterField, readonly string[]>>;
}

/** Every tab of the issue page, each the path segment that opens it (`/issues/<KEY>/<tab>`). The
 *  dashboard's pages file (`dashboard-pages-file.ts`) is generated from this list, so a tab added
 *  here reaches the server's and the agent client's readers of a dashboard address, unless its
 *  page names nothing in text, as Dashboard's does (`parseIssuePath`). */
export const ISSUE_TABS = [
  "spec",
  "verification",
  "plan",
  "steps",
  "conversation",
  "children",
  "artifacts",
  "activity",
  "decisions",
  "dashboard",
  "collaborators",
] as const;
export type IssueTab = (typeof ISSUE_TABS)[number];

/** The path segments under an issue that open one of its documents by slug
 *  (`/issues/<KEY>/artifacts/<slug>`): the plural the dashboard writes, and the singular it reads
 *  as the same page. */
export const ISSUE_DOCUMENT_SEGMENTS = ["artifacts", "artifact"] as const;

/** The slug of an issue's `decisions.md`, the document its Decisions tab is a view of. */
export const DECISIONS_DOCUMENT_SLUG = "decisions-md";

/** An issue tab whose whole route is the tab itself (`@legion/contracts`'s `PLAIN_ISSUE_TABS`,
 *  which the server reads the same way): no block, no slug, no id. Each one is parsed from the
 *  segment of its own name, built as `<issue>/<kind>`, shown as `<KEY> <kind>` and is the tab of
 *  its own name, so the chains below hold the seven in one arm rather than one apiece and an eighth
 *  tab is that list. The spec, the conversation and the decisions stay out of it: a spec route
 *  carries a block, the conversation is written `log` in a reference and `conversation` in a
 *  path, and the Decisions tab is a view of the issue's `decisions.md`, which a reference names as
 *  that document. */
type PlainIssueTab = (typeof PLAIN_ISSUE_TABS)[number];

/** The plain tab a path segment names, or `undefined` for anything else. */
function plainIssueTab(value: string): PlainIssueTab | undefined {
  return PLAIN_ISSUE_TABS.find((tab) => tab === value);
}

type PlainIssueRoute = Extract<IssueRoute, { kind: PlainIssueTab }>;

/** Whether the route is one of those tabs, narrowing it for the builders below and leaving the
 *  rest of the union to the arms that follow. */
function isPlainIssueRoute(
  route: DispatchRoute | DispatchReferenceRoute
): route is PlainIssueRoute {
  return PLAIN_ISSUE_TABS.some((tab) => tab === route.kind);
}

const projectKeyPattern = "[A-Z][A-Z0-9]{1,9}";
const issueKeyPattern = `${projectKeyPattern}-[1-9]\\d*`;
const issueKeyOnlyPattern = new RegExp(`^${issueKeyPattern}$`);
const projectKeyOnlyPattern = new RegExp(`^${projectKeyPattern}$`);
const issuePathPattern = new RegExp(`^/issues/(${issueKeyPattern})(?:/(.*))?$`);
const projectPathPattern = new RegExp(`^/projects/(${projectKeyPattern})(?:/(.*))?$`);
/** A document of an issue by slug, under any segment of `ISSUE_DOCUMENT_SEGMENTS`. */
const issueDocumentPathPattern = new RegExp(
  `^(?:${ISSUE_DOCUMENT_SEGMENTS.join("|")})/([^/?#\\s]+)$`
);
/** The slug Dispatch gives a document, the one a reference can name. */
const artifactSlugPattern = "[a-z0-9]+(?:-[a-z0-9]+)*";
const artifactSlugOnlyPattern = new RegExp(`^${artifactSlugPattern}$`);
const issueArtifactReferencePattern = new RegExp(
  `^artifact/(${artifactSlugPattern})(?:@v([1-9]\\d*))?$`
);
const projectArtifactReferencePattern = new RegExp(
  `^artifact/(${artifactSlugPattern})(?:@v([1-9]\\d*))?(?:/(ask|comment)/([^/?#\\s]+))?$`
);
/** An agent artifact's reference after `dispatch://agent/`: the session id by the server's rule
 *  (`SESSION_ID_PATTERN`), then the artifact's slug and the version it pins. */
const agentArtifactReferencePattern = new RegExp(
  `^(${SESSION_ID_PATTERN})/artifact/(${artifactSlugPattern})(?:@v([1-9]\\d*))?$`,
  "u"
);
const agentArtifactPathPattern = /^\/agents\/([^/]+)\/artifacts\/([^/]+)$/;
/** A component's reference after `dispatch://<PROJECT>/`: the component id, the lowercase slug
 *  the server reads (`text.ComponentIDPattern`). */
const componentReferencePattern = /^component\/([a-z0-9](?:[a-z0-9-]*[a-z0-9])?)$/;
/** A role's token, the charset a `role:<token>` delivery route is written in (the server's
 *  `model.ParseRoute`). */
const roleTokenOnlyPattern = /^[a-z0-9-]+$/;
/** A session id a `session:<id>` delivery route is written with, the server's `model.ParseRoute`
 *  again. It is narrower than the ids a reference may name (`SESSION_ID_PATTERN`, which takes
 *  `.` and `:` among the rest), so a body can write an agent address no route reaches. */
const sessionRouteIDPattern = /^[A-Za-z0-9_-]+$/;
/** A person's login: their email lowercased, the stored form of a login (the server's
 *  `model.CanonicalLogin`). A login written any other way names nobody Dispatch holds. */
const personLoginOnlyPattern = /^[a-z0-9._%+'-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$/;
/** One machine's page: `/machines/<machine>`, the machine name as one percent-encoded segment. */
const machinePathPattern = /^\/machines\/([^/]+)$/;

/** The page of an agent's artifact, the router's pattern for `AgentArtifactRoute`. */
export const AGENT_ARTIFACT_PATH = "/agents/:sessionId/artifacts/:slug";

/** The segment a `dispatch://` reference writes the conversation tab as: agents write the
 *  conversation as `dispatch://KEY/log`, and the browser path is `/conversation`. The reader of a
 *  reference (`parseIssueReference`) takes it, and the dashboard's pages file writes the
 *  conversation's reference as it (`dashboard-pages-file.ts`). Every other tab is written in a
 *  reference as its own name. */
export const CONVERSATION_REFERENCE_SEGMENT = "log";

export function isProjectRoute(
  route: DispatchRoute | DispatchReferenceRoute
): route is ProjectRoute {
  return (
    route.kind === "project" ||
    route.kind === "architecture" ||
    route.kind === "issues" ||
    route.kind === "documents" ||
    route.kind === "document"
  );
}

export function isPrimaryDocumentArtifactRoute(
  route: IssueRoute,
  artifact: Pick<Artifact, "kind" | "primary"> | undefined
): boolean {
  return route.kind === "artifact" && artifact?.primary === true && artifact.kind === "doc";
}

export function issueTabForRoute(
  route: IssueRoute,
  artifact: Pick<Artifact, "kind" | "primary"> | undefined
): IssueTab {
  if (isPlainIssueRoute(route)) {
    return route.kind;
  }
  if (route.kind === "conversation") {
    return "conversation";
  }
  if (route.kind === "decisions") {
    return "decisions";
  }
  if (route.kind === "dashboard") {
    return "dashboard";
  }
  if (route.kind === "artifact") {
    return isPrimaryDocumentArtifactRoute(route, artifact) ? "spec" : "artifacts";
  }
  return route.kind === "issue" || route.kind === "spec" ? "spec" : "conversation";
}

/** A path segment decoded; `undefined` for one that does not decode, decodes empty, or decodes to
 * a control character, which no id or slug holds and the server's `text.Extract` refuses. */
function decodedSegment(value: string): string | undefined {
  try {
    const decoded = decodeURIComponent(value);
    return decoded === "" || hasControlCharacter(decoded) ? undefined : decoded;
  } catch {
    return undefined;
  }
}

function version(value: string | null | undefined): number | undefined | null {
  if (value === null || value === undefined || value === "") {
    return undefined;
  }
  return /^[1-9]\d*$/.test(value) ? Number(value) : null;
}

/** A route's slug percent-decoded and its version parsed; `undefined` when either names nothing. */
function decodedSlugAndVersion(
  slug: string,
  versionValue: string | null | undefined
): { slug: string; version: number | undefined } | undefined {
  const decodedSlug = decodedSegment(slug);
  const parsedVersion = version(versionValue);
  return decodedSlug === undefined || parsedVersion === null
    ? undefined
    : { slug: decodedSlug, version: parsedVersion };
}

function artifactRoute(
  key: string,
  slug: string,
  versionValue?: string | null
): IssueRoute | undefined {
  const parsed = decodedSlugAndVersion(slug, versionValue);
  if (parsed === undefined) {
    return undefined;
  }
  return parsed.version === undefined
    ? { key, kind: "artifact", slug: parsed.slug }
    : { key, kind: "artifact", slug: parsed.slug, version: parsed.version };
}

function projectDocumentRoute(
  project: string,
  slug: string,
  versionValue: string | null | undefined,
  item?: { kind: "ask" | "comment"; id: string }
): ProjectDocumentRoute | undefined {
  const parsed = decodedSlugAndVersion(slug, versionValue);
  if (parsed === undefined) {
    return undefined;
  }
  return {
    ...(item === undefined ? {} : { item }),
    kind: "document",
    project,
    slug: parsed.slug,
    ...(parsed.version === undefined ? {} : { version: parsed.version }),
  };
}

/** An agent's artifact route; the session id is taken as written, the slug and version as an
 *  issue artifact's are. */
function agentArtifactRoute(
  session: string,
  slug: string,
  versionValue: string | null | undefined
): AgentArtifactRoute | undefined {
  const parsed = decodedSlugAndVersion(slug, versionValue);
  if (!isSessionId(session) || parsed === undefined) {
    return undefined;
  }
  return parsed.version === undefined
    ? { kind: "agent-artifact", session, slug: parsed.slug }
    : { kind: "agent-artifact", session, slug: parsed.slug, version: parsed.version };
}

/** The route of an issue's `dispatch://` reference by what follows its key. Nothing, or nothing
 *  after a trailing slash (`dispatch://CORE-1/`), is the issue itself, as the server's
 *  `text.parseDispatch` reads it; every other empty tail - `artifact/`, `ask/`, `spec/`, a second
 *  slash - names nothing there, and nothing here. */
function parseIssueReference(key: string, target: string | undefined): IssueRoute | undefined {
  if (target === undefined || target === "") {
    return { key, kind: "issue" };
  }
  if (target === "spec") {
    return { key, kind: "spec" };
  }
  const plain = plainIssueTab(target);
  if (plain !== undefined) {
    return { key, kind: plain };
  }
  if (target === CONVERSATION_REFERENCE_SEGMENT || target === "conversation") {
    return { key, kind: "conversation" };
  }
  const artifact = target.match(issueArtifactReferencePattern);
  if (artifact !== null) {
    return artifactRoute(key, artifact[1] ?? "", artifact[2]);
  }
  const item = target.match(/^(ask|comment|message)\/([^/?#\s]+)$/);
  const id = item?.[2] === undefined ? undefined : decodedSegment(item[2]);
  if (item === null || id === undefined) {
    return undefined;
  }
  return {
    id,
    key,
    kind: item[1] === "ask" ? "ask" : item[1] === "comment" ? "comment" : "message",
  };
}

/** A `dispatch://` reference's route as text cites it, which the server's `text.Extract` indexes:
 * one holding a control character names nothing, and so does one past the bounds the graph keys
 * (`routeInBound`); a fragment names a block (`parseBlockReference`, `withBlock`) or nothing. Only
 * where plain text becomes a reference - linkifying or shortening a bare `dispatch://` string,
 * titling a URL an author left as text in a rendered body (`referenceRouteFromHref`), reading a
 * composer's text - since that must match what the server indexes. */
export function parseDispatchReference(value: string): DispatchReferenceRoute | undefined {
  const route = parseNodeReference(value);
  return route !== undefined && routeInBound(route) ? route : undefined;
}

/** A node's own `dispatch://` reference - one the API returned for a node, one the dashboard wrote
 * for one it shows, or one an author named explicitly as a link's target or a picture's source -
 * as its route, whatever the length of its target id or its block's id: the bounds
 * `parseDispatchReference` holds text to decide only what text cites, and drawing or opening a
 * node is a read, which the server answers for a node of any name by its own reference. */
export function parseNodeReference(value: string): DispatchReferenceRoute | undefined {
  if (hasControlCharacter(value)) {
    return undefined;
  }
  const hash = value.indexOf("#");
  if (hash !== -1) {
    const document = value.slice(0, hash);
    const target = parseBlockReference(document, value.slice(hash + 1));
    return target === undefined
      ? undefined
      : withBlock(parseNodeReference(document), target.block, target.pin);
  }
  const match = value.match(/^dispatch:\/\/([^/]+)(?:\/(.*))?$/);
  if (match === null) {
    return undefined;
  }
  const key = match[1];
  const target = match[2];
  if (key === undefined) {
    return undefined;
  }
  if (issueKeyOnlyPattern.test(key)) {
    return parseIssueReference(key, target);
  }
  if (key === "agent") {
    const artifact = target?.match(agentArtifactReferencePattern);
    if (artifact !== null && artifact !== undefined) {
      return agentArtifactRoute(artifact[1] ?? "", artifact[2] ?? "", artifact[3]);
    }
    // The session on its own is the agent itself; everything under it is what that agent's
    // conversation owns, which is a document and nothing else.
    return target !== undefined && isSessionId(target)
      ? { kind: "agent-session", session: target }
      : undefined;
  }
  if (key === "role") {
    return target !== undefined && roleTokenOnlyPattern.test(target)
      ? { kind: "role", role: target }
      : undefined;
  }
  if (key === "person") {
    return target !== undefined && personLoginOnlyPattern.test(target)
      ? { kind: "person", login: target }
      : undefined;
  }
  if (!projectKeyOnlyPattern.test(key) || target === undefined) {
    return undefined;
  }
  const component = target.match(componentReferencePattern);
  if (component !== null) {
    return { id: component[1] ?? "", kind: "component", project: key };
  }
  const document = target.match(projectArtifactReferencePattern);
  const itemID = document?.[4] === undefined ? undefined : decodedSegment(document[4]);
  if (document === null || (document[3] !== undefined && itemID === undefined)) {
    return undefined;
  }
  return projectDocumentRoute(
    key,
    document[1] ?? "",
    document[2],
    document[3] === undefined || itemID === undefined
      ? undefined
      : { id: itemID, kind: document[3] === "ask" ? "ask" : "comment" }
  );
}

export function parseIssuePath(pathname: string, search = ""): IssueRoute | undefined {
  const match = pathname.match(issuePathPattern);
  if (match === null) {
    return undefined;
  }
  const key = match[1];
  const target = match[2];
  if (key === undefined) {
    return undefined;
  }
  if (target === undefined) {
    return { key, kind: "issue" };
  }
  if (target === "spec") {
    return { key, kind: "spec" };
  }
  if (target === "documents") {
    return { key, kind: "issue-documents" };
  }
  const plain = plainIssueTab(target);
  if (plain !== undefined) {
    return { key, kind: plain };
  }
  if (target === "conversation") {
    return { key, kind: "conversation" };
  }
  if (target === "decisions") {
    return { key, kind: "decisions" };
  }
  // A handoff's page address. It opens that handoff's entry in the history on the new page and
  // its card on today's Conversation tab, and names nothing in text (`pageRoutes`), as the
  // server's `text` reads no handoff. Its id is any one decoded segment, as an ask's, a comment's
  // and a message's address takes: an id that is no handoff of the issue opens the issue's page
  // too, whose history says that no such handoff exists. A segment that does not decode, decodes
  // empty or holds a control character (`decodedSegment`) gives no route, and the page drawn
  // there is the not-found page. The id is lower-cased, as the server writes a handoff's id, so a
  // UUID in upper case names its handoff. The id is `handoffId`, not `id`, so no reader of an
  // item's route takes it in.
  const handoff = target.match(/^handoffs\/([^/?#\s]+)$/);
  if (handoff !== null) {
    const handoffId = decodedSegment(handoff[1] ?? "")?.toLowerCase();
    return handoffId === undefined ? undefined : { handoffId, key, kind: "handoff" };
  }
  // Dashboard's tab is a page of the web alone, out of `PLAIN_ISSUE_TABS`: its path opens the tab,
  // and no reader of text reads `dispatch://<KEY>/dashboard` or this path as a reference
  // (`pageRoutes`), as the server's `text` reads neither.
  if (target === "dashboard") {
    return { key, kind: "dashboard" };
  }
  // Threads' list and each record of it are pages of the new issue page alone
  // (dispatch://INFRA-5704/spec#b-r-addresses), out of `PLAIN_ISSUE_TABS` as Dashboard's tab is:
  // no reader of text reads `dispatch://<KEY>/threads` or these paths as a reference
  // (`pageRoutes`). `record` is the id the address writes, which the view reads; it is no `id`,
  // so no reader of an ask's, a comment's or a message's route takes this route for one.
  if (target === "threads") {
    return { key, kind: "threads" };
  }
  const thread = target.match(/^threads\/([^/?#\s]+)$/);
  if (thread !== null) {
    const record = decodedSegment(thread[1] ?? "");
    return record === undefined ? undefined : { key, kind: "threads", record };
  }
  const artifact = target.match(issueDocumentPathPattern);
  if (artifact !== null) {
    return artifactRoute(key, artifact[1] ?? "", new URLSearchParams(search).get("v"));
  }
  const item = target.match(/^(asks|comments|messages)\/([^/?#\s]+)$/);
  const id = item?.[2] === undefined ? undefined : decodedSegment(item[2]);
  if (item === null || id === undefined) {
    return undefined;
  }
  return {
    id,
    key,
    kind: item[1] === "asks" ? "ask" : item[1] === "comments" ? "comment" : "message",
  };
}

/**
 * Whether the shell takes `pathname` for an address it does not know, as `main` does: an address
 * of the new issue page alone - Threads' list and each record of it (R12), with any query - for
 * a reader who draws today's page (`newPage` false, the default). `parseIssuePath` answers these
 * addresses for every reader, and today's page draws its not-found page at them
 * (`features/issue/IssuePage.tsx`), so each reader of the shell outside the new page asks this
 * before it reads the address as an issue's or a project's. With the new page off the shell then
 * draws no margin there, adds no issue to Recents, scopes the search bar and a new issue to no
 * issue or project, and names no issue as the page or in the sidebar
 * (dispatch://INFRA-5704/spec#b-r-today-unchanged). This is the one list of the new page's own
 * addresses: another of them joins it here.
 */
export function unknownToShell(pathname: string, newPage = false): boolean {
  return !newPage && parseIssuePath(pathname)?.kind === "threads";
}

export function parseProjectPath(pathname: string, search = ""): ProjectRoute | undefined {
  const match = pathname.match(projectPathPattern);
  if (match === null) {
    return undefined;
  }
  const project = match[1];
  const target = match[2];
  if (project === undefined) {
    return undefined;
  }
  if (target === undefined) {
    return { kind: "project", project };
  }
  if (target === "architecture") {
    return { kind: "architecture", project };
  }
  if (target === "issues") {
    return { kind: "issues", project };
  }
  if (target === "documents") {
    return { kind: "documents", project };
  }
  const document = target.match(/^documents\/([^/?#\s]+)$/);
  if (document === null) {
    return undefined;
  }
  const item = itemFromSearch(search);
  if (item === null) {
    return undefined;
  }
  return projectDocumentRoute(
    project,
    document[1] ?? "",
    new URLSearchParams(search).get("version"),
    item
  );
}

/** The route of an agent's artifact page, `/agents/<session id>/artifacts/<slug>[?v=N]`; its
 *  segments are percent-decoded, and the session id then holds to the reference's rule. */
export function parseAgentArtifactPath(
  pathname: string,
  search = ""
): AgentArtifactRoute | undefined {
  const match = pathname.match(agentArtifactPathPattern);
  const session = match?.[1] === undefined ? undefined : decodedSegment(match[1]);
  if (match === null || session === undefined) {
    return undefined;
  }
  return agentArtifactRoute(session, match[2] ?? "", new URLSearchParams(search).get("v"));
}

/** The page of one machine's tmux layout (`features/machines/MachinePage.tsx`). The machine name
 *  is percent-encoded as a session id is, because it holds dots and may be a whole domain name.
 *  The builder lives here, with every other path the app builds, so a page links to a machine
 *  without importing `features/machines`. */
export function buildMachinePath(host: string): string {
  return `/machines/${encodeURIComponent(host)}`;
}

/** The `?component=` the Architecture pane holds its selected component in, the page a
 *  `dispatch://<PROJECT>/component/<id>` reference opens (`buildReferencePath`), named once
 *  here so the pane reading it (`features/architecture/ArchitecturePage.tsx`) and the link
 *  building it cannot drift apart. */
export const ARCHITECTURE_COMPONENT_PARAM = "component";

/** The machine `/machines/<machine>` names, its segment percent-decoded as every other segment
 *  is (`decodedSegment`); `undefined` for any other path and for a segment naming nothing. */
export function parseMachinePath(pathname: string): string | undefined {
  const match = pathname.match(machinePathPattern);
  return match === null ? undefined : decodedSegment(match[1] ?? "");
}

/** The project a route is about: a project path's own key, or an issue path's key without its
 *  number (`issueProject`, the one key-to-project rule); `undefined` elsewhere. */
export function routeProjectOf(pathname: string): string | undefined {
  const issueKey = parseIssuePath(pathname)?.key;
  return (
    parseProjectPath(pathname)?.project ??
    (issueKey === undefined ? undefined : issueProject(issueKey))
  );
}

/** The reference a `dispatch://` URL or a dashboard path of any origin of this Dispatch
 * (`dispatchOrigins`) names as text cites it, as the server's `text.Extract` reads it: a
 * composer's text, and a URL an author left as text in a rendered body
 * (`collectReferenceAnchors`); undefined for an external link or a dashboard path that is not an
 * issue/document reference (`pageRoutes`). A `#b-<block id>` fragment names the page's block
 * while text cites it (`pageInBound`), else the page; a reference past the bounds names nothing
 * (`parseDispatchReference`). Each call is counted with the length of `href`
 * (`countReferenceRead`), which its steps read a fixed number of times over. */
export function referenceRouteFromHref(
  href: string,
  appOrigins: readonly string[] = dispatchOrigins()
): DispatchReferenceRoute | undefined {
  countReferenceRead("referenceRouteFromHref", href.length);
  if (href.startsWith("dispatch://")) {
    return parseDispatchReference(href);
  }
  const routes = pageRoutes(href, appOrigins);
  return routes === undefined ? undefined : pageInBound(routes.page, routes.block);
}

/** The reference a link names as the server reads a request - a search hit's `href`, the target of
 * a link an author wrote, a `dispatch://` node reference - whatever the length of its names: the
 * bounds text is held to decide only what text cites (`referenceRouteFromHref`). */
export function nodeRouteFromHref(
  href: string,
  appOrigins: readonly string[] = dispatchOrigins()
): DispatchReferenceRoute | undefined {
  if (href.startsWith("dispatch://")) {
    return parseNodeReference(href);
  }
  const routes = pageRoutes(href, appOrigins);
  return routes?.block ?? routes?.page;
}

/** What a dashboard path of any of `appOrigins` names, as the server's `text` reads the page:
 * `page`, and `block`, the block of it its `#b-<block id>` fragment names, of any length. A path
 * that names no origin is read against the first of `appOrigins`, the page's own. A path holding a
 * control character, naming a slug Dispatch never gives a document, or that is no issue/document
 * reference names nothing. A document page carrying `?comment=`/`?ask=` names that item whatever
 * its fragment, at any version of the document: the dashboard writes a document block's fragment
 * beside it, never a block of the item. A version of the spec (`?v=N`) is the spec's artifact at
 * N, as `dispatch read` reads the page. The fragment names a block of a live document, or of the
 * issue ask, comment or message its own page shows; no block of a document's version page, whose
 * stored text holds no block ids (`withBlock`). A raw `@` in a fragment is no pin, since pins are
 * written only in `dispatch://` references; any other fragment leaves the page. */
function pageRoutes(
  href: string,
  appOrigins: readonly string[]
): { page: DispatchReferenceRoute; block: DispatchReferenceRoute | undefined } | undefined {
  if (hasControlCharacter(href)) {
    return undefined;
  }
  let url: URL;
  try {
    url = new URL(href, appOrigins[0]);
  } catch {
    return undefined;
  }
  if (!appOrigins.includes(url.origin)) {
    return undefined;
  }
  const route =
    parseIssuePath(url.pathname, url.search) ??
    parseProjectPath(url.pathname, url.search) ??
    parseAgentArtifactPath(url.pathname, url.search);
  if (route === undefined || (isProjectRoute(route) && route.kind !== "document")) {
    return undefined;
  }
  // An issue's Documents address is a list, no node: as before the route read it, no page.
  if (route.kind === "issue-documents") {
    return undefined;
  }
  // A handoff's page names nothing in text, as the server's `text` reads it (`parseIssuePath`).
  if (route.kind === "handoff") {
    return undefined;
  }
  // Dashboard's path names nothing in text, as the server's `text` reads it (`parseIssuePath`).
  if (route.kind === "dashboard") {
    return undefined;
  }
  // Nor does Threads' list or a record's page.
  if (route.kind === "threads") {
    return undefined;
  }
  // The Decisions tab is a view of the issue's decisions.md, so its page names that document,
  // whatever its fragment, as the server's `text` and the agent client read the page.
  if (route.kind === "decisions") {
    return {
      block: undefined,
      page: { key: route.key, kind: "artifact", slug: DECISIONS_DOCUMENT_SLUG },
    };
  }
  if ("slug" in route && !artifactSlugOnlyPattern.test(route.slug)) {
    return undefined;
  }
  // A document page carrying `?comment=`/`?ask=` names that item whatever its fragment, on an
  // issue's document as `parseProjectPath` already reads a project document's. Without it a
  // search hit's hover card previewed the document instead of the comment the reader is about to
  // open.
  if (route.kind === "document" && route.item !== undefined) {
    return { block: undefined, page: route };
  }
  if (!isProjectRoute(route) && (route.kind === "spec" || route.kind === "artifact")) {
    const item = itemFromSearch(url.search);
    const version = url.searchParams.get("v") ?? "";
    if (item === null) {
      return undefined;
    }
    if (item !== undefined) {
      return { block: undefined, page: { id: item.id, key: route.key, kind: item.kind } };
    }
    if (route.kind === "spec" && version !== "") {
      // `parseIssuePath` leaves the version to the spec's own page; a malformed one is the spec.
      return { block: undefined, page: artifactRoute(route.key, "spec", version) ?? route };
    }
  }
  const id = url.hash.startsWith("#b-") ? decodeBlockId(url.hash.slice(3)) : undefined;
  return { block: id === undefined ? undefined : withBlock(route, id), page: route };
}

export function buildDispatchReference(route: DispatchReferenceRoute): string {
  switch (route.kind) {
    case "agent-artifact":
      return `dispatch://agent/${route.session}/artifact/${encodeURIComponent(route.slug)}${
        route.version === undefined ? "" : `@v${route.version}`
      }`;
    // A party is written as it is read, its name needing no encoding: a session id carries none
    // of the characters a reference ends at, a role token is `[a-z0-9-]` and a login is a
    // lowercased email.
    case "agent-session":
      return `dispatch://agent/${route.session}`;
    case "role":
      return `dispatch://role/${route.role}`;
    case "person":
      return `dispatch://person/${route.login}`;
    case "component":
      return `dispatch://${route.project}/component/${route.id}`;
  }
  const target = "block" in route ? route.block : undefined;
  const block =
    target === undefined
      ? ""
      : `${blockFragment(target.id)}${target.pin === undefined ? "" : `@v${target.pin}`}`;
  if ("project" in route) {
    return `dispatch://${route.project}/artifact/${encodeURIComponent(route.slug)}${
      route.version === undefined ? "" : `@v${route.version}`
    }${route.item === undefined ? "" : `/${route.item.kind}/${encodeURIComponent(route.item.id)}`}${block}`;
  }
  const issue = `dispatch://${route.key}`;
  if (route.kind === "issue") {
    return issue;
  }
  if (route.kind === "spec") {
    return `${issue}/spec${block}`;
  }
  // An issue's tabs are the issue: the grammar lets only `spec`, `artifact/…`, `ask/…`,
  // `comment/…` and `message/…` follow an issue key, so the eight forms this once wrote -
  // verification, plan, steps, activity, children, artifacts, collaborators and the
  // conversation's `log` - were references the server refused to read.
  if (isPlainIssueRoute(route) || route.kind === "conversation") {
    return issue;
  }
  // A handoff's page is the issue, as every tab is, though no reference names the handoff.
  if (route.kind === "handoff") {
    return issue;
  }
  // Dashboard's tab is the issue, as every other tab is, though no reference names the tab.
  if (route.kind === "dashboard") {
    return issue;
  }
  // Threads' pages are the issue too, and no reference names them.
  if (route.kind === "threads") {
    return issue;
  }
  if (route.kind === "decisions") {
    return `${issue}/artifact/${DECISIONS_DOCUMENT_SLUG}`;
  }
  // An issue's Documents is the new page's list of what today's Artifacts tab lists, so it is
  // the issue, as that tab and every other tab is.
  if (route.kind === "issue-documents") {
    return issue;
  }
  if (route.kind === "artifact") {
    return `${issue}/artifact/${encodeURIComponent(route.slug)}${
      route.version === undefined ? "" : `@v${route.version}`
    }${block}`;
  }
  return `${issue}/${route.kind}/${encodeURIComponent(route.id)}${block}`;
}

/** Whether `artifact` belongs to an agent's conversation (its `session_id` is set, its
 *  `issue_key` null and its `project` empty), so its page and reference sit under that agent's
 *  session rather than an issue or a project. */
export function isAgentArtifact<T extends Pick<Artifact, "session_id">>(
  artifact: T
): artifact is T & { readonly session_id: string } {
  return artifact.session_id !== undefined && artifact.session_id !== null;
}

/** The session id a `session:<id>` delivery address names, or undefined for any other address
 *  (a `role:` address). */
export function sessionOfAddress(address: string): string | undefined {
  return address.startsWith("session:") ? address.slice("session:".length) : undefined;
}

/** The party a delivery address names, written out kind by kind: `session:<id>` an agent's
 *  session and `role:<token>` a role, as the server's `model.ParseRoute` reads them
 *  (`internal/dispatch/model/model.go`), the grammar it holds every mention target to
 *  (`api.checkMentionRoute`). Undefined for an address of any other form, which no route
 *  reaches. A body can name a party outside this grammar - an agent reference takes the wider
 *  `SESSION_ID_PATTERN` - and such a party is reached by nothing, so the composer says so
 *  rather than listing it as one who is told (`party-references.ts`). A kind added to this
 *  grammar is named here or it is no party, rather than falling to whichever arm is last. */
export function partyOfAddress(address: string): PartyRoute | undefined {
  const session = sessionOfAddress(address);
  if (session !== undefined) {
    return sessionRouteIDPattern.test(session) ? { kind: "agent-session", session } : undefined;
  }
  if (address.startsWith("role:")) {
    const role = address.slice("role:".length);
    return roleTokenOnlyPattern.test(role) ? { kind: "role", role } : undefined;
  }
  return undefined;
}

/** The delivery address a party is reached at, or undefined for one no address reaches: a
 *  person, who reads the record and is never a delivering party (R5), and an agent whose
 *  session id is outside the grammar above. */
export function deliveryAddressOf(route: PartyRoute): string | undefined {
  switch (route.kind) {
    case "agent-session":
      return sessionRouteIDPattern.test(route.session) ? `session:${route.session}` : undefined;
    case "role":
      return roleTokenOnlyPattern.test(route.role) ? `role:${route.role}` : undefined;
    case "person":
      return undefined;
  }
}

/** The route a document is referenced and linked by: an issue's primary document is its `spec`,
 *  any other issue artifact is `artifact/<slug>`, a project document sits under its project, and
 *  an artifact of an agent's conversation under that agent's session. `version` pins a historical
 *  version (`@vN`), a form the bare `spec` route cannot carry, so a versioned primary document is
 *  referenced as `artifact/<slug>@vN`. */
export function documentRoute(
  artifact: Pick<Artifact, "issue_key" | "kind" | "primary" | "project" | "session_id" | "slug">,
  version?: number
): PagedReferenceRoute {
  if (isAgentArtifact(artifact)) {
    return version === undefined
      ? { kind: "agent-artifact", session: artifact.session_id, slug: artifact.slug }
      : { kind: "agent-artifact", session: artifact.session_id, slug: artifact.slug, version };
  }
  if (artifact.issue_key === null) {
    return version === undefined
      ? { kind: "document", project: artifact.project, slug: artifact.slug }
      : { kind: "document", project: artifact.project, slug: artifact.slug, version };
  }
  if (version === undefined && artifact.primary && artifact.kind === "doc") {
    return { key: artifact.issue_key, kind: "spec" };
  }
  return version === undefined
    ? { key: artifact.issue_key, kind: "artifact", slug: artifact.slug }
    : { key: artifact.issue_key, kind: "artifact", slug: artifact.slug, version };
}

/** The artifact a reference names: its owner, its slug, and the version it pins when it pins
 *  one. */
export interface ReferencedArtifact {
  readonly owner: ArtifactOwner;
  readonly slug: string;
  readonly version: number | undefined;
}

/** The artifact a reference names, as its owner, its slug and the version it pins: an issue's
 *  artifact, a project document (not an ask, a comment or a block of one), or an agent
 *  conversation's artifact. Undefined for a reference to anything else. */
export function referencedArtifact(route: DispatchReferenceRoute): ReferencedArtifact | undefined {
  if ("block" in route && route.block !== undefined) {
    return undefined;
  }
  switch (route.kind) {
    case "artifact":
      return { owner: { issue: route.key }, slug: route.slug, version: route.version };
    case "document":
      return route.item === undefined
        ? { owner: { project: route.project }, slug: route.slug, version: route.version }
        : undefined;
    case "agent-artifact":
      return { owner: { session: route.session }, slug: route.slug, version: route.version };
    default:
      return undefined;
  }
}

/** The title a link gives the issue or the whole document `route` names, from what the reads
 *  hold of them (R8, `reference-target.ts`'s `useReferenceTarget`): a document by its own name,
 *  which is its file name, and an issue and its spec by the issue's title. A reference that
 *  names a document is titled by that document alone: one its issue does not hold has no title,
 *  never its issue's, which would name a node the reference does not name. The issue page
 *  publishes a whole document's name by this rule (`issue-page/tree-drafts.ts`'s
 *  `treeContext`), so a line its batched read feeds names the document as a link to it does. */
export function issueOrDocumentTitle(
  route: DispatchReferenceRoute | undefined,
  issue: { readonly title: string } | undefined,
  document: { readonly name: string } | undefined
): string | undefined {
  return route !== undefined && referencedArtifact(route) !== undefined
    ? document?.name
    : issue?.title;
}

/** What a picture whose source is a Dispatch reference names: the source as written, the route it
 *  parses to, the artifact that route names (`referencedArtifact`, undefined for an ask, a comment
 *  or an issue) and the caption to draw it with. */
export interface PictureReference {
  readonly caption: string;
  readonly named: ReferencedArtifact | undefined;
  readonly route: DispatchReferenceRoute;
  readonly source: string;
}

/** The one reading of an `image` node's attributes as a Dispatch picture, shared by the engine's
 *  `pictureSerializer` (`markdown-engine.ts`) and the editors' `pictureView`
 *  (`doc/picture-view.ts`) so a picture in a comment and the same picture in a spec are read by
 *  one rule. The source is `src` as a string (`""` when absent); it is a reference only when it
 *  starts with `dispatch://` and the grammar reads it, else undefined and the picture is whatever
 *  the caller draws for any other address. An author names the picture's node explicitly, and
 *  drawing it is a read, so the source is read as a node's reference (`parseNodeReference`),
 *  whatever the length of its name. The caption is the trimmed `alt`, or the slug of the
 *  artifact the reference names when the `alt` is blank (`""` when it names no artifact). */
export function pictureReference(attrs: {
  readonly alt?: unknown;
  readonly src?: unknown;
}): PictureReference | undefined {
  const source = String(attrs.src ?? "");
  const route = source.startsWith("dispatch://") ? parseNodeReference(source) : undefined;
  if (route === undefined) {
    return undefined;
  }
  const named = referencedArtifact(route);
  const alt = String(attrs.alt ?? "").trim();
  return { caption: alt === "" ? (named?.slug ?? "") : alt, named, route, source };
}

/** The route an ask or comment is referenced by: under its issue when it has one, else under the
 *  project document that owns it. Only Inbox rows carry `document`, so a caller showing a
 *  project document's items names that document; without either there is no reference. */
export function itemRoute(
  kind: "ask" | "comment",
  item: { id: string; issue_key: string | null },
  document: { project: string; slug: string } | undefined
): PagedReferenceRoute | undefined {
  if (item.issue_key !== null) {
    return { id: item.id, key: item.issue_key, kind };
  }
  if (document === undefined) {
    return undefined;
  }
  return {
    item: { id: item.id, kind },
    kind: "document",
    project: document.project,
    slug: document.slug,
  };
}

/** The path that opens `artifact` with `item` in view: the document's own route naming the item,
 *  the shape every in-app thread link already uses. A typed ask block is named by its block
 *  fragment, which is how a decision block is focused, rather than by the ask's id. */
export function documentItemPath(
  artifact: Pick<Artifact, "issue_key" | "kind" | "primary" | "project" | "session_id" | "slug">,
  item: DocumentItem & { blockID?: string }
): string {
  const route = documentRoute(artifact);
  if (item.blockID !== undefined) {
    return `${buildReferencePath(route)}${blockFragment(item.blockID)}`;
  }
  return addressPath(buildReferencePath(route), new URLSearchParams({ [item.kind]: item.id }));
}

/** The path to an ask or comment on an issue artifact at the version it was anchored to. */
export function issueArtifactItemPath(
  key: string,
  slug: string,
  version: number,
  item: DocumentItem
): string {
  const path = buildIssuePath({ key, kind: "artifact", slug });
  return addressPath(path, new URLSearchParams({ v: String(version), [item.kind]: item.id }));
}

/** A reference's compact plain-text form: what its link shows until the target's title
 * resolves (or if it never does, e.g. a deleted ask), and what a plain-text headline
 * (`useMarkdownHeadline`) writes in its place. Mirrors `buildDispatchReference`'s shape without
 * the `dispatch://` scheme, so it reads like a second, shorter reference. */
export function shortForm(route: DispatchReferenceRoute): string {
  switch (route.kind) {
    case "agent-artifact":
      return `agent/${shortSessionId(route.session)}/${route.slug}`;
    case "agent-session":
      return `agent/${shortSessionId(route.session)}`;
    case "role":
      return `role/${route.role}`;
    case "person":
      return `person/${route.login}`;
    case "component":
      return `${route.project}/component/${route.id}`;
  }
  const target = "block" in route ? route.block : undefined;
  const block =
    target === undefined ? "" : ` block${target.pin === undefined ? "" : ` v${target.pin}`}`;
  if (isProjectRoute(route)) {
    const base = `${route.project}/${route.slug}`;
    return route.item === undefined ? `${base}${block}` : `${base} ${route.item.kind}${block}`;
  }
  if (isPlainIssueRoute(route)) {
    return `${route.key} ${route.kind}`;
  }
  switch (route.kind) {
    case "issue":
      return route.key;
    case "spec":
      return `${route.key} spec${block}`;
    case "conversation":
      return `${route.key} log`;
    case "handoff":
      return `${route.key} handoff`;
    case "decisions":
      return `${route.key} decisions`;
    case "dashboard":
      return `${route.key} dashboard`;
    case "threads":
      return `${route.key} threads`;
    case "artifact":
      return `${route.key} ${route.slug}${block}`;
    case "ask":
      return `${route.key} ask${block}`;
    case "comment":
      return `${route.key} comment${block}`;
    case "message":
      return `${route.key} message${block}`;
    case "issue-documents":
      return `${route.key} artifacts`;
  }
}

/**
 * The `href` a reference's path becomes inside this dashboard, or `undefined` for a path that
 * is no link of this dashboard's. It is the one thing written into an `href` built from a
 * reference a person typed (`RefLink`'s two writers, `features/doc/picture-view`).
 *
 * A path qualifies on three conditions, because any one alone lets a link off the site: it
 * begins with exactly one slash, so `//evil.example/x`, `javascript:` and `data:` are out; it
 * still names the site it is resolved against once the URL parser has read it, so
 * `/\evil.example/x`, which a leading-slash check passes and every browser sends to
 * evil.example, is out too; and what the parser read still begins with exactly one slash,
 * since reading the dot segments out of `/.//evil.example/x`, `/a/..//evil.example` or
 * `/%2e//evil.example` puts back the two the first condition refused.
 *
 * What it answers is built from the parsed URL's own parts rather than handed back as it came,
 * so the string written into the attribute carries no scheme and no host whatever the path
 * held: there is no spelling of the input that becomes one.
 *
 * The answer does not depend on which site serves the dashboard: a path that stays on one
 * origin stays on every origin, and an absolute URL, this dashboard's own included, is already
 * out by the leading slash. So the parser is given a base of its own rather than
 * `window.location.origin`, which is `null` at an opaque origin and no base at all.
 *
 * Every path `buildReferencePath` writes qualifies today, each segment encoded or matched
 * against a key pattern. It is the gate all the same, at each sink rather than at the builder,
 * so no later arm of that switch, and no other route a reference resolves to, can reach an
 * `href` without passing here.
 */
export function appHref(path: string): string | undefined {
  if (!path.startsWith("/") || path.startsWith("//")) {
    return undefined;
  }
  let url: URL;
  try {
    url = new URL(path, SAME_SITE_PROBE_ORIGIN);
  } catch {
    return undefined;
  }
  if (url.origin !== SAME_SITE_PROBE_ORIGIN) {
    return undefined;
  }
  const href = `${url.pathname}${url.search}${url.hash}`;
  // Reading the dot segments out puts back the `//` the check above refused: `/.//evil.com/x`
  // parses to the path `//evil.com/x`, which a browser resolving this attribute sends to
  // evil.com. The answer is held to the same two slashes the input was.
  return href.startsWith("//") ? undefined : href;
}

/** The base `appHref` reads a path against: a syntactically valid origin that is no real site,
 *  so a path that escapes it escapes any origin and nothing is ever fetched from it. */
const SAME_SITE_PROBE_ORIGIN = "https://same-site.invalid";

/** The `href` a reference opens inside this dashboard, or `undefined` for one that opens no
 *  page of it: the path the reference builds (`buildReferencePath`), through the gate above.
 *  The composition every sink of a typed reference makes - `RefLink`'s two writers,
 *  `features/doc/picture-view` and the two hooks of `reference-target.ts` - named once here,
 *  beside the gate it is made of. `specSlug` is `buildReferencePath`'s, the slug a pinned block
 *  of an issue's spec opens its version under, which only the issue's summary names. */
export function referenceHref(
  route: DispatchReferenceRoute,
  specSlug?: string
): string | undefined {
  // A person has no page, so there is no path to gate: the sink draws the words instead.
  return route.kind === "person" ? undefined : appHref(buildReferencePath(route, specSlug));
}

/** The SPA path a reference navigates to, whichever side of the issue/project split it is on. A
 *  block opens its document, issue comment or message at the block (`#b-`); a pinned block of a
 *  document opens the version of its document it pins, since a version's stored text holds no
 *  block ids to land on, the pin's digits written as the reference holds them, and a pinned block
 *  of a comment opens the live comment at the block, a comment's revisions having no page of
 *  their own. A block of a project document's comment opens the comment (`?comment=<id>`) with no
 *  fragment: that page's `#b-` names a block of the document. An issue's spec keeps its versions
 *  under its own slug, which a spec route does not carry: `specSlug` names it once the issue's
 *  summary is read (`useReferenceHref`), and until then a pinned block of the spec opens the live
 *  spec at the block. A person is no caller of this: nothing shows one, so a person's reference
 *  opens no page, and leaving that kind out (`PagedReferenceRoute`) is what makes each sink
 *  that can hold one say for itself what it draws instead (R5). */
export function buildReferencePath(route: PagedReferenceRoute, specSlug?: string): string {
  switch (route.kind) {
    case "agent-artifact": {
      const artifact = `/agents/${encodeURIComponent(route.session)}/artifacts/${encodeURIComponent(route.slug)}`;
      return route.version === undefined
        ? artifact
        : addressPath(artifact, new URLSearchParams({ v: String(route.version) }));
    }
    case "agent-session":
      return `/agents/${encodeURIComponent(route.session)}/live`;
    case "role":
      // The Agents page narrowed to the role, written by that page's own address grammar
      // (`agentsAddress`), so the link is the address its role picker writes. A role token is
      // `[a-z0-9-]+` (`roleTokenOnlyPattern`), which that grammar carries whole at any length:
      // a token the reference grammar reads never reaches the plain page, which is here only
      // because `agentsAddress` answers `null` for a list it cannot carry.
      return agentsAddress({ roles: [route.role] }) ?? "/agents";
    case "component": {
      const architecture = buildProjectPath({ kind: "architecture", project: route.project });
      return addressPath(
        architecture,
        new URLSearchParams({ [ARCHITECTURE_COMPONENT_PARAM]: route.id })
      );
    }
  }
  const path = isProjectRoute(route) ? buildProjectPath(route) : buildIssuePath(route);
  const target = "block" in route ? route.block : undefined;
  if (target === undefined || (route.kind === "document" && route.item !== undefined)) {
    return path;
  }
  const live = `${path}${blockFragment(target.id)}`;
  if (target.pin === undefined || itemOfBlock(route) !== undefined) {
    return live;
  }
  if (route.kind === "document") {
    const document = buildProjectPath({
      kind: "document",
      project: route.project,
      slug: route.slug,
    });
    return addressPath(document, new URLSearchParams({ version: target.pin }));
  }
  const slug = route.kind === "artifact" ? route.slug : specSlug;
  return slug === undefined
    ? live
    : addressPath(
        buildIssuePath({ key: route.key, kind: "artifact", slug }),
        new URLSearchParams({ v: target.pin })
      );
}

export function buildIssuePath(route: IssueRoute): string {
  // Encoded although an issue key is `[A-Z][A-Z0-9]{1,9}-<digits>` and so already a path
  // segment: a key that reached this builder out of a reference a person typed has been read
  // by a pattern, never trusted, and encoding says so where the path is built rather than at
  // each of the places one is written into an `href`.
  const issue = `/issues/${encodeURIComponent(route.key)}`;
  if (route.kind === "issue") {
    return issue;
  }
  if (route.kind === "spec") {
    return `${issue}/spec`;
  }
  if (isPlainIssueRoute(route)) {
    return `${issue}/${route.kind}`;
  }
  if (route.kind === "conversation") {
    return `${issue}/conversation`;
  }
  if (route.kind === "handoff") {
    return `${issue}/handoffs/${encodeURIComponent(route.handoffId)}`;
  }
  if (route.kind === "decisions") {
    return `${issue}/decisions`;
  }
  if (route.kind === "issue-documents") {
    return `${issue}/documents`;
  }
  if (route.kind === "dashboard") {
    return `${issue}/dashboard`;
  }
  if (route.kind === "threads") {
    return route.record === undefined
      ? `${issue}/threads`
      : `${issue}/threads/${encodeURIComponent(route.record)}`;
  }
  if (route.kind === "artifact") {
    const artifact = `${issue}/artifacts/${encodeURIComponent(route.slug)}`;
    return route.version === undefined
      ? artifact
      : addressPath(artifact, new URLSearchParams({ v: String(route.version) }));
  }
  const segment =
    route.kind === "ask" ? "asks" : route.kind === "comment" ? "comments" : "messages";
  return `${issue}/${segment}/${encodeURIComponent(route.id)}`;
}

export function buildProjectPath(route: ProjectRoute): string {
  // Encoded for the reason `buildIssuePath` gives: a project key is `[A-Z][A-Z0-9]{1,9}`, so
  // this is identity for every key the server makes, and the path carries no caller's
  // characters whatever reached it.
  const project = `/projects/${encodeURIComponent(route.project)}`;
  if (route.kind === "project") {
    return project;
  }
  if (route.kind === "architecture" || route.kind === "issues" || route.kind === "documents") {
    return `${project}/${route.kind}`;
  }
  const document = `${project}/documents/${encodeURIComponent(route.slug)}`;
  const query = new URLSearchParams();
  if (route.version !== undefined) {
    query.set("version", String(route.version));
  }
  if (route.item !== undefined) {
    query.set(route.item.kind, route.item.id);
  }
  return addressPath(document, query);
}

/**
 * The page's `?assignee=` deliberately spells its default the opposite way round from the
 * server's own `?assignee=` on `GET /api/v1/inbox`
 * (`packages/envoy/internal/dispatch/api/inbox.go`), where an absent parameter means everybody:
 * here absent means the reader alone and `assignee=everyone` means everybody, so the same name
 * now means different things on the two sides and neither reads the other's URL.
 *
 * Every other field is absent while it holds its default, so the Inbox as it opens is `/` and a
 * link says only what the reader changed. A value this build does not know - an older link, a
 * typo - is dropped rather than refused: the list is a client-side split of what the two reads
 * answered, so an unknown word would match no row anyway.
 */
export function parseInboxSearch(search: string): InboxRoute {
  const params = new URLSearchParams(search);
  const agent = params.get("agent");
  const route: InboxRoute = {};
  if (agent !== null && agent !== "") {
    route.agent = agent;
  }
  const item = params.get("item")?.trim() ?? "";
  if (item !== "") {
    route.item = item;
  }
  if (params.get("section") === "needs-you") {
    route.section = "needs-you";
  }
  // Neither trimmed nor cut: a reader mid-word has a trailing space that is part of what they
  // typed, and the box rewrites no address a link arrived with.
  const q = params.get("q");
  if (q !== null && q !== "") {
    route.q = q;
  }
  // Nothing refuses an email the page has never heard of: the filter is a client-side split of
  // one inbox response, so an unlisted or misspelled person simply matches no row.
  const assignees: string[] = [];
  let everyone = false;
  for (const raw of params.getAll("assignee")) {
    const value = raw.trim().toLowerCase();
    if (value === "") continue;
    if (value === EVERYONE_FILTER_VALUE) {
      everyone = true;
      continue;
    }
    if (!assignees.includes(value)) assignees.push(value);
  }
  if (assignees.length > 0 || everyone) {
    route.assignees = assignees;
  }
  if (params.get("show") === "dismissed") {
    route.show = "dismissed";
  }
  const sort = params.get("sort");
  if (sort !== null && sort !== "newest" && (INBOX_SORTS as readonly string[]).includes(sort)) {
    route.sort = sort as InboxSort;
  }
  const group = params.get("group");
  if (
    group !== null &&
    group !== "priority" &&
    (INBOX_GROUP_BYS as readonly string[]).includes(group)
  ) {
    route.group = group as InboxGroupBy;
  }
  const filters: Partial<Record<InboxFilterField, readonly string[]>> = {};
  for (const field of INBOX_FILTER_FIELDS) {
    const vocabulary = INBOX_FILTER_VOCABULARY[field];
    const chosen: string[] = [];
    for (const raw of params.getAll(field)) {
      for (const part of raw.split(",")) {
        const value = part.trim();
        if (value === "" || chosen.includes(value)) continue;
        if (vocabulary !== undefined && !vocabulary.includes(value)) continue;
        chosen.push(value);
      }
    }
    if (chosen.length > 0) filters[field] = chosen;
  }
  if (Object.keys(filters).length > 0) {
    route.filters = filters;
  }
  return route;
}

export function buildInboxPath(route: InboxRoute = {}): string {
  const query = new URLSearchParams();
  if (route.agent !== undefined) {
    query.set("agent", route.agent);
  }
  if (route.item !== undefined) {
    query.set("item", route.item);
  }
  if (route.section !== undefined) {
    query.set("section", route.section);
  }
  if (route.q !== undefined) {
    query.set("q", route.q);
  }
  if (route.assignees !== undefined) {
    if (route.assignees.length === 0) {
      query.append("assignee", EVERYONE_FILTER_VALUE);
    }
    for (const assignee of route.assignees) {
      query.append("assignee", assignee);
    }
  }
  if (route.show !== undefined) {
    query.set("show", route.show);
  }
  if (route.sort !== undefined && route.sort !== "newest") {
    query.set("sort", route.sort);
  }
  if (route.group !== undefined && route.group !== "priority") {
    query.set("group", route.group);
  }
  for (const field of INBOX_FILTER_FIELDS) {
    const chosen = route.filters?.[field];
    if (chosen !== undefined && chosen.length > 0) query.set(field, chosen.join(","));
  }
  return addressPath("/", query);
}

/**
 * Whether this route has a margin at all: an issue, or a standalone project document. Nothing
 * else does, so the shell reserves no gutter for one and `features/margin/Margin.tsx` renders
 * nothing there. One helper because two answers that disagree leave an 80 px gutter beside a
 * column that is not there. It answers from the route rather than from the resolved margin
 * owner, whose document form only appears once the artifact query lands.
 */
export function routeHasMargin(pathname: string, search = ""): boolean {
  // An address of the new issue page alone has no margin column: today's page draws its
  // not-found page there, and the new page's margin is Details, a drawer its frame draws
  // whatever this answers (`Margin.tsx`).
  if (unknownToShell(pathname)) return false;
  return (
    parseIssuePath(pathname, search) !== undefined ||
    parseProjectPath(pathname, search)?.kind === "document"
  );
}

/** Whether this route is the Inbox page itself, the one place a peek at it has nothing to add.
 *  `app.tsx` renders `InboxPage` at `/credentials/*` as well, for an address kept from before
 *  Dispatch's credential record page was deleted, and ranks `/credentials/machine`, a page of its
 *  own, above that splat, as this does. */
export function routeIsInbox(pathname: string): boolean {
  return (
    pathname === "/" ||
    (matchPath("/credentials/*", pathname) !== null &&
      matchPath("/credentials/machine", pathname) === null)
  );
}

/** The signed-in person's answers and ask replies (`AnswersPage`), linked from the Inbox page. */
export const ANSWERS_PATH = "/answers";

/** One person's page (`PersonPage`), linked from the signed-in login in the rail. */
export const PERSON_PATH = "/people/:login";

/** The page of the person this login names. */
export function buildPersonPath(login: string): string {
  return `/people/${encodeURIComponent(login)}`;
}

/** The live agent view's route pattern, shared by the router and `routeFillsViewport`. */
export const AGENT_LIVE_PATH = "/agents/:sessionId/live";

/**
 * Whether this route's page owns its scroller whatever the viewport, and so gets exactly the
 * viewport from the shell: the live agent view, whose thread scrolls while its header and
 * composer stay put. The Inbox joins it only while its reading pane shows (`app.tsx` pairs this
 * with `READING_PANE_QUERY`); every other page scrolls the document, which `ViewportAnchor` and
 * the sticky composers depend on.
 */
export function routeFillsViewport(pathname: string): boolean {
  return matchPath(AGENT_LIVE_PATH, pathname) !== null;
}

/** The session whose live view `pathname` names, and `undefined` on every other address. The
 *  address is read here, beside the pattern, because a surface outside this module holds no
 *  live route of its own: its link into a live view is `AgentName`'s (`biome.json`). */
export function liveViewSessionOf(pathname: string): string | undefined {
  return matchPath(AGENT_LIVE_PATH, pathname)?.params.sessionId;
}
