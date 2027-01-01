import { shortSessionId } from "@legion/contracts/actor-label";
import { decodeBlockId, ISSUE_KEY_PATTERN } from "@legion/contracts/dispatch-block-ref";
import { hasControlCharacter, itemFromSearch } from "@legion/contracts/dispatch-href";
import {
  isPendingPictureAddress,
  isSessionId,
  SESSION_ID_PATTERN,
} from "@legion/contracts/dispatch-text-rules";
import {
  ASK_URGENCIES,
  ISSUE_STATUSES,
  PROJECT_KEY_PATTERN,
} from "@legion/contracts/dispatch-tools-constants";
import type { DOMOutputSpec } from "@legion/proof-editor/display";

import type { ArtifactOwner } from "../../api/client";
import { dispatchOrigins } from "../../api/origins";
import type { Anchor, Artifact, Ask, InboxThreadType } from "../../api/types";
import { addressPath, addressWithParam } from "../../lib/page-address";
import { agentsAddress } from "../agents/agent-search";
import { artifactSlugPattern } from "./artifact-slug";
import { blockFragment, itemOfBlock, parseBlockReference, withBlock } from "./block-reference";
import {
  artifactRoute,
  buildAgentLivePath,
  buildIssuePath,
  buildProjectPath,
  type DispatchRoute,
  decodedSegment,
  decodedSlugAndVersion,
  type InboxFilterField,
  type IssueRoute,
  isPlainIssueRoute,
  PROJECT_TABS,
  type ProjectDocumentRoute,
  type ProjectRoute,
  parseIssuePath,
  parseProjectPath,
  plainIssueTab,
  projectDocumentRoute,
} from "./page-routes";
import { partyReference, roleTokenOnlyPattern } from "./party-mention";
import { pageInBound, routeInBound } from "./target-id";

export type DocumentItem = { kind: "ask" | "comment"; id: string };

export type AgentArtifactRoute = {
  kind: "agent-artifact";
  session: string;
  slug: string;
  version?: number;
};
export type ComponentRoute = { kind: "component"; project: string; id: string };
export type TreeNodeRoute = { kind: "requirement" | "check"; id: string };
export type PartyRoute =
  | { kind: "agent-session"; session: string }
  | { kind: "role"; role: string }
  | { kind: "person"; login: string };
export type DispatchReferenceRoute =
  | IssueRoute
  | ProjectDocumentRoute
  | AgentArtifactRoute
  | ComponentRoute
  | TreeNodeRoute
  | PartyRoute;
export type PagedReferenceRoute = Exclude<
  DispatchReferenceRoute,
  { kind: "person" | "requirement" | "check" }
>;
export const INBOX_DIMENSIONS = ["priority", "urgency", "type", "project", "assignee"] as const;
export type InboxDimension = (typeof INBOX_DIMENSIONS)[number];

export const INBOX_SORTS = ["newest", ...INBOX_DIMENSIONS] as const;
export type InboxSort = (typeof INBOX_SORTS)[number];

export const INBOX_GROUP_BYS = [...INBOX_DIMENSIONS, "waiting-on", "none"] as const;
export type InboxGroupBy = (typeof INBOX_GROUP_BYS)[number];

export const INBOX_SHOWS = ["inbox", "done"] as const;
export type InboxShow = (typeof INBOX_SHOWS)[number];

export const INBOX_ANSWERED_BY = ["agent", "you"] as const;
export type InboxAnsweredBy = (typeof INBOX_ANSWERED_BY)[number];

export const NO_FILTER_VALUE = "none";

export const INBOX_PRIORITY_VALUES = ["P0", "P1", "P2", "P3", NO_FILTER_VALUE] as const;
export const INBOX_URGENCY_VALUES = [...ASK_URGENCIES, NO_FILTER_VALUE] as const;

export const INBOX_TYPE_VALUES = ["question", "decision", "approval", "reply"] as const;
export type InboxFilterType = (typeof INBOX_TYPE_VALUES)[number];

// The address and the Type field use the same value for all three non-ask thread types.
export function inboxFilterType(type: InboxThreadType): InboxFilterType;
export function inboxFilterType(type: string): string;
export function inboxFilterType(type: string): string {
  return type === "comment" || type === "message" || type === "agent" ? "reply" : type;
}

export const INBOX_FILTER_VOCABULARY: Readonly<
  Record<InboxFilterField, readonly string[] | undefined>
> = {
  priority: INBOX_PRIORITY_VALUES,
  project: undefined,
  type: INBOX_TYPE_VALUES,
  urgency: INBOX_URGENCY_VALUES,
};

const artifactSlugOnlyPattern = new RegExp(`^${artifactSlugPattern}$`);
const issueArtifactReferencePattern = new RegExp(
  `^artifact/(${artifactSlugPattern})(?:@v([1-9]\\d*))?$`
);
const projectArtifactReferencePattern = new RegExp(
  `^artifact/(${artifactSlugPattern})(?:@v([1-9]\\d*))?(?:/(ask|comment)/([^/?#\\s]+))?$`
);
const agentArtifactReferencePattern = new RegExp(
  `^(${SESSION_ID_PATTERN})/artifact/(${artifactSlugPattern})(?:@v([1-9]\\d*))?$`,
  "u"
);
const agentArtifactPathPattern = /^\/agents\/([^/]+)\/artifacts\/([^/]+)$/;
const componentReferencePattern = /^component\/([a-z0-9](?:[a-z0-9-]*[a-z0-9])?)$/;
const personLoginOnlyPattern = /^[a-z0-9._%+'-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$/;
const machinePathPattern = /^\/machines\/([^/]+)$/;

const issueQueryPrefix = "dispatch://issues?";

export interface IssueListQuery {
  readonly projects: readonly string[];
  readonly statuses: readonly string[];
  readonly labels: readonly string[];
  readonly priorities: readonly string[];
}

export function parseIssueListReference(source: string): IssueListQuery | undefined {
  if (
    !source.startsWith(issueQueryPrefix) ||
    source.includes("#") ||
    /\p{White_Space}/u.test(source) ||
    hasControlCharacter(source)
  ) {
    return undefined;
  }
  const projects = new Set<string>();
  const statuses = new Set<string>();
  const labels = new Set<string>();
  const priorities = new Set<string>();
  for (const [name, value] of new URLSearchParams(source.slice(issueQueryPrefix.length - 1))) {
    if (value === "" || hasControlCharacter(value)) return undefined;
    if (name === "project" && PROJECT_KEY_PATTERN.test(value)) projects.add(value);
    else if (name === "status" && (ISSUE_STATUSES as readonly string[]).includes(value)) {
      statuses.add(value);
    } else if (name === "label" && /\P{White_Space}/u.test(value)) labels.add(value);
    else if (name === "priority" && /^(?:P[0-3]|none)$/.test(value)) priorities.add(value);
    else return undefined;
  }
  if (projects.size + statuses.size + labels.size + priorities.size === 0) return undefined;
  return {
    projects: [...projects].sort(),
    statuses: [...statuses].sort(),
    labels: [...labels].sort(),
    priorities: [...priorities].sort(),
  };
}

export const CONVERSATION_REFERENCE_SEGMENT = "log";

export function issueOfRoute(route: DispatchReferenceRoute): string | undefined {
  return "key" in route &&
    (route.kind === "issue" || route.kind === "conversation" || isPlainIssueRoute(route))
    ? route.key
    : undefined;
}

export function isProjectRoute(
  route: DispatchRoute | DispatchReferenceRoute
): route is ProjectRoute {
  return (
    route.kind === "project" ||
    route.kind === "document" ||
    PROJECT_TABS.some((tab) => tab === route.kind)
  );
}

export function agentArtifactRoute(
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

const treeNodeIdPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;

export function parseDispatchReference(value: string): DispatchReferenceRoute | undefined {
  const route = parseNodeReference(value);
  return route !== undefined && routeInBound(route) ? route : undefined;
}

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
  if (ISSUE_KEY_PATTERN.test(key)) {
    return parseIssueReference(key, target);
  }
  if (key === "agent") {
    const artifact = target?.match(agentArtifactReferencePattern);
    if (artifact !== null && artifact !== undefined) {
      return agentArtifactRoute(artifact[1] ?? "", artifact[2] ?? "", artifact[3]);
    }
    return target !== undefined && isSessionId(target)
      ? { kind: "agent-session", session: target }
      : undefined;
  }
  if (key === "requirement" || key === "check") {
    return target !== undefined && treeNodeIdPattern.test(target)
      ? { id: target, kind: key }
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
  if (!PROJECT_KEY_PATTERN.test(key) || target === undefined) {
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

export function buildMachinePath(machine: string): string {
  return `/machines/${encodeURIComponent(machine)}`;
}

export const ARCHITECTURE_COMPONENT_PARAM = "component";

export function parseMachinePath(pathname: string): string | undefined {
  const match = pathname.match(machinePathPattern);
  return match === null ? undefined : decodedSegment(match[1] ?? "");
}

export function referenceRouteFromHref(
  href: string,
  appOrigins: readonly string[] = dispatchOrigins()
): DispatchReferenceRoute | undefined {
  if (href.startsWith("dispatch://")) {
    return parseDispatchReference(href);
  }
  const routes = pageRoutes(href, appOrigins);
  return routes === undefined ? undefined : pageInBound(routes.page, routes.block);
}

export function nodeRouteFromHref(
  href: string,
  appOrigins: readonly string[] = dispatchOrigins(),
  sourceBase?: string
): DispatchReferenceRoute | undefined {
  if (href.startsWith("dispatch://")) {
    return parseNodeReference(href);
  }
  const routes = pageRoutes(href, appOrigins, sourceBase);
  return routes?.block ?? routes?.page;
}

function pageRoutes(
  href: string,
  appOrigins: readonly string[],
  sourceBase?: string
): { page: DispatchReferenceRoute; block: DispatchReferenceRoute | undefined } | undefined {
  if (hasControlCharacter(href)) {
    return undefined;
  }
  let url: URL;
  try {
    url = new URL(href, sourceBase ?? appOrigins[0]);
  } catch {
    return undefined;
  }
  if (!appOrigins.includes(url.origin)) {
    return undefined;
  }
  let route =
    parseIssuePath(url.pathname, url.search) ??
    parseProjectPath(url.pathname, url.search) ??
    parseAgentArtifactPath(url.pathname, url.search);
  if (route === undefined || (isProjectRoute(route) && route.kind !== "document")) {
    return undefined;
  }
  if (route.kind === "handoff") {
    return undefined;
  }
  if (route.kind === "dashboard") {
    return undefined;
  }
  if (route.kind === "threads") {
    return undefined;
  }
  if ("slug" in route && !artifactSlugOnlyPattern.test(route.slug)) {
    return undefined;
  }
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
      const saved = artifactRoute(route.key, "spec", version);
      if (saved === undefined || sourceBase === undefined) {
        return { block: undefined, page: saved ?? route };
      }
      route = saved;
    }
  }
  const id = url.hash.startsWith("#b-") ? decodeBlockId(url.hash.slice(3)) : undefined;
  if (id === undefined) return { block: undefined, page: route };
  if (
    sourceBase !== undefined &&
    (route.kind === "artifact" || route.kind === "document") &&
    route.version !== undefined
  ) {
    return {
      block: withBlock({ ...route, version: undefined }, id, String(route.version)),
      page: route,
    };
  }
  return { block: withBlock(route, id), page: route };
}

export function buildDispatchReference(route: DispatchReferenceRoute): string {
  switch (route.kind) {
    case "requirement":
    case "check":
      return `dispatch://${route.kind}/${route.id}`;
    case "agent-artifact":
      return `dispatch://agent/${route.session}/artifact/${encodeURIComponent(route.slug)}${
        route.version === undefined ? "" : `@v${route.version}`
      }`;
    case "agent-session":
    case "role":
    case "person":
      return partyReference(route);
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
  if (isPlainIssueRoute(route) || route.kind === "conversation") {
    return issue;
  }
  if (route.kind === "handoff") {
    return issue;
  }
  if (route.kind === "dashboard") {
    return issue;
  }
  if (route.kind === "threads") {
    return issue;
  }
  if (route.kind === "artifact") {
    return `${issue}/artifact/${encodeURIComponent(route.slug)}${
      route.version === undefined ? "" : `@v${route.version}`
    }${block}`;
  }
  return `${issue}/${route.kind}/${encodeURIComponent(route.id)}${block}`;
}

export function isAgentArtifact<T extends Pick<Artifact, "session_id">>(
  artifact: T
): artifact is T & { readonly session_id: string } {
  return artifact.session_id !== undefined && artifact.session_id !== null;
}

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

export interface ReferencedArtifact {
  readonly owner: ArtifactOwner;
  readonly slug: string;
  readonly version: number | undefined;
}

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

export function issueOrDocumentTitle(
  route: DispatchReferenceRoute | undefined,
  issue: { readonly title: string } | undefined,
  document: { readonly name: string } | undefined
): string | undefined {
  return route !== undefined && referencedArtifact(route) !== undefined
    ? document?.name
    : issue?.title;
}

export interface PictureReference {
  readonly caption: string;
  readonly named: ReferencedArtifact | undefined;
  readonly route: DispatchReferenceRoute;
  readonly source: string;
}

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

export function pendingPictureSpec(attrs: {
  readonly alt?: unknown;
  readonly src?: unknown;
}): DOMOutputSpec | undefined {
  if (!isPendingPictureAddress(String(attrs.src ?? ""))) return;
  const alt = String(attrs.alt ?? "").trim();
  const caption = alt === "" ? "picture" : alt;
  const name = `Uploading ${caption}`;
  return [
    "span",
    { "data-dispatch-pending-picture": "", role: "img", "aria-label": name },
    `${name}…`,
  ];
}

export interface DocumentOwner {
  readonly project: string;
  readonly slug: string;
}

export function itemRoute(
  kind: "ask" | "comment",
  item: { id: string; issue_key: string | null },
  document: DocumentOwner | undefined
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

export function documentItemPath(
  artifact: Pick<Artifact, "issue_key" | "kind" | "primary" | "project" | "session_id" | "slug">,
  item: DocumentItem & { blockID?: string },
  version?: number
): string {
  const path = buildReferencePath(documentRoute(artifact, version));
  if (item.blockID !== undefined) {
    return `${path}${blockFragment(item.blockID)}`;
  }
  const [pathname = "", search = ""] = path.split("?");
  return addressWithParam({ hash: "", pathname, search }, item.kind, item.id);
}

export type ItemInDocument = DocumentItem & {
  readonly artifactID: string;
  readonly blockID?: string | undefined;
};

export function askInDocument(
  ask: Pick<Ask, "anchor" | "approval" | "block_artifact" | "block_id" | "id"> | undefined
): ItemInDocument | undefined {
  const artifactID =
    ask?.anchor?.artifact_id ?? ask?.block_artifact?.id ?? ask?.approval?.artifact_id;
  return ask === undefined || artifactID === undefined
    ? undefined
    : { artifactID, blockID: ask.block_id ?? undefined, id: ask.id, kind: "ask" };
}

export function commentInDocument(
  comment:
    | { readonly anchor?: Pick<Anchor, "artifact_id"> | null | undefined; readonly id: string }
    | undefined
): ItemInDocument | undefined {
  const artifactID = comment?.anchor?.artifact_id;
  return comment === undefined || artifactID === undefined
    ? undefined
    : { artifactID, id: comment.id, kind: "comment" };
}

export function documentAddress(
  item: ItemInDocument,
  artifacts: readonly Artifact[] | null | undefined
): string | undefined {
  const artifact = artifacts?.find((candidate) => candidate.id === item.artifactID);
  return artifact === undefined || artifact.kind !== "doc"
    ? undefined
    : documentItemPath(artifact, { blockID: item.blockID, id: item.id, kind: item.kind });
}

/** The state of a move to an item's document by the item's own address, from a place that does not
 *  hold the document's. Without it the issue page opens such an address in its Threads tab. */
export const TO_DOCUMENT = { toDocument: true } as const;

export function goesToDocument(state: unknown): boolean {
  return (
    state !== null &&
    typeof state === "object" &&
    "toDocument" in state &&
    state.toDocument === true
  );
}

export function issueArtifactItemPath(
  key: string,
  slug: string,
  version: number,
  item: DocumentItem
): string {
  const path = buildIssuePath({ key, kind: "artifact", slug });
  return addressPath(path, new URLSearchParams({ v: String(version), [item.kind]: item.id }));
}

export function shortForm(route: DispatchReferenceRoute): string {
  switch (route.kind) {
    case "requirement":
    case "check":
      return `${route.kind}/${route.id}`;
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
  }
}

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
  return href.startsWith("//") ? undefined : href;
}

const SAME_SITE_PROBE_ORIGIN = "https://same-site.invalid";

export function isTreeNodeRoute(route: DispatchReferenceRoute | undefined): route is TreeNodeRoute {
  return route?.kind === "requirement" || route?.kind === "check";
}

export function namedWithoutPage(route: DispatchReferenceRoute): boolean {
  return route.kind === "person" || isTreeNodeRoute(route);
}

export function pagedRoute(route: DispatchReferenceRoute): PagedReferenceRoute | undefined {
  return opensPage(route) ? route : undefined;
}

function opensPage(route: DispatchReferenceRoute): route is PagedReferenceRoute {
  return !namedWithoutPage(route);
}

export function referenceHref(
  route: DispatchReferenceRoute,
  specSlug?: string
): string | undefined {
  const paged = pagedRoute(route);
  return paged === undefined ? undefined : appHref(buildReferencePath(paged, specSlug));
}

export function buildReferencePath(route: PagedReferenceRoute, specSlug?: string): string {
  switch (route.kind) {
    case "agent-artifact": {
      const artifact = `/agents/${encodeURIComponent(route.session)}/artifacts/${encodeURIComponent(route.slug)}`;
      return route.version === undefined
        ? artifact
        : addressPath(artifact, new URLSearchParams({ v: String(route.version) }));
    }
    case "agent-session":
      return buildAgentLivePath({ left: route.session, right: null });
    case "role":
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
    return addressPath(
      document,
      new URLSearchParams({ version: target.pin }),
      blockFragment(target.id)
    );
  }
  const slug = route.kind === "artifact" ? route.slug : specSlug;
  return slug === undefined
    ? live
    : addressPath(
        buildIssuePath({ key: route.key, kind: "artifact", slug }),
        new URLSearchParams({ v: target.pin }),
        blockFragment(target.id)
      );
}
