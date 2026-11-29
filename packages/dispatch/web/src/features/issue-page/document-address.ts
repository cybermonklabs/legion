import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { artifactBlocksQuery } from "../../api/queries";
import type { Artifact, IssueDetails } from "../../api/types";
import { EVENT_FRESH } from "../refs/reference-target";
import { buildIssuePath, type IssueRoute } from "../refs/routes";
import { CHIP_MARKS, type ChipMark, type ChipRecord, markedLinks } from "./chip-return";
import { DOCUMENT_OPEN_ATTRIBUTE, DOCUMENTS_LIST_ATTRIBUTE } from "./DocumentsList";
import { type IssueAddress, issueAddress, presetPath } from "./issue-address";
import { NODE_TYPES } from "./page-words";
import { abortOnReaderAct } from "./reader-acts";
import { stateString } from "./slots/following";
import { nodeRowSelectorOf, rowSelectorOf } from "./tree-focus";
import { useIssueDetail } from "./useIssueDetail";
import { treeDocumentIds } from "./useIssueTree";

/** The document an address opens in place of the outline: the route it is drawn at, and the
 *  artifact itself, undefined for a slug the issue does not hold. */
export interface OpenedAddress {
  readonly artifact: Artifact | undefined;
  readonly route: Extract<IssueRoute, { kind: "artifact" }>;
}

/**
 * Whether the address opens its document in place of the outline (the root spec's R3, R20). A
 * document's own address opens the document, with one exception: an address naming a
 * block of it that the outline holds as a node - a typed block of a document the outline is
 * built from (`outlined`), which a citation of a check or a plan task names - is where that block
 * now stands, so it opens the outline at that node. A block no node holds opens the document at
 * the block: a paragraph of the document's own text, and every block of a document the outline is
 * not built from, a typed one included (decision 449: a task of a document of tasks that is no
 * plan). Which blocks of an outlined document are typed is the blocks read the outline is built
 * from, so this asks it under the same key, kept fresh by events as the outline keeps it, and
 * sends nothing of its own, and none for a document the outline is not built from; until it
 * answers, the address draws the outline it most likely names.
 */
function useOpensDocument(
  address: IssueAddress,
  artifact: Artifact | undefined,
  outlined: boolean
): boolean {
  const block = address.target?.kind === "block" ? address.target.id : undefined;
  const asksBlocks = outlined && address.document !== undefined && block !== undefined;
  const blocks = useQuery({
    ...artifactBlocksQuery(artifact?.id ?? ""),
    ...EVENT_FRESH,
    enabled: asksBlocks && artifact?.kind === "doc",
  });
  if (address.document === undefined) return false;
  if (!asksBlocks || artifact?.kind !== "doc") return true;
  if (blocks.data === undefined) return blocks.isError;
  const types: readonly string[] = NODE_TYPES;
  return !blocks.data.some((one) => one.id === block && types.includes(one.type));
}

/**
 * The document the address opens in place of the outline (part N's R1, R2, R6), or undefined
 * where it opens none. Only an address with no view on opens one: a document's own address,
 * `/artifacts/<slug>` or `/artifact/<slug>`, with what it carries - `?mark=`, a pinned version, a
 * `#b-` of a block no node holds (`useOpensDocument`). An address that keeps a view's preset draws
 * that view, a block of the spec, `?mark=` or a pinned version beside `/spec` among them
 * (`issueAddress`, part I's rule in `slots/stage.tsx`), and so does the outline's own address. The
 * stage draws the document (`slots/stage.tsx`) and the view row's version control reads it
 * (`view-row-tools.tsx`), each through this one rule.
 */
export function useOpenedDocument(
  issue: IssueDetails,
  route: IssueRoute
): OpenedAddress | undefined {
  const { hash, search } = useLocation();
  const { artifactRoute, primaryArtifact, selectedArtifact } = useIssueDetail(issue, route);
  const address = issueAddress(route, search, hash, primaryArtifact?.slug);
  const documentRoute = address.preset === "conversation" ? artifactRoute : undefined;
  const outlined =
    selectedArtifact !== undefined && treeDocumentIds(issue).includes(selectedArtifact.id);
  const opens = useOpensDocument(address, selectedArtifact, outlined);
  return opens && documentRoute !== undefined
    ? { artifact: selectedArtifact, route: documentRoute }
    : undefined;
}

/** The address Documents' list, or a document opened from it, was opened from: what the
 *  navigation hands over (the location's `outline`, `DocumentsList.tsx`' rows hand over the
 *  list's own), and the issue's own, Conversation, otherwise. Escape on the list returns there
 *  (`escape-order.ts`), and each write that keeps the reader's place - the filter by words, a
 *  version picked - hands it on to the location it writes. */
export function useOutlineAddress(key: string): string {
  return stateString(useLocation().state, "outline") ?? presetPath(key, "conversation");
}

/** The key React Router gives the first location of the page's history, the one a cold load
 *  draws; a reload of that location keeps it, and every later location has a key of its own. */
const FIRST_ENTRY = "default";

/**
 * Whether the document the address opens was opened from Documents' list, so its way back is the
 * list and Documents is the control that is on while it is drawn (part N's R2, R4): where the
 * location's own `outline` names the list, as the list's rows hand it over, or where the location
 * carries no `outline` and is the first one the page drew - a cold load of the document's address,
 * by a link from outside or a reload. A follow inside the page that hands over no `outline` - a
 * chip's, a link in the margin or the history, a version picked in an outline row's editor - is a
 * later location and answers no, as does an `outline` that names any other address. It reads the
 * location alone, so it answers for a document only where the address opens one.
 */
export function useOpenedFromDocuments(issueKey: string): boolean {
  const { key, state } = useLocation();
  const outline = stateString(state, "outline");
  return outline === undefined
    ? key === FIRST_ENTRY
    : outline === presetPath(issueKey, "documents");
}

/**
 * What takes the focus at the address an opened document's way back returns to, which the
 * location it writes carries in its state as `chip` until the page draws it (`useReturnFocus`):
 * with `row`, the link of `href` in that row that carries `mark`, the `index`th of them - the
 * chip that opened the document, in the row that held it (`ChipRecord`); with no row, the row of
 * Documents' list whose link is `href` - the document's own - and with neither, the list's first
 * row.
 */
export interface ReturnFocus {
  readonly href?: string;
  readonly index?: number;
  readonly mark?: ChipMark;
  readonly row?: string;
}

/** Where an opened document's way back goes, and what takes the focus there. */
export interface WayBack {
  readonly focus: ReturnFocus;
  readonly to: string;
}

/** "Back to Documents" (part N's R2): Documents' list, with the focus on the document's row,
 *  from wherever the document was opened. */
export function backToDocuments(key: string, slug: string): WayBack {
  return {
    focus: { href: buildIssuePath({ key, kind: "artifact", slug }) },
    to: presetPath(key, "documents"),
  };
}

/**
 * Escape's way back from the document of `slug` (part N's R1, R2, the plan's ST-2): for a
 * document a chip opened (`chip`, the record of the follow that drew this location), the address
 * the chip was pressed at, the focus on the chip once its row is drawn again; for one Documents'
 * list opened (the location's `outline` is the list's address), the list, the focus on the
 * document's row; and for one opened by its own address - a cold load, a link from elsewhere -
 * the list, the focus on its first row.
 */
export function escapeWayBack(
  key: string,
  slug: string,
  outline: string,
  chip: ChipRecord | undefined
): WayBack {
  if (chip !== undefined) {
    const { href, index, mark, row } = chip;
    return { focus: { href, index, mark, row }, to: chip.address };
  }
  if (outline === presetPath(key, "documents")) return backToDocuments(key, slug);
  return { focus: {}, to: presetPath(key, "documents") };
}

/** Follows a way back: a push, as a link's follow is, so the browser's Back returns to the
 *  document; the address it opens carries what takes the focus there (`chip`). */
export function useFollowWayBack(): (way: WayBack) => void {
  const navigate = useNavigate();
  return (way) => navigate(way.to, { state: { chip: way.focus } });
}

/** The location's `chip`, if it carries one (`ReturnFocus`). */
function returnFocusOf(state: unknown): ReturnFocus | undefined {
  if (typeof state !== "object" || state === null || !("chip" in state)) return undefined;
  const chip = state.chip;
  if (typeof chip !== "object" || chip === null) return undefined;
  return {
    href: "href" in chip && typeof chip.href === "string" ? chip.href : undefined,
    index: "index" in chip && typeof chip.index === "number" ? chip.index : undefined,
    mark: "mark" in chip ? CHIP_MARKS.find((mark) => mark === chip.mark) : undefined,
    row: "row" in chip && typeof chip.row === "string" ? chip.row : undefined,
  };
}

/** What the way back puts the focus on (`returnTarget`), and whether it is the link `focus`
 *  names itself rather than what stands in for it until that link is drawn. */
interface ReturnTarget {
  readonly element: HTMLElement;
  readonly named: boolean;
}

/** The link `focus` names (`ReturnFocus`), once the page draws what holds it: the chip in its
 *  row, the one of its mark and place, else that row itself until the row draws it - its words
 *  and its node's chip are drawn by different reads, so either may come first, and the row may
 *  no longer draw it at all; the document's row of Documents' list, else the list's first row,
 *  where the list's first page does not draw it, else the list itself, which holds no row. Null
 *  until the row or the list is drawn. */
function returnTarget({ href, index = 0, mark, row }: ReturnFocus): ReturnTarget | null {
  if (row !== undefined) {
    const held =
      document.querySelector<HTMLElement>(rowSelectorOf(row)) ??
      document.querySelector<HTMLElement>(nodeRowSelectorOf(row));
    if (held === null) return null;
    if (href === undefined) return { element: held, named: true };
    const link = markedLinks(held, href, mark)[index];
    return link === undefined ? { element: held, named: false } : { element: link, named: true };
  }
  const list = document.querySelector<HTMLElement>(`[${DOCUMENTS_LIST_ATTRIBUTE}]`);
  if (list === null) return null;
  const rows = `[${DOCUMENT_OPEN_ATTRIBUTE}]`;
  const element =
    (href === undefined
      ? null
      : list.querySelector<HTMLElement>(`a[href="${CSS.escape(href)}"]${rows}`)) ??
    list.querySelector<HTMLElement>(rows) ??
    list;
  return { element, named: true };
}

/** How many frames the way back keeps the focus where it put it, against a landing of the
 *  address it returned to that comes after it: about a third of a second. */
const KEPT_FRAMES = 20;

/**
 * Puts the focus where an opened document's way back says (the location's `chip`,
 * `ReturnFocus`), once the page draws it, as an address's own landing does (the parts'
 * decision 413): in the commit that draws the row, or Documents' list, which may come after the
 * reads it waits for. A row draws its words and its node's chip by different reads, so the chip
 * the reader pressed may come after the row: until it does, the row holds the focus in its place,
 * and the chip takes it as it is drawn. The way back is the reader's own Escape or press, so where
 * the address it returned to lands on a row of its own after that - the row that holds the chip,
 * which its address names - the focus goes back to the link for a few frames (`KEPT_FRAMES`), the
 * link looked up again at each, since a row drawn again draws it anew, until the reader acts
 * (`abortOnReaderAct`): from their first key, press, wheel or touch the focus is theirs. Each
 * arrival at such a location places it once, Back and Forward to it included.
 */
export function useReturnFocus(): void {
  const { key, state } = useLocation();
  const focus = returnFocusOf(state);
  const href = focus?.href;
  const index = focus?.index;
  const mark = focus?.mark;
  const row = focus?.row;
  const wanted = focus !== undefined;
  // biome-ignore lint/correctness/useExhaustiveDependencies: `key` starts each arrival's placing again
  useEffect(() => {
    if (!wanted) return;
    const named = { href, index, mark, row };
    const acts = abortOnReaderAct();
    let frame = 0;
    const keep = (left: number) => {
      frame = requestAnimationFrame(() => {
        if (acts.signal.aborted) return;
        const target = returnTarget(named);
        if (target?.named === true && document.activeElement !== target.element) {
          target.element.focus();
        }
        if (left > 1) keep(left - 1);
      });
    };
    const place = (): boolean => {
      const target = returnTarget(named);
      if (target === null) return false;
      if (!target.named) {
        // Until the row draws the link, the row holds the focus, or what in it holds it already.
        if (!target.element.contains(document.activeElement)) target.element.focus();
        return false;
      }
      if (document.activeElement !== target.element) target.element.focus();
      keep(KEPT_FRAMES);
      return true;
    };
    const drawn = new MutationObserver(() => {
      if (acts.signal.aborted || place()) drawn.disconnect();
    });
    if (!place()) drawn.observe(document.body, { childList: true, subtree: true });
    return () => {
      drawn.disconnect();
      cancelAnimationFrame(frame);
      acts.abort();
    };
  }, [href, index, key, mark, row, wanted]);
}
