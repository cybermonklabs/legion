import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import { type DispatchHrefItem, itemFromSearch } from "@legion/contracts/dispatch-href";

import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import type { Preset } from "./page-words";

/**
 * What one address of the issue page says.
 *
 * Every address the old page's nine tabs answered still resolves, and this module is the one
 * place that says what each one opens: which preset, which document is opened in place of the
 * outline, which node the page unfolds the path to and puts the focus on, whether the node menu
 * is open, and which version is pinned. `refs/page-routes.ts` still parses the address; this
 * reads the route it answers.
 *
 * It is pure and holds no React, so the page, the margin's panel and the unit tests all read an
 * address the same way.
 */

/** The node an address names, before the tree is there to resolve it against. */
export type AddressTarget =
  /** One block, by the block id a `#b-` fragment or a route's block target holds, and the slug
   *  of the document holding it where the address names one: a block id is unique inside its
   *  document alone, and an issue carries several (`statement-rules.ts`'s `blockNodeId`). An
   *  address that names no document - a `#b-` fragment on the issue's own address - leaves it
   *  undefined, and the first node carrying that block id answers. */
  | { readonly kind: "block"; readonly id: string; readonly document?: string }
  /** One ask, comment or message, by its own id: the one a preset's own address names beside
   *  it (`?ask=`, `?comment=`), and the one its own route names (`/asks/<id>`, `/comments/<id>`,
   *  `/messages/<id>`). It is a node of the tree, which the page unfolds the path to and puts
   *  the focus on, wherever the item is anchored (R20), or, for a comment or message agents
   *  or a person wrote that is a turn of a thread the history holds (`agents-only.ts`), an entry
   *  of the panel's history (`historyItem`). */
  | { readonly kind: "item"; readonly id: string }
  /** The issue's children, by the issue's own key: the children's own address (`/children`,
   *  `t h`) names the first row of their group in the outline, which the page unfolds the path
   *  to and puts the focus on. */
  | { readonly kind: "children"; readonly id: string };

/** What one address of the issue page opens. */
export interface IssueAddress {
  /** The slug of the document or file the address opens in place of the outline: its own
   *  address, `/artifacts/<slug>`, and a `/spec` address naming a block of the spec (R3, R20).
   *  The issue's spec is opened at its slug like every other document; `/spec` is the Spec
   *  filter. An address naming an ask or a comment (`?ask=`, `?comment=`) opens none, whichever
   *  document it is the address of: the item is a node of the outline, which it opens on that
   *  node - unless it also pins a version (`?v=`), or names the item with `?mark=`, which
   *  `documentItem` answers. Undefined for every other address. */
  readonly document: string | undefined;
  /** The ask or comment the document the address opens lands on, marked in its text: the one
   *  `?ask=` or `?comment=` names beside a version the address pins (`?v=`), since the item's
   *  quote as it stood at that version is content only the document at that version shows
   *  (R20), and the ask or comment `?mark=` names, which is the address "View in document"
   *  builds (`refs/routes.ts`'s `openDocumentPath`). `?mark=` names it by its id alone, so its
   *  kind is `mark` until the issue's comments tell which it is (`IssuePage`). Undefined for
   *  every other address. */
  readonly documentItem:
    | { readonly kind: "ask" | "comment"; readonly id: string }
    | { readonly kind: "mark"; readonly id: string }
    | undefined;
  /** What `?q=` narrows the preset to; `""` for an address that narrows nothing. */
  readonly filter: string;
  /** Whether the address opens the node menu, which `/artifacts` does (R20). */
  readonly nodeMenu: boolean;
  readonly preset: Preset;
  /** The record of Threads that `/threads/<id>` names, by the id the address writes: an ask's
   *  id, the id of a thread's first comment or root message, or the id of a reply that begins a
   *  record (dispatch://INFRA-5704/spec#b-r-addresses). Undefined for every other address,
   *  `/threads` itself among them, which opens no record. */
  readonly record: string | undefined;
  /** The node the address names, which the page unfolds the path to and focuses (R19). */
  readonly target: AddressTarget | undefined;
  /** The version the address pins (`?v=`): of the document it opens, and otherwise of the
   *  document the filter's version control reads. */
  readonly version: number | undefined;
}

/** Which view each kind of route opens (R20): Dashboard's and Conversation's own addresses, each
 *  filter's, and Threads' list and records, `/threads` and `/threads/<id>`
 *  (dispatch://INFRA-5704/spec#b-r-addresses). Every route not named here is Conversation, but
 *  for the issue's own address, which opens Dashboard where it names no node and no words filter
 *  (`presetOf`, dispatch://INFRA-5702/spec#b-r-new-page). */
const ROUTE_PRESETS: Readonly<Record<string, Preset>> = {
  conversation: "conversation",
  dashboard: "dashboard",
  decisions: "decisions",
  plan: "plan",
  spec: "spec",
  threads: "threads",
  verification: "verification",
};

/** The address of `preset` on `key`, which is the address its own control carries (R2, R20):
 *  each filter its old tab's, Conversation `/conversation` and Dashboard `/dashboard`
 *  (dispatch://INFRA-5702/spec#b-r-new-page). Every place of the page that writes an address for
 *  Conversation writes it through here. */
export function presetPath(key: string, preset: Preset): string {
  return buildIssuePath({ key, kind: preset });
}

/** A positive integer `?v=` holds, or undefined for anything else. */
function pinnedVersion(search: string): number | undefined {
  const value = new URLSearchParams(search).get("v") ?? "";
  return /^[1-9]\d*$/.test(value) ? Number(value) : undefined;
}

/** The document a route names, by its slug: an `artifact` route's own, and the issue's spec for
 *  a `spec` route, which names the primary document as much as `/artifacts/<spec>` does. Every
 *  other route names none. */
function routeDocument(route: IssueRoute, specSlug: string | undefined): string | undefined {
  if (route.kind === "artifact") return route.slug;
  return route.kind === "spec" ? specSlug : undefined;
}

/** The node `route` and `search` name, outside of a `#b-` fragment. */
function routeTarget(route: IssueRoute, specSlug: string | undefined): AddressTarget | undefined {
  if (route.kind === "ask" || route.kind === "comment" || route.kind === "message") {
    return { id: route.id, kind: "item" };
  }
  if (route.kind === "children") return { id: route.key, kind: "children" };
  if (route.kind === "artifact" || route.kind === "spec") {
    const block = "block" in route ? route.block : undefined;
    if (block !== undefined) {
      return { document: routeDocument(route, specSlug), id: block.id, kind: "block" };
    }
  }
  return undefined;
}

/** The item the document an address opens lands on (`IssueAddress.documentItem`): none where
 *  the address opens no document (`addressed`), the ask or comment `?ask=` or `?comment=` names
 *  (`item`) where it also pins a `version`, and otherwise the one `?mark=` names (`marked`). */
function documentItemOf(
  addressed: string | undefined,
  item: DispatchHrefItem | null | undefined,
  version: number | undefined,
  marked: string
): IssueAddress["documentItem"] {
  if (addressed === undefined) return undefined;
  if (item !== null && item !== undefined && version !== undefined) return item;
  return marked === "" ? undefined : { id: marked, kind: "mark" };
}

/**
 * The block id a `#b-` fragment of the address names, or undefined where it names none.
 *
 * `decodeBlockId`, not `decodeURIComponent`: a fragment holding a stray percent (`#b-50%`) throws
 * a `URIError`, and this runs in a render, so a bare decode would put the whole page in its error
 * boundary over one unreadable address. A fragment that reads as no block id names no block, and
 * the address falls back to what its route names, which for a document's address is that
 * document. On an ask's, a comment's or a message's own address the fragment names a part of that
 * item - an option, the answer, a block of a comment - which the outline draws inside the item's
 * own row, so the item's node is what the address names, and the fragment names no block.
 */
export function fragmentBlock(route: IssueRoute, hash: string): string | undefined {
  const itemRoute = route.kind === "ask" || route.kind === "comment" || route.kind === "message";
  return hash.startsWith("#b-") && !itemRoute ? decodeBlockId(hash.slice(3)) : undefined;
}

/**
 * The view the address of `route` opens (`IssueAddress.preset`), given whether the address names a
 * node of the outline (`namesNode`) and the words filter it narrows to (`filter`, `?q=`). It reads
 * nothing of the issue, so it answers before the issue is read.
 */
export function presetOf(route: IssueRoute, namesNode: boolean, filter: string): Preset {
  // The issue's own address opens Dashboard where it names no node (`#b-`, `?ask=`, `?comment=`)
  // and no words filter (`?q=`); one that names either opens Conversation at it, as every other
  // route no view owns does (dispatch://INFRA-5702/spec#b-r-new-page). No other route reads
  // `namesNode` or `filter`.
  return (
    ROUTE_PRESETS[route.kind] ??
    (route.kind === "issue" && !namesNode && filter === "" ? "dashboard" : "conversation")
  );
}

/**
 * What the address `route` + `search` + `hash` opens. `specSlug` is the slug of the issue's
 * spec, which a block a `/spec` address names is looked up in; undefined until the issue's
 * documents are read. The fragment outranks the route's own target, because a reader who wrote
 * `#b-` meant that block; `?ask=` and `?comment=` outrank both, because they are what a deep
 * link into a question or a comment carries.
 */
export function issueAddress(
  route: IssueRoute,
  search: string,
  hash: string,
  specSlug: string | undefined
): IssueAddress {
  const query = new URLSearchParams(search);
  const item = itemFromSearch(search);
  // The block a `#b-` fragment names (`fragmentBlock`) belongs to the document the route names,
  // where it names one: a block id is unique inside its own document alone.
  const block = fragmentBlock(route, hash);
  const named: AddressTarget | undefined =
    block === undefined
      ? routeTarget(route, specSlug)
      : { document: routeDocument(route, specSlug), id: block, kind: "block" };
  // An ask or a comment the address names beside it (`?ask=`, `?comment=`) is a node of the
  // outline, so the address opens the outline on that node, whichever document's address it is
  // - the spec's, `/spec`, or any other's - and wherever the item is anchored (R20). Two
  // addresses of a document name an item the document lands on instead: one that also pins a
  // version (`?v=`), whose quote as it stood then only that version of the document shows, and
  // `?mark=`, the address "View in document" builds. Otherwise a `/spec` address naming a block
  // of the spec (`#b-`) named content the old page opened the spec at, so it opens the spec, as
  // the spec's own address with the same fragment does; plain `/spec` is the Spec filter, and
  // which block opens the outline instead is the page's to say (`IssuePage.tsx`'s
  // `useOpensDocument`).
  const version = pinnedVersion(search) ?? (route.kind === "artifact" ? route.version : undefined);
  const addressed = routeDocument(route, specSlug);
  const marked = query.get("mark") ?? "";
  const documentItem = documentItemOf(addressed, item, version, marked);
  const outlineItem = documentItem === undefined && item !== null && item !== undefined;
  const namesSpecBlock = route.kind === "spec" && named?.kind === "block";
  const filter = query.get("q") ?? "";
  const target: AddressTarget | undefined =
    documentItem === undefined
      ? outlineItem
        ? { id: item.id, kind: "item" }
        : named
      : { id: documentItem.id, kind: "item" };
  // The view the address opens, by the one rule `drawsDashboard` reads it by too (`presetOf`).
  // Only the issue's own address reads whether a node is named, and there the route names none of
  // its own, so `target` is a node exactly where a `#b-` block or an `?ask=` or `?comment=` item
  // is named.
  const preset = presetOf(route, target !== undefined, filter);
  return {
    document: outlineItem
      ? undefined
      : documentItem !== undefined || route.kind === "artifact" || namesSpecBlock
        ? addressed
        : undefined,
    documentItem,
    filter,
    nodeMenu: route.kind === "artifacts",
    preset,
    record: route.kind === "threads" ? route.record : undefined,
    target,
    version,
  };
}

/**
 * Whether the address `route` + `search` + `hash` draws the Dashboard view: it opens Dashboard
 * (`presetOf`) and names no node beside it - no block (`#b-`), no ask (`?ask=`) and no comment
 * (`?comment=`). An address that opens Dashboard and names a node (`/dashboard?comment=<id>`) is
 * the outline's to land on, and the stage draws the outline in the view's place
 * (`slots/stage.tsx`, `beside`). On the issue's own address and on Dashboard's those are the only
 * nodes an address names (`issueAddress`'s `target`), so this is true exactly where the stage
 * draws Dashboard. It reads nothing of the issue, so it answers before the issue is read, and
 * what reads the page ahead of its code (`OutlinePageReads`) starts Dashboard's reads by it.
 */
export function drawsDashboard(route: IssueRoute, search: string, hash: string): boolean {
  const item = itemFromSearch(search);
  const namesNode =
    fragmentBlock(route, hash) !== undefined || (item !== null && item !== undefined);
  return (
    !namesNode &&
    presetOf(route, namesNode, new URLSearchParams(search).get("q") ?? "") === "dashboard"
  );
}

/** Whether the page at `address` draws the end of the outline, which reads the issue once the
 *  reader has seen it (`IssueReadMark`): where the address names Conversation and opens no
 *  document, the one place the conversation's outline ends, since a view, Dashboard among them,
 *  draws no outline (dispatch://INFRA-5702/spec#b-r-new-page). The foot draws it by this rule
 *  (`slots/foot.tsx`), and what reads the page ahead of its code (`OutlinePageReads`) reads the
 *  mark's head by it. */
export function drawsReadMark(address: Pick<IssueAddress, "document" | "preset">): boolean {
  return address.preset === "conversation" && address.document === undefined;
}
