import type { Artifact } from "@legion/contracts";
import { ISSUE_KEY_PATTERN } from "@legion/contracts/dispatch-block-ref";
import { hasControlCharacter, itemFromSearch } from "@legion/contracts/dispatch-href";
import { PLAIN_ISSUE_TABS } from "@legion/contracts/dispatch-issue-tabs";
import { isSessionId } from "@legion/contracts/dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { matchPath } from "react-router-dom";
import {
  // biome-ignore lint/style/noRestrictedImports: This module owns live-route parsing and building.
  AGENT_LIVE_PATH,
  AGENT_WORKSPACE_PATH,
  CREDENTIALS_PATH,
  INBOX_PATH,
  MACHINE_LOGIN_PATH,
} from "../../lib/app-route-paths";
import { issueProject } from "../../lib/issue-key";
import { addressPath } from "../../lib/page-address";
import type { BlockTarget } from "./block-reference";
import type { DocumentItem } from "./routes";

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
  | { key: string; kind: "collaborators" }
  | { key: string; kind: "handoff"; handoffId: string }
  | { key: string; kind: "dashboard" }
  | { key: string; kind: "threads"; record?: string }
  | { key: string; kind: "graph"; node?: string }
  | ({
      key: string;
      kind: "artifact";
      slug: string;
      version?: number;
    } & BlockTarget)
  | ({ key: string; kind: "ask"; id: string } & BlockTarget)
  | ({ key: string; kind: "comment"; id: string } & BlockTarget)
  | ({ key: string; kind: "message"; id: string } & BlockTarget);

export type ProjectRoute =
  | { kind: "project"; project: string }
  | { kind: ProjectTab; project: string }
  | ({
      kind: "document";
      project: string;
      slug: string;
      version?: number;
      item?: DocumentItem;
    } & BlockTarget);

export type DispatchRoute = IssueRoute | ProjectRoute;

export const PROJECT_TABS = ["architecture", "issues", "documents", "access"] as const;
const RETIRED_PROJECT_TABS: readonly string[] = ["delivery", "finished", "pipeline"];
export type ProjectTab = (typeof PROJECT_TABS)[number];
export type ProjectDocumentRoute = Extract<ProjectRoute, { kind: "document" }>;

export const INBOX_FILTER_FIELDS = ["priority", "urgency", "type", "project", "label"] as const;
export type InboxFilterField = (typeof INBOX_FILTER_FIELDS)[number];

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
  "graph",
] as const;
export type IssueTab = Exclude<(typeof ISSUE_TABS)[number], "steps"> | "threads";

export const ISSUE_DOCUMENT_SEGMENTS = ["artifacts", "artifact"] as const;

const ISSUE_TAB_ROUTES = [...PLAIN_ISSUE_TABS, "decisions"] as const;

type PlainIssueTab = (typeof ISSUE_TAB_ROUTES)[number];

export function plainIssueTab(value: string): PlainIssueTab | undefined {
  return ISSUE_TAB_ROUTES.find((tab) => tab === value);
}

type PlainIssueRoute = Extract<IssueRoute, { kind: PlainIssueTab }>;

export function isPlainIssueRoute(route: IssueRoute): route is PlainIssueRoute {
  return ISSUE_TAB_ROUTES.some((tab) => tab === route.kind);
}

export const projectKeyPattern = PROJECT_KEY_PATTERN.source.slice(1, -1);
export const issueKeyPattern = ISSUE_KEY_PATTERN.source.slice(1, -1);
const issuePathPattern = new RegExp(`^/issues/(${issueKeyPattern})(?:/(.*))?$`);
const projectPathPattern = new RegExp(`^/projects/(${projectKeyPattern})(?:/(.*))?$`);
const issueDocumentPathPattern = new RegExp(
  `^(?:${ISSUE_DOCUMENT_SEGMENTS.join("|")})/([^/?#\\s]+)$`
);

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
  if (route.kind === "steps") {
    return "plan";
  }
  if (isPlainIssueRoute(route)) {
    return route.kind;
  }
  if (route.kind === "conversation") {
    return "conversation";
  }
  if (route.kind === "dashboard" || route.kind === "threads" || route.kind === "graph") {
    return route.kind;
  }
  if (route.kind === "artifact") {
    return isPrimaryDocumentArtifactRoute(route, artifact) ? "spec" : "artifacts";
  }
  return route.kind === "issue" || route.kind === "spec" ? "spec" : "conversation";
}

export function openedOnNewPage(
  route: IssueRoute,
  { hash, search }: { readonly hash: string; readonly search: string }
): IssueRoute {
  if (route.kind === "children") return { key: route.key, kind: "conversation" };
  const item = itemFromSearch(search);
  if (route.kind === "issue" && hash === "" && item) {
    return { id: item.id, key: route.key, kind: item.kind };
  }
  const namesPart =
    hash !== "" ||
    item !== undefined ||
    (new URLSearchParams(search).get("q") ?? "") !== "" ||
    treeRowOf(search) !== null;
  return route.kind === "issue" && !namesPart ? { key: route.key, kind: "dashboard" } : route;
}

export function decodedSegment(value: string): string | undefined {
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

export function decodedSlugAndVersion(
  slug: string,
  versionValue: string | null | undefined
): { slug: string; version: number | undefined } | undefined {
  const decodedSlug = decodedSegment(slug);
  const parsedVersion = version(versionValue);
  return decodedSlug === undefined || parsedVersion === null
    ? undefined
    : { slug: decodedSlug, version: parsedVersion };
}

export function artifactRoute(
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

export function projectDocumentRoute(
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
  const plain = plainIssueTab(target);
  if (plain !== undefined) {
    return { key, kind: plain };
  }
  if (target === "conversation") {
    return { key, kind: "conversation" };
  }
  const handoff = target.match(/^handoffs\/([^/?#\s]+)$/);
  if (handoff !== null) {
    const handoffId = decodedSegment(handoff[1] ?? "")?.toLowerCase();
    return handoffId === undefined ? undefined : { handoffId, key, kind: "handoff" };
  }
  if (target === "dashboard") {
    return { key, kind: "dashboard" };
  }
  if (target === "threads") {
    return { key, kind: "threads" };
  }
  const thread = target.match(/^threads\/([^/?#\s]+)$/);
  if (thread !== null) {
    const record = decodedSegment(thread[1] ?? "");
    return record === undefined ? undefined : { key, kind: "threads", record };
  }
  if (target === "graph") {
    return { key, kind: "graph" };
  }
  const graph = target.match(/^graph\/([^/?#\s]+)$/);
  if (graph !== null) {
    const node = decodedSegment(graph[1] ?? "");
    return node === undefined ? undefined : { key, kind: "graph", node };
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

export const THREADS_TAB = { name: "threads", value: "1" } as const;

export function threadsTabOn(search: string): boolean {
  return new URLSearchParams(search).get(THREADS_TAB.name) === THREADS_TAB.value;
}

export function threadsTabRoute(pathname: string, threads: boolean): boolean {
  return threads && parseIssuePath(pathname)?.kind === "threads";
}

export function unknownToShell(pathname: string, threads: boolean): boolean {
  return !threads && parseIssuePath(pathname)?.kind === "threads";
}

export function marginlessThreads(pathname: string, newPage = false): boolean {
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
  const tab = PROJECT_TABS.find((candidate) => candidate === target);
  if (tab !== undefined) {
    return { kind: tab, project };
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

export function documentRouteOf(
  pathname: string,
  search: string
): ProjectDocumentRoute | undefined {
  const route = parseProjectPath(pathname, search);
  return route?.kind === "document" ? route : undefined;
}

export function routeProjectOf(pathname: string): string | undefined {
  const issueKey = parseIssuePath(pathname)?.key;
  return (
    parseProjectPath(pathname)?.project ??
    (issueKey === undefined ? undefined : issueProject(issueKey))
  );
}

export function retiredProjectTabRedirect(pathname: string): string | undefined {
  const match = pathname.match(projectPathPattern);
  const project = match?.[1];
  const tab = match?.[2] ?? "";
  if (project === undefined || !RETIRED_PROJECT_TABS.includes(tab)) {
    return undefined;
  }
  return tab === "finished"
    ? buildDoneIssuesPath(project)
    : buildProjectPath({ kind: "issues", project });
}

export const buildDoneIssuesPath = (project: string): string =>
  `${buildProjectPath({ kind: "issues", project })}?view=done`;

export function buildIssuePath(route: IssueRoute): string {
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
  if (route.kind === "dashboard") {
    return `${issue}/dashboard`;
  }
  if (route.kind === "threads") {
    return route.record === undefined
      ? `${issue}/threads`
      : `${issue}/threads/${encodeURIComponent(route.record)}`;
  }
  if (route.kind === "graph") {
    return route.node === undefined
      ? `${issue}/graph`
      : `${issue}/graph/${encodeURIComponent(route.node)}`;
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
  const project = `/projects/${encodeURIComponent(route.project)}`;
  if (route.kind === "project") {
    return project;
  }
  if (route.kind !== "document") {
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

const CONVERSATION = "conversation";

export const CONVERSATION_TODAY = { name: CONVERSATION, value: "today" } as const;

export function conversationIsTree(search: string): boolean {
  return new URLSearchParams(search).get(CONVERSATION) === "tree";
}

export function conversationAskedOf(search: string): "today" | "tree" | undefined {
  const asked = new URLSearchParams(search).get(CONVERSATION);
  return asked === "tree" || asked === CONVERSATION_TODAY.value ? asked : undefined;
}

const TREE_ROW = "row";

export function treeRowPath(issueKey: string, rowId: string): string {
  const query = new URLSearchParams({ conversation: "tree", [TREE_ROW]: rowId });
  return `${buildIssuePath({ key: issueKey, kind: "conversation" })}?${query.toString()}`;
}

export function treeRowOf(search: string): string | null {
  return conversationIsTree(search) ? new URLSearchParams(search).get(TREE_ROW) : null;
}

const TREE_MODE_KINDS: ReadonlySet<string> = new Set([
  "conversation",
  "spec",
  "verification",
  "decisions",
]);

export function isTreeModeKind(kind: string): boolean {
  return TREE_MODE_KINDS.has(kind);
}

export function routeIsConversationTree(pathname: string, search = ""): boolean {
  const kind = parseIssuePath(pathname, search)?.kind;
  return kind !== undefined && isTreeModeKind(kind) && conversationIsTree(search);
}

export function routeHasMargin(
  pathname: string,
  search = "",
  conversationTree = routeIsConversationTree(pathname, search)
): boolean {
  if (marginlessThreads(pathname) || conversationTree) return false;
  return (
    parseIssuePath(pathname, search) !== undefined ||
    parseProjectPath(pathname, search)?.kind === "document"
  );
}

export function routeIsInbox(pathname: string): boolean {
  return (
    pathname === INBOX_PATH ||
    (matchPath(CREDENTIALS_PATH, pathname) !== null &&
      matchPath(MACHINE_LOGIN_PATH, pathname) === null)
  );
}

export function buildPersonPath(login: string): string {
  return `/people/${encodeURIComponent(login)}`;
}

export interface AgentLiveRoute {
  left: string | null;
  right: string | null;
}

export function buildAgentLivePath({ left, right }: AgentLiveRoute): string {
  if (left === null) return AGENT_WORKSPACE_PATH;
  const path = AGENT_LIVE_PATH.replace(":sessionId", () => encodeURIComponent(left));
  return right === null || right === left || !isSessionId(right)
    ? path
    : `${path}?${new URLSearchParams({ beside: right })}`;
}

export function parseAgentLivePath(
  pathname: string,
  search = ""
): AgentLiveRoute | { invalid: string; left: null; right: null } | undefined {
  if (matchPath(AGENT_WORKSPACE_PATH, pathname) !== null) return { left: null, right: null };
  const segment = matchPath(AGENT_LIVE_PATH, pathname)?.params.sessionId;
  if (segment === undefined) return undefined;
  const left = decodedSegment(segment);
  if (left === undefined || !isSessionId(left))
    return { invalid: segment, left: null, right: null };
  const values = new URLSearchParams(search).getAll("beside");
  const beside = values.length === 1 ? values[0] : undefined;
  return {
    left,
    right: beside !== undefined && beside !== left && isSessionId(beside) ? beside : null,
  };
}

export function routeFillsViewport(pathname: string): boolean {
  return (
    matchPath(AGENT_LIVE_PATH, pathname) !== null ||
    matchPath(AGENT_WORKSPACE_PATH, pathname) !== null
  );
}
