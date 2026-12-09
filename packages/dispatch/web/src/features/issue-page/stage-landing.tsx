import { isIdPrefix, itemFromSearch } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Navigate, useLocation, useNavigationType } from "react-router-dom";

import { primarySpec } from "../../api/issue-cache";
import type { CommentWithTrees } from "../../api/types";
import { pageColumn } from "../../theme/classes";
import { useAddressedItem } from "../artifacts/ArtifactDocument";
import { putTheBoxAt, whereTheReaderIs } from "../doc/readers-place";
import { isItemRoute } from "../issue/useItemLanding";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import { EVENT_FRESH, useWholeRouteRead } from "../refs/reference-target";
import { firstHighlightTerm } from "../search/search-model";
import { useFollowRecord } from "./chip-return";
import { ENTRY_CONTROLS } from "./details-leaves";
import {
  useDocumentState,
  useOpenDocument,
  useOpenedDocument,
  useReturnFocus,
} from "./document-address";
import { OUTLINE_TREE, useEscapeOrder } from "./escape-order";
import { useFocusedNode } from "./focused-node";
import { ItemMatches } from "./ItemMatches";
import { type AddressTarget, issueAddress } from "./issue-address";
import { OpenedDocument } from "./OpenedDocument";
import { screenBand, wholeIn } from "./on-screen";
import { useAskOutline, useFocusBranch } from "./outline-request";
import { CONTROL_LABELS } from "./page-words";
import { isFilter } from "./presets";
import { scrollingAncestor } from "./scroll-box";
import type { SlotProps } from "./slot-props";
import { useFollowing } from "./slots/following";
import { blockNodeId } from "./statement-rules";
import { nodeRowSelectorOf } from "./tree-focus";
import { useDocumentToolbars } from "./useDocumentToolbars";
import { issueCommentsQuery } from "./useIssueTree";
import { type ItemLanding, useItemLanding } from "./useItemLanding";

/**
 * What the stage draws before the outline or a view (part N's R1, R6), for what `main`'s outline
 * does not land itself: `instead`, the address replaced where it writes an id short beside a view's
 * address (`?ask=`, `?comment=`) or under `?mark=`, with the whole id under the same parameter, and
 * nothing while that id or an ask the address names is still read; `document`, the document or file
 * the address opens in place of the outline and of every view (`OpenedDocument.tsx`), under the
 * page's list of the items a `?mark=` id written short names where it names several
 * (`ItemMatches`), as today's page lists them for an ambiguous `?comment=`; and
 * `outline`, the route the outline is drawn at in place of the address's, which is the issue's own
 * for an approval request's address, whose entry the header draws, so the outline lands on no item
 * of it. None, and the stage draws the outline or the view. Every other item an address names - on
 * screen in the outline, an item of another issue, an id written short on an item's own address,
 * several ids, none, a failed read - is the outline's own landing (`slots/body.tsx`), which this
 * does not do again.
 *
 * It also binds the page's own Escape steps between a caret and the outline (R1,
 * `escape-order.ts`), puts the focus where an opened document's way back says once the page draws
 * it (`useReturnFocus`), keeps the outline's scroll place across a round trip through a view or a
 * document, puts the focus on an approval request's entry in the header when the address names
 * one, and on `/steps` puts it where Details' history lands that address (`useStepsAddress`).
 */
export function useStageLanding({ issue, route }: SlotProps): {
  readonly document?: ReactNode;
  readonly instead?: ReactNode;
  readonly outline?: IssueRoute;
} {
  const { hash, search, state } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const landing = useItemLanding(route);
  const opened = useOpenedDocument(issue, route);
  // A rewrite of a document's address writes a later location of it, which keeps the document's
  // way back (`useDocumentState`) and, for a document a chip opened, the chip's record (`carry`).
  const documentState = useDocumentState(issue.key);
  const { carry } = useFollowRecord();
  // The ask or comment an address's `?ask=` or `?comment=` names for the outline to open on. An
  // id written short is resolved as a document's address resolves one, and the address is
  // replaced with the whole id under the same parameter, which names the node
  // (`ArtifactDocument`'s `useAddressedItem`); a whole id reads nothing more. Several items that
  // one id names are the outline's to list. Until the short id's read first answers the outline
  // is not drawn: its own landing, which watches that read's state (`useAddressFallback`), can
  // see the answer a render before this does and replace the address with the item's own
  // (`/comments/<id>`). `queryRead` is that read, and sends nothing of its own.
  const namesItem = address.document === undefined && address.target?.kind === "item";
  const queryItem =
    namesItem && !isItemRoute(route) ? (itemFromSearch(search) ?? undefined) : undefined;
  const owner = { key: issue.key, kind: "issue" } as const;
  const queryLanding = useAddressedItem(owner, queryItem);
  const queryRead = useWholeRouteRead(
    queryItem === undefined ? undefined : { id: queryItem.id, key: issue.key, kind: queryItem.kind }
  );
  // `?mark=` names an ask or a comment by its id alone: a comment when the issue's comments hold
  // that id - or, for an id written short, one starting with it - and an ask otherwise. Only an
  // address that opens its document reads them here (a view's address draws the view), under the
  // key the outline reads them by and kept fresh by events as it keeps them, so it costs no request
  // of its own. A short id is resolved here and written whole under `?mark=`, so the document lands
  // on the item under its whole id; one that names several items lists them over the document.
  // While the comments read stands failed, nothing says whether a whole id is a comment's, so it is
  // taken as an ask, as an id no comment holds is, and the document lands on it where it is one;
  // the comments, once read, decide it again. An id written short waits for them: an ask's lookup
  // of it could name an ask that only shares its first characters.
  const listed = opened === undefined ? undefined : address.documentItem;
  const marked = listed?.kind === "mark" ? listed.id : undefined;
  const comments = useQuery({
    ...issueCommentsQuery(issue.key),
    ...EVENT_FRESH,
    enabled: marked !== undefined,
  });
  const markedItem = markedItemOf(marked, comments.data, comments.isError);
  const markLanding = useAddressedItem(owner, markedItem, "mark");
  const documentItem =
    listed?.kind !== "mark"
      ? listed
      : markedItem === undefined || isIdPrefix(markedItem.id)
        ? undefined
        : markedItem;
  useApprovalFocus(landing);
  useStepsAddress(route);
  useReturnFocus();
  useEscapeOrder({
    documents: address.preset === "documents",
    filter: address.filter,
    issueKey: issue.key,
    opened: opened?.route,
    viewOn: isFilter(address.preset),
  });
  // The outline's place is taken and put back only where the stage draws the outline: no view,
  // no document, and not Documents' list.
  useOutlinePlace(
    opened === undefined && address.preset === "conversation",
    address.target !== undefined
  );
  const queryAnswered = useAnsweredOnce(
    queryRead.prefix === undefined || !queryRead.resolution.isPending
  );
  const askAnswered = useAnsweredOnce(route.kind !== "ask" || landing?.kind !== "pending");
  const rewrite = queryLanding.rewrite ?? (queryAnswered ? markLanding.rewrite : undefined);
  // Before the rewrite moves the router: a document a chip opened is the chip's at the address
  // written in its place too.
  useLayoutEffect(() => {
    if (rewrite !== undefined) carry(rewrite);
  }, [carry, rewrite]);

  // The rewrite replaces the address with the whole id rather than adding to the reader's
  // history, so Back still leaves the page they came from. A view's address keeps what the
  // location carried; a document's keeps its way back to Documents' list in its state
  // (`useDocumentState`) and the record of the follow that drew it (carried above).
  const kept = opened === undefined ? state : documentState;
  if (queryLanding.rewrite !== undefined) {
    return { instead: <Navigate replace state={kept} to={queryLanding.rewrite} /> };
  }
  if (!queryAnswered) return { instead: null };
  if (markLanding.rewrite !== undefined) {
    return { instead: <Navigate replace state={kept} to={markLanding.rewrite} /> };
  }
  // An approval request is no node of the outline, whose own landing would take its address for
  // the document it reviews and replace it there: the address stays the request's, and the
  // outline is drawn at the issue's own address under the header that holds its entry. Until an
  // ask's own read has said whether it is one, the outline is not drawn, so its landing takes
  // none.
  if (landing?.kind === "approval") return { outline: { key: issue.key, kind: "issue" } };
  if (!askAnswered) return { instead: null };
  if (opened === undefined) return {};
  return {
    document: (
      <OpenedDocumentSlot
        artifact={opened.artifact}
        artifactRoute={opened.route}
        highlightTerm={firstHighlightTerm(address.filter)}
        isClosed={issue.closed_at !== null}
        issueKey={issue.key}
        item={documentItem}
        matches={
          markLanding.candidates === undefined || markedItem === undefined
            ? undefined
            : {
                candidates: markLanding.candidates,
                route: { id: markedItem.id, key: issue.key, kind: markedItem.kind },
              }
        }
      />
    ),
  };
}

/** The item `?mark=` names by `marked`, as the issue's `comments` tell it: the comment with that
 *  id - or, for an id written short, one starting with it - and otherwise the ask. While the
 *  comments read stands failed (`readFailed`), a whole id is the ask's and a short one names
 *  nothing yet; before they are read, and where nothing is marked, it names nothing. */
function markedItemOf(
  marked: string | undefined,
  comments: readonly Pick<CommentWithTrees, "id">[] | undefined,
  readFailed: boolean
): { readonly id: string; readonly kind: "ask" | "comment" } | undefined {
  if (marked === undefined) return undefined;
  if (comments === undefined) {
    if (readFailed && !isIdPrefix(marked)) return { id: marked, kind: "ask" };
    return undefined;
  }
  const short = isIdPrefix(marked);
  if (
    comments.some((comment) => comment.id === marked || (short && comment.id.startsWith(marked)))
  ) {
    return { id: marked, kind: "comment" };
  }
  return { id: marked, kind: "ask" };
}

/**
 * The document the address opens (`useStageLanding`'s `document`), with the page's toolbars and
 * diffs. It is an element of its own, so a toolbar an editor publishes as the reader types
 * (`useDocumentToolbars`) draws it alone, and not the stage with the outline and each of its
 * rows, whose editors report through the sink alone for that reason (`useToolbarSink`). Over it,
 * in the document's column, it lists `matches`: the items a `?mark=` id written short names,
 * where it names several, each linked to its own address, with the page's list (`ItemMatches`).
 */
function OpenedDocumentSlot({
  artifact,
  artifactRoute,
  highlightTerm,
  isClosed,
  issueKey,
  item,
  matches,
}: Pick<
  ComponentProps<typeof OpenedDocument>,
  "artifact" | "artifactRoute" | "highlightTerm" | "isClosed" | "issueKey" | "item"
> & { readonly matches: ComponentProps<typeof ItemMatches> | undefined }): ReactNode {
  const openDocument = useOpenDocument(issueKey);
  const { diffs, showDiff, toolbarSink } = useDocumentToolbars();
  const openedId = artifact?.id ?? "";
  return (
    <>
      {matches === undefined ? null : (
        <div className={pageColumn}>
          <ItemMatches {...matches} />
        </div>
      )}
      <OpenedDocument
        artifact={artifact}
        artifactRoute={artifactRoute}
        highlightTerm={highlightTerm}
        isClosed={isClosed}
        issueKey={issueKey}
        item={item}
        onShowDiff={(next) => showDiff(openedId, next)}
        onToolbarChange={toolbarSink(openedId)}
        // A version picked in the document's own editor opens it at that version, which goes back
        // where the document does (`useOpenDocument`).
        onVersionChange={(version) =>
          openDocument(
            buildIssuePath({
              key: issueKey,
              kind: "artifact",
              slug: artifactRoute.slug,
              ...(version === null ? {} : { version }),
            })
          )
        }
        showDiff={diffs.has(openedId)}
      />
    </>
  );
}

/**
 * Keeps the node the reader was last on in a view while the stage turns the view off - by
 * Escape, `t c`, Conversation or Back - and then asks the outline for it, which draws it focused
 * and brings it on screen (R14). Each view's tree sets that node as its rows take the focus
 * (`focused-node.tsx`); the focus leaving a view gives Details the issue back, by the outline's
 * rule (`useReleaseFocus`) or the Decisions view's own, so what is kept is the last node a view
 * set, not what F holds as the view goes. Where the address names a node of its own to land on,
 * the outline lands there instead, and nothing is asked.
 *
 * Where the view set no node of its own, the outline is drawn again at the place the reader left
 * it (`useOutlinePlace`, R1), and the row the reader was on in it - the node F held in the commit
 * the view was drawn in, kept across a switch from one view to another - takes the focus where
 * that place shows it whole; where the reader had scrolled away from it, the first row the place
 * shows whole takes it instead (`focusOnScreen`). So the outline's one tab stop, which a chord
 * back (`t c`) puts the focus on, stands on screen, and nothing moves the page. That node is kept
 * for one turn off; a page opened at a view's address keeps none from before it.
 *
 * It is an element of its own, so a move of the focus draws it alone and not the stage.
 */
export function ViewNodeKeeper({
  lands,
  viewOn,
}: {
  /** Whether the address names a node beside the view for the outline to land on. */
  readonly lands: boolean;
  /** Whether the stage draws a view in the outline's place. */
  readonly viewOn: boolean;
}): null {
  const focused = useFocusedNode();
  const ask = useAskOutline();
  const [focusBranch] = useFocusBranch();
  const kept = useRef<string | undefined>(undefined);
  // The node F held as the view was drawn, until the view goes.
  const before = useRef<string | undefined>(undefined);
  const seen = useRef(focused);
  const wasOn = useRef(viewOn);
  // In the commit that draws the outline, before its own effects take the request.
  useLayoutEffect(() => {
    const from = wasOn.current;
    wasOn.current = viewOn;
    if (from === viewOn) return;
    const own = kept.current;
    const prior = before.current;
    kept.current = undefined;
    before.current = viewOn ? focused?.id : undefined;
    seen.current = focused;
    if (!from || lands) return;
    if (own !== undefined) {
      ask(own, focusBranch);
      return;
    }
    // The stage puts the outline's place back in a layout effect of its own, which runs after
    // this one in the same commit (`useOutlinePlace`): the row is read against that place once
    // the commit is done, before the browser paints and before a chord's frame.
    if (prior !== undefined) queueMicrotask(() => focusOnScreen(prior));
  }, [ask, focusBranch, focused, lands, viewOn]);
  useLayoutEffect(() => {
    if (focused === seen.current) return;
    seen.current = focused;
    if (viewOn && focused !== undefined) kept.current = focused.id;
  }, [focused, viewOn]);
  return null;
}

/**
 * Puts the focus, without scrolling, on a row of `node` in the outline where the page shows it
 * whole, else on the outline's first row that the page shows whole, and on nothing where it
 * shows none (`wholeIn`, against the band the page shows, read once). A row the outline draws
 * already is reached by its own focus, as the outline reaches one (`IssueTree.tsx`'s `reach`), in
 * this task: an ask of the outline goes through two renders, and could come after the frame in
 * which a chord back puts the focus on the outline's tab stop (`useIssueKeymap.ts`'s
 * `reachPart`), which this row then is.
 */
function focusOnScreen(node: string): void {
  const tree = document.querySelector(OUTLINE_TREE);
  if (tree === null) return;
  const band = screenBand();
  for (const rows of [nodeRowSelectorOf(node), "[data-node-row]"]) {
    for (const row of tree.querySelectorAll<HTMLElement>(rows)) {
      if (wholeIn(row, band)) {
        row.focus({ preventScroll: true });
        return;
      }
    }
  }
}

/** What the stage keeps of the first thing a view told it for a following of an address that
 *  names a node (`ViewSlotProps.onAddressDrawn`): that following, and whether the reader had
 *  acted since it began (`ReaderActsWatch`) by then. */
export interface ViewTold {
  readonly following: string;
  readonly reader: boolean;
}

/** The mark the stage sets on the box it draws a view in (`useLandingMarks`), which the box's
 *  take of the focus reads (`ViewStage`), with the values it takes (`LANDING_MARKS`). */
export const ADDRESS_LANDING = "data-address-landing";

/** The values of `ADDRESS_LANDING`: the view has not told the stage yet whether it draws the
 *  node the address names (`undecided`), or told it after the reader's first act since the
 *  address was followed (`acted`). */
export const LANDING_MARKS = { acted: "acted", undecided: "undecided" } as const;

/** What the stage sets on the box beside the `undecided` mark (`useLandingMarks`): the id of
 *  the node the address names, where the address says that id whole (`wholeNodeId`), until the
 *  reader's first act since the address was followed. The box's take reads it
 *  (`isAddressedRow`). */
const ADDRESS_NODE = "data-address-node";

/**
 * The id of the node `target` names where the address says it whole, so that a row can be told
 * to be that node's without the tree: an item's own id, which is its node's, and a block of the
 * document the address names (`blockNodeId`). Undefined for every other target, whose node only
 * the tree tells (`pathToTarget`): a block of no named document is the first node holding that
 * block id, the issue's children are their first row, and an ask indexed from a block is that
 * block's node, which no row carries the ask's id on.
 */
function wholeNodeId(target: AddressTarget | undefined): string | undefined {
  if (target?.kind === "item") return target.id;
  if (target?.kind === "block" && target.document !== undefined) {
    return blockNodeId(target.document, target.id);
  }
  return undefined;
}

/** The mark the stage sets on the view's box for an address that names `target`, by what the view
 *  told it of `following` (`told`): none for an address that names no node; `undecided` until the
 *  view has told it; `acted` where it told it after the reader's first act; and none where it told
 *  it before. */
function landingMark(
  target: AddressTarget | undefined,
  following: string,
  told: ViewTold | undefined
): (typeof LANDING_MARKS)[keyof typeof LANDING_MARKS] | undefined {
  if (target === undefined) return undefined;
  if (told?.following !== following) return LANDING_MARKS.undecided;
  return told.reader ? LANDING_MARKS.acted : undefined;
}

/**
 * An address that names a node moves the focus once, onto where it lands (the parts'
 * decision 413): the row the view draws for the node, the outline's row drawn in the view's place,
 * the line there that the issue holds none of it, or a failed read's Retry. Where the view takes
 * the focus on its tab stop as it draws its rows (`ViewStage`), before every read it needs has
 * settled and it can say whether it draws the node, the focus moved first to the view's first
 * row, then to the outline drawn in its place, then to the line drawn in the outline's place. So
 * from the following's start until the view has told the stage what it draws (`told`), the stage
 * marks the box it draws the view in (`box`) undecided, and the box's take of the focus gives
 * none to a row meanwhile, but to the row of the node the address names (`isAddressedRow`): its
 * focus is the landing itself, which the view takes at once as it draws that row its tab stop,
 * as a comment the Spec view draws while the statements' reads are out. Told after the reader's
 * first act since the address was followed (`acts`), it marks the box `acted`: the landing moves
 * nothing then, as the view's own landing on its row does nothing after such an act, and the
 * named row is no landing from that act on either. The marks are set in the commit that draws
 * the view, before the box's take runs, and read again as they change. An address that names no
 * node (`target`) leaves the box unmarked, so the view's tab stop takes the focus as its rows
 * are drawn.
 */
export function useLandingMarks(
  box: RefObject<HTMLElement | null>,
  target: AddressTarget | undefined,
  following: string,
  told: ViewTold | undefined,
  acts: RefObject<AbortController | undefined>
): void {
  const mark = landingMark(target, following, told);
  const node = mark === LANDING_MARKS.undecided ? wholeNodeId(target) : undefined;
  // At every commit of the stage, so a box drawn anew for another view takes the marks too. A mark
  // that stands is not set again: each set is a change the box's take observes (`ViewStage`).
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    if (mark === undefined) element.removeAttribute(ADDRESS_LANDING);
    else if (element.getAttribute(ADDRESS_LANDING) !== mark) {
      element.setAttribute(ADDRESS_LANDING, mark);
    }
    // The following's watch of the reader's acts (`ReaderActsWatch`), which the stage draws and
    // which starts it in a layout effect of the same commit, before this one: an act ends it,
    // and the node's mark with it, though the act draws nothing.
    const watched = acts.current;
    if (node === undefined || watched === undefined || watched.signal.aborted) {
      element.removeAttribute(ADDRESS_NODE);
      return;
    }
    element.setAttribute(ADDRESS_NODE, node);
    const acted = () => element.removeAttribute(ADDRESS_NODE);
    watched.signal.addEventListener("abort", acted);
    return () => watched.signal.removeEventListener("abort", acted);
  });
}

/** Whether `row`, the tab-stop row of the view drawn in `box`, is the row of the node the address
 *  names while the stage marks the box undecided and the reader has not acted since the address
 *  was followed (`useLandingMarks`): its focus is then the landing itself, the one move. */
export function isAddressedRow(box: HTMLElement, row: Element): boolean {
  const node = box.getAttribute(ADDRESS_NODE);
  return node !== null && row.matches(nodeRowSelectorOf(node));
}

/** An approval request's own address puts the focus on the approval the header draws for the
 *  document it reviews, since the outline draws no node for it (`useItemLanding`'s `approval`,
 *  R20). It runs once the request is resolved, and again only for another landing: after that
 *  the focus is the reader's. */
function useApprovalFocus(landing: ItemLanding | undefined): void {
  const approvalOf = landing?.kind === "approval" ? landing.artifactId : undefined;
  useEffect(() => {
    if (approvalOf === undefined) return;
    document
      .querySelector<HTMLElement>(`[data-approval-artifact="${CSS.escape(approvalOf)}"]`)
      ?.focus();
  }, [approvalOf]);
}

/**
 * Whether `answered` has held at any render since the address was followed (`useFollowing`): a
 * read the stage waits for has answered once. A later run of that read - a Retry, or a failed
 * read asked again as the outline mounts, which sets it back to pending - holds nothing back,
 * so what the outline drew for its answer stays drawn while it runs.
 */
function useAnsweredOnce(answered: boolean): boolean {
  const following = useFollowing();
  const [answeredIn, setAnsweredIn] = useState<string | undefined>(undefined);
  if (answered && answeredIn !== following) setAnsweredIn(following);
  return answered || answeredIn === following;
}

/** How many frames `/steps` waits, once Details has had two to open, for the history to bring
 *  where it lands that address into Details' view: about two seconds, the history's first reads
 *  on a cold load. */
const STEPS_FRAMES = 120;

/** The history, which Details alone draws (`IssueHistory.tsx`). */
const HISTORY = '[data-testid="issue-history"]';

/** The history's list of entries, which it draws once the runs of the issue's steps have
 *  answered (`IssueHistory.tsx`'s `listDrawn`). */
const HISTORY_LIST = `${HISTORY} ol[aria-label="${CONTROL_LABELS.history_list}"]`;

/** The entry of the newest run of the issue's steps, which `/steps` names (`history-runs.ts`'
 *  `addressedEntry`): the first run's entry of the history's list, which draws its entries newest
 *  first, each run's under its record's id (`history-entries.tsx`' `Entry`). */
const NEWEST_RUN = `${HISTORY_LIST} [data-history-day] > ol > [data-step-run]`;

/** The history's heading, where the history lands `/steps` where no run is read. */
const HISTORY_HEADING = `${HISTORY} > h2`;

/** Whether `element` is drawn with its top in the view of the box it scrolls in, or of the window
 *  where no box scrolls it: where the history's landing brings it (`history-landing.ts`'
 *  `landEntry`, `landHeading`). */
function topInView(element: HTMLElement): boolean {
  const box = scrollingAncestor(element);
  const view = box === null ? { bottom: window.innerHeight, top: 0 } : box.getBoundingClientRect();
  const { top } = element.getBoundingClientRect();
  return element.getClientRects().length > 0 && top >= view.top - 1 && top < view.bottom;
}

/**
 * Puts the focus, with no scroll, where the history in Details lands `/steps`
 * (`history-landing.ts`' `useHistoryLandings`), once it has brought it into Details' view: on the
 * newest run's entry - its first control, or the entry itself where it holds none, which takes a
 * focus and names its run, as Show more hands the focus to an entry (`IssueHistory.tsx`) - or, where
 * the list the history draws once the runs have answered holds no run, on its heading. `left`
 * frames are waited for that, and no more once `landing` ends; a page that never brings either
 * there leaves the focus where it was.
 */
function reachSteps(left: number, landing: AbortSignal): void {
  if (landing.aborted) return;
  const run = document.querySelector<HTMLElement>(NEWEST_RUN);
  const target =
    run ??
    (document.querySelector(HISTORY_LIST) === null
      ? null
      : document.querySelector<HTMLElement>(HISTORY_HEADING));
  if (target === null || !topInView(target)) {
    if (left > 0) requestAnimationFrame(() => reachSteps(left - 1, landing));
    return;
  }
  (run?.querySelector<HTMLElement>(ENTRY_CONTROLS) ?? target).focus({ preventScroll: true });
}

/**
 * `/steps`, the address of today's Steps tab, opens Details at the issue's steps (part N's R6),
 * which are the runs in its history (`history-runs.ts`): Details opens and its history brings
 * the newest run into Details' view, or its heading where no run is read (`details-more.tsx`'s
 * `DetailsHistory`), and this puts the focus there once it has, as `/collaborators` puts it on
 * that row's control (`reachSteps`). It scrolls and holds nothing of its own: the history's
 * landing and its anchor do. The focus is put once per arrival at the address, which is one
 * following of it (`useFollowing`), so a focus the reader moves stays where they put it until they
 * arrive again - by `t e`, which opens that address (`useIssueKeymap.ts`), or by Back to it from
 * another address. The wait starts two frames on, as `useOpenDetailsAt` waits, for the drawer
 * gives the focus to its own Close as it opens, and it ends where the following does, and with
 * the page.
 */
export function useStepsAddress(route: IssueRoute): void {
  const following = useFollowing();
  const steps = route.kind === "steps";
  const reachedFor = useRef<string | undefined>(undefined);
  const landing = useRef<AbortController | undefined>(undefined);
  useEffect(() => {
    if (!steps) {
      if (reachedFor.current !== following) reachedFor.current = undefined;
      landing.current?.abort();
      return;
    }
    if (reachedFor.current === following) return;
    reachedFor.current = following;
    landing.current?.abort();
    const own = new AbortController();
    landing.current = own;
    requestAnimationFrame(() => requestAnimationFrame(() => reachSteps(STEPS_FRAMES, own.signal)));
  }, [following, steps]);
  useEffect(() => () => landing.current?.abort(), []);
}

/**
 * Keeps the outline's scroll place across a round trip through a view or a document (R1, the
 * plan's ST-5). The place is recorded on each scroll while the outline is drawn, for the
 * following it is drawn in (`useFollowing`), and kept while a view or a document is drawn in its
 * place. When the outline is drawn again it is put back before the browser paints: by Back, the
 * place of the following Back returns to; by Conversation, `t c` or Escape off a view - each an
 * address of the outline that names no node - or by the way back of a document a chip opened, to
 * the address the chip was pressed at (`document-address.ts`' `escapeWayBack`), the outline's last
 * place. A new address that names a node, a link to it, puts nothing back: it lands by its own
 * rules (`slots/body.tsx`). A scroll the browser makes as a shorter view clamps the page lands
 * after that view is drawn, so it is never the outline's. The box that scrolls the outline is the
 * page, whose scroll the window hears, so the place is read and put back against the page:
 * `whereTheReaderIs(null)` and `putTheBoxAt(null, …)`, which records the scroll that puts it
 * back as the page's own.
 */
function useOutlinePlace(drawn: boolean, namesNode: boolean): void {
  const { pathname, search } = useLocation();
  const following = useFollowing();
  const move = useNavigationType();
  // The address as the way back of a document a chip opened writes it, its fragment aside.
  const address = `${pathname}${search}`;
  const places = useRef(new Map<string, number>());
  const last = useRef<{ readonly address: string; readonly top: number } | undefined>(undefined);
  const now = useRef({ address, drawn, following });
  useEffect(() => {
    const record = () => {
      const { address, drawn, following } = now.current;
      if (!drawn) return;
      const top = whereTheReaderIs(null);
      places.current.set(following, top);
      last.current = { address, top };
    };
    window.addEventListener("scroll", record, { passive: true });
    return () => window.removeEventListener("scroll", record);
  }, []);
  useLayoutEffect(() => {
    const wasDrawn = now.current.drawn;
    now.current = { address, drawn, following };
    if (wasDrawn || !drawn) return;
    const returned = move === "POP" ? places.current.get(following) : undefined;
    const outline =
      last.current !== undefined && (!namesNode || last.current.address === address)
        ? last.current.top
        : undefined;
    const top = returned ?? outline;
    if (top !== undefined) putTheBoxAt(null, top);
  }, [address, drawn, following, move, namesNode]);
}
