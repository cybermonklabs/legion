import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import { itemFromSearch } from "@legion/contracts/dispatch-href";

import type { IssueRoute } from "../refs/page-routes";
import type { Preset } from "./page-words";

/**
 * Which view an address of the issue page opens: the one rule `issueAddress` reads its preset by
 * (`presetOf`, `issue-address.ts`), in a module of its own so that the issue page's chunk can read
 * it too (`IssuePage.tsx`, which starts Dashboard's chunk beside the new page's where the address
 * the new page first renders at draws the Dashboard view, `drawsDashboard`). That chunk holds
 * today's page, so this module imports nothing at run time but the address parsers the entry
 * already holds, and none of Dashboard's files comes down with it (dispatch://INFRA-5702 R14);
 * `Preset` and `IssueRoute` are types alone.
 */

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
 * Whether the address `route` + `search` + `hash` draws the Dashboard view: it opens Dashboard
 * (`presetOf`) and names no node beside it - no block (`#b-`), no ask (`?ask=`) and no comment
 * (`?comment=`). An address that opens Dashboard and names a node (`/dashboard?comment=<id>`) is
 * the outline's to land on, and the stage draws the outline in the view's place
 * (`slots/stage.tsx`, `beside`). On the issue's own address and on Dashboard's those are the only
 * nodes an address names (`issueAddress`'s `target`), so this is true exactly where the stage
 * draws Dashboard. It reads nothing of the issue, so it answers before the issue is read.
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
