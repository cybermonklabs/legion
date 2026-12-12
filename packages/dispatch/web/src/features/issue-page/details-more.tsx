import {
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { UNSAFE_NavigationContext, useLocation, useNavigate } from "react-router-dom";

import { primarySpec } from "../../api/issue-cache";
import type { IssueDetails, UserState } from "../../api/types";
import { useDelayedFocus } from "../../components/reader-acts";
import {
  moveTheBox,
  nearestScroll,
  placeInView,
  placingPort,
  whereTheReaderIs,
} from "../doc/readers-place";
import { ISSUE_SIDEBAR_SELECTOR, sidebarRowSelector } from "../issue/IssueSidebar";
import { stateForIssue } from "../issue/pins";
import { buildIssuePath, type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { useKeymap } from "../shell/keymap";
import { focusIsLoose, isPageMainFocus } from "../shell/roving";
import { PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import { claimBox, overlaps, ownScrollMark, rewatch, watchedIn } from "../shell/ViewportAnchor";
import { outlineItemRoute, useAddressFallback, useAddressTarget } from "./address-target";
import { FocusedNodeFacts } from "./FocusedNodeFacts";
import { type FocusedNode, useFocusedNode } from "./focused-node";
import { useHandoffFold } from "./HistoryHandoff";
import { HistoryNewest } from "./HistoryNewest";
import {
  type AddressedHistory,
  type AddressedTurn,
  HISTORY_HEADING_LANDED_EVENT,
} from "./history-landing";
import { IssueHistory } from "./IssueHistory";
import { type IssueAddress, issueAddress } from "./issue-address";
import { LegionBlock, LegionRunsFollower } from "./LegionBlock";
import { useMarginDrawer } from "./margin-slot";
import { useOutlineReads } from "./outline-reads";
import { PROPERTY_LABELS } from "./page-structure";
import { CONTROL_LABELS, issueStatusWord } from "./page-words";
import { useFollowingReaderActs } from "./reader-acts";
import { scrollingAncestor } from "./scroll-box";
import { openSidebarFold } from "./sidebar-reach";
import { useFollowing } from "./slots/following";
import { firstUsableIn } from "./usable-control";

/** What each of Details' three places below is handed: the issue as the details slot reads it,
 *  and the reader's own state of every issue. */
export interface DetailsMoreProps {
  readonly issue: IssueDetails;
  readonly state: UserState | undefined;
}

/** The history in Details (`IssueHistory.tsx`), which `t v` puts the focus in. */
const HISTORY = '[data-testid="issue-history"]';

/** How many frames a key or an address waits for Details to draw what it opened before it gives
 *  up on reaching it, as the view row's chords wait (`useIssueKeymap.ts`). */
const DRAWING_FRAMES = 20;

/** How many frames past the two `t o` and its address take to focus the row's control
 *  (`reachControlInSidebar`) the hold of the landed place waits for that focus before it holds
 *  nothing. */
const FOCUS_FRAMES = 4;

/** The collaborators' row of the sidebar, as `onceInDetails` names it: that helper looks inside
 *  the sidebar already. */
const COLLABORATORS_ROW_IN_SIDEBAR = sidebarRowSelector(PROPERTY_LABELS.collaborators);
/** The same row on the page, which `t o` and its address reach. */
const COLLABORATORS_ROW = `${ISSUE_SIDEBAR_SELECTOR} ${COLLABORATORS_ROW_IN_SIDEBAR}`;

/** The history inside the sidebar, which `t v` puts the focus on. */
const HISTORY_IN_DETAILS = `${ISSUE_SIDEBAR_SELECTOR} ${HISTORY}`;

/**
 * The facts of the row the reader's focus is on, between Details' sections and Pinned, with the
 * controls today's cards had for it and what
 * references it. Until the outline gives a row the focus, and whenever the reader is on no row,
 * the focus is the issue, so the facts are the issue's own: its kind, its title and its status.
 */
export function DetailsFocusedNode({ issue, state }: DetailsMoreProps): ReactNode {
  const focusedNode = useFocusedNode();
  const node: FocusedNode = focusedNode ?? {
    id: issue.key,
    state: issueStatusWord(issue.status),
    text: issue.title,
    type: "issue",
  };
  return (
    <FocusedNodeFacts
      isClosed={issue.closed_at !== null}
      issueKey={issue.key}
      issueTitle={issue.title}
      node={node}
      state={state}
    />
  );
}

/**
 * The issue's history, the sidebar's History group, and the addresses and keys that reach it.
 *
 * `/issues/<key>/activity`, and the address of a turn of a thread the history holds, draw the
 * whole history - its heading brought into view, or that turn marked, drawn and brought into
 * view; a handoff's page address, `/issues/<key>/handoffs/<id>`, draws it at the entry that
 * holds that handoff, marked, with the handoff open (`useHandoffFold`), and `/issues/<key>/steps`
 * at the newest run (`IssueHistory`'s `addressed`); `/issues/<key>/collaborators` reaches the
 * collaborators' row of the People group, which opens its own list at that address
 * (`IssueSidebarGroups`' `CollaboratorsValue`). Each address acts once per following of it
 * (`useFollowing`). The group is drawn for the life of the page, so it keeps the following it
 * last acted for, the reader's read mark for the visit, which the history is handed, and the
 * handoffs they folded. `t v` and `t o` open `/activity` and `/collaborators` and put the focus
 * in what they reach.
 *
 * Until the reader asks for the whole history, or an address draws it, the group draws the
 * three newest events (`HistoryNewest`), so a load that asks for neither costs no read of the
 * history's log. Whether an item's address names a turn of a thread the history holds is the
 * outline's own landing's answer (`AddressedHistoryTurn`), so the history draws at that turn
 * exactly when the outline lands on the turn's nearest drawn ancestor and says there that the
 * thread is in the history.
 *
 * Directly above the whole history stands the Legion block (`LegionBlock`), drawn with it,
 * beside the one part that reads the issue's runs again as their revision moves
 * (`LegionRunsFollower`): the two observe one live view of the issue's Legion state, so the
 * whole history drawn holds one subscription of it and the three newest events hold none.
 */
export function DetailsHistory({ issue, state }: DetailsMoreProps): ReactNode {
  const location = useLocation();
  const { hash, pathname, search } = location;
  const following = useFollowing();
  const navigate = useNavigate();
  const { navigator } = useContext(UNSAFE_NavigationContext);
  const route = parseIssuePath(pathname);
  const addressed =
    route === undefined ? undefined : issueAddress(route, search, hash, primarySpec(issue)?.slug);
  // An address naming an ask, a comment or a message of the outline, and opening no document:
  // the one address the outline's landing can take for a turn of the history.
  const namesItem =
    route !== undefined &&
    addressed !== undefined &&
    outlineItemRoute(route, search, addressed) !== undefined;
  // A turn of a thread the history holds (`agents-only.ts`) is no row of the outline: it is an
  // entry of the history, which Details opens at, with the turn marked and brought into view once
  // for each following of its address. The turn is the one `AddressedHistoryTurn` told for the
  // following the reader is at; until it tells, the one it told for the following before - at
  // another address, maybe a row's, or at this one under another fragment or key - is no answer
  // here.
  const [turn, setTurn] = useState<AddressedTurn | undefined>(undefined);
  const item = namesItem && turn?.following === following ? turn : undefined;
  const turnId = item?.id;
  // A handoff's page address and `/steps` name a place in the history: the entry that holds the
  // handoff, or the newest run, for the following of the address the reader is at.
  const handoff: Extract<AddressedHistory, { kind: "handoff" }> | undefined =
    route?.kind === "handoff" ? { following, id: route.handoffId, kind: "handoff" } : undefined;
  const inHistory: AddressedHistory | undefined =
    handoff ?? (route?.kind === "steps" ? { following, kind: "steps" } : undefined);
  const opensHistory = route?.kind === "activity" || inHistory !== undefined || item !== undefined;
  const opensCollaborators = route?.kind === "collaborators";
  const opensPanel = opensCollaborators || opensHistory;
  // Properties stay in the approved sidebar; the margin drawer holds document threads only.
  const drawsSidebar = useMarginDrawer() !== undefined;
  const preparePlaceHold = useLandedPlaceHold(drawsSidebar);
  const addressActs = useFollowingReaderActs();
  const watchAddress = useDelayedFocus();
  const watchChord = useDelayedFocus();
  const reachedFor = useRef<string | undefined>(undefined);
  const addressWait = useRef<AbortController | undefined>(undefined);
  const commandedAddress = useRef<
    { readonly source: typeof location; readonly address: string } | undefined
  >(undefined);
  useLayoutEffect(
    () => () => {
      addressWait.current?.abort();
      if (reachedFor.current === following) reachedFor.current = undefined;
    },
    [following]
  );
  useLayoutEffect(() => {
    if (reachedFor.current === following) return;
    reachedFor.current = opensPanel ? following : undefined;
    const command = commandedAddress.current;
    if (command !== undefined && command.source !== location) {
      commandedAddress.current = undefined;
      if (command.address === `${pathname}${search}${hash}`) return;
    }
    if (!opensPanel) return;
    const landing = watchAddress(
      (into) =>
        isPageMainFocus(into) ||
        detailsDestination(into, opensCollaborators ? COLLABORATORS_ROW : HISTORY_IN_DETAILS),
      addressActs.current?.signal
    );
    const waiting = new AbortController();
    addressWait.current = waiting;
    if (opensCollaborators) {
      const landed = preparePlaceHold(COLLABORATORS_ROW, FOCUS_FRAMES, landing);
      requestAnimationFrame(() => reachControlInSidebar(COLLABORATORS_ROW, landing, landed));
    }
    // `/activity` puts no focus in the history and starts no hold of its place, as `t v` does: a
    // hold claims the history's scroll box, and while it stands the box's anchor keeps no place
    // as entries arrive. The history's heading lands itself, once per following and not on Back
    // (`useHistoryLandings`).
    if (!landing.signal.aborted) openSidebarFold();
    if (turnId !== undefined) {
      const entry = `${ISSUE_SIDEBAR_SELECTOR} [data-history-item="${CSS.escape(turnId)}"]`;
      requestAnimationFrame(() =>
        onceInDetails(
          entry,
          (found) => placeInView(found, { block: "nearest" }),
          DRAWING_FRAMES,
          waiting
        )
      );
    }
  }, [
    addressActs,
    following,
    hash,
    preparePlaceHold,
    location,
    opensCollaborators,
    opensPanel,
    pathname,
    search,
    turnId,
    watchAddress,
  ]);
  // An opened history stays open; only the focus permission expires at a reader act.
  const [showAll, setShowAll] = useState(false);
  const drawsHistory = showAll || opensHistory;
  useEffect(() => {
    if (opensHistory) setShowAll(true);
  }, [opensHistory]);
  // The reader's read mark for this visit, where the history draws the line that says what is
  // new: where it stood when the history first drew for this issue, and lower once it has
  // been moved back elsewhere, never higher. It is held here and not in the history, which is
  // not drawn while Details is shut, so a close and an open of Details keep the line where the
  // reader found it, however far the mark moved on in between.
  const lastReadSeq = stateForIssue(state, issue.key).last_read_seq;
  const visitMark = useRef<{ readonly issue: string; readonly seq: number } | undefined>(undefined);
  const held = visitMark.current?.issue === issue.key ? visitMark.current : undefined;
  if (state !== undefined && (held === undefined ? drawsHistory : lastReadSeq < held.seq)) {
    visitMark.current = { issue: issue.key, seq: lastReadSeq };
  }
  // The handoffs the reader folded on this issue's page, held beside the visit's read mark for
  // the same reason: the history is not drawn while Details is shut, so a fold held there would
  // not outlive a close and an open (the plan's D12). A handoff's page address opens its handoff
  // once for each following.
  const fold = useHandoffFold(issue.key, handoff);
  useKeymap("issue", [
    // Each chord opens its address and reaches its group in the sidebar, as the view chords
    // reach their view.
    {
      effect: "moves the reader",
      id: "tab-activity",
      keys: "t v",
      label: CONTROL_LABELS.open_history,
      run: () => {
        const landing = watchChord((into) => detailsDestination(into, HISTORY_IN_DETAILS));
        const landed = preparePlaceHold(HISTORY_IN_DETAILS, DRAWING_FRAMES, landing);
        const address = buildIssuePath({ key: issue.key, kind: "activity" });
        commandedAddress.current = { source: location, address: navigator.createHref(address) };
        navigate(address);
        openSidebarFold();
        requestAnimationFrame(() => reachInDetails(HISTORY_IN_DETAILS, landing, landed));
      },
    },
    {
      effect: "moves the reader",
      id: "tab-collaborators",
      keys: "t o",
      label: CONTROL_LABELS.open_collaborators,
      run: () => {
        const landing = watchChord((into) => detailsDestination(into, COLLABORATORS_ROW));
        const landed = preparePlaceHold(COLLABORATORS_ROW, FOCUS_FRAMES, landing);
        const address = buildIssuePath({ key: issue.key, kind: "collaborators" });
        commandedAddress.current = { source: location, address: navigator.createHref(address) };
        navigate(address);
        openSidebarFold();
        requestAnimationFrame(() => reachControlInSidebar(COLLABORATORS_ROW, landing, landed));
      },
    },
  ]);
  return (
    <>
      {namesItem ? (
        <AddressedHistoryTurn
          address={addressed}
          issue={issue}
          onTurn={setTurn}
          route={route}
          search={search}
        />
      ) : null}
      {drawsHistory ? (
        <>
          <LegionBlock issueKey={issue.key} />
          <LegionRunsFollower issueKey={issue.key} />
          <IssueHistory
            activityFollowing={route?.kind === "activity" ? following : undefined}
            acts={addressActs}
            addressed={inHistory}
            fold={fold}
            issue={issue}
            item={item}
            open
            state={state}
            visitMark={visitMark.current?.issue === issue.key ? visitMark.current.seq : lastReadSeq}
          />
        </>
      ) : (
        <HistoryNewest fold={fold} issue={issue} onShowAll={() => setShowAll(true)} state={state} />
      )}
    </>
  );
}

/**
 * Tells `onTurn` the turn of a thread the history holds that `address` names, for the
 * following the reader is at (`useFollowing`), as the outline lands on it: the outline's own
 * decision (`address-target.ts`'s `useAddressFallback`, its `agents-only` kind), over the tree
 * and the reads `slots/body.tsx` hands it (`useOutlineReads`), so it is told once every read the
 * tree is built from has answered, as the outline lands on the turn's nearest drawn ancestor, and
 * taken back as the outline lets go of it. Those reads are the outline's own, under its keys and
 * with its freshness, so this costs no request of its own.
 *
 * Drawn only while the address names an ask, a comment or a message of the outline, the only
 * address that can name such a turn, so the tree is built here only then. It draws nothing.
 */
function AddressedHistoryTurn({
  address,
  issue,
  onTurn,
  route,
  search,
}: {
  address: IssueAddress;
  issue: IssueDetails;
  onTurn: (turn: AddressedTurn | undefined) => void;
  route: IssueRoute;
  search: string;
}): null {
  const following = useFollowing();
  const { reads, readsHeld, root } = useOutlineReads(issue);
  const { reveal } = useAddressTarget(root, address);
  const fallback = useAddressFallback({
    address,
    issue,
    reads,
    readsHeld,
    reveal,
    root,
    route,
    search,
  });
  const id = fallback?.kind === "agents-only" ? fallback.id : undefined;
  useEffect(() => {
    if (id === undefined) return;
    onTurn({ following, id });
    return () => onTurn(undefined);
  }, [following, id, onTurn]);
  return null;
}

/**
 * Runs `then` with what a Details-scoped `selector` names once it is mounted; normally it must
 * also be drawn, but an address can first reveal a row inside a closed section or drawer.
 * The selector includes its `aside`. A page that never mounts it runs nothing.
 */
function onceInDetails(
  selector: string,
  then: (found: HTMLElement) => void,
  left = DRAWING_FRAMES,
  landing?: AbortController,
  drawn = true
): void {
  if (landing?.signal.aborted === true) return;
  const found = document.querySelector<HTMLElement>(selector);
  if (found === null || (drawn && found.closest("[hidden]") !== null)) {
    if (left > 0)
      requestAnimationFrame(() => onceInDetails(selector, then, left - 1, landing, drawn));
    else landing?.abort();
    return;
  }
  then(found);
}

/** Puts the focus on what `selector` names inside Details, once Details has drawn it; a page
 *  that never draws it leaves the focus where it was. */
function reachInDetails(selector: string, landing: AbortController, landed: () => void): void {
  onceInDetails(
    selector,
    (found) => {
      landing.abort();
      found.focus({ preventScroll: true });
      placeInView(found, { block: "nearest" });
      landed();
    },
    DRAWING_FRAMES,
    landing
  );
}

/** Only this request's destination preserves its original focus permission. */
function detailsDestination(into: Node, target: string): boolean {
  return into instanceof Element && into.closest(target) !== null;
}

/** Puts the focus on the first control of the sidebar's row `selector` names, and brings the row
 *  into view. The caller waits one frame after opening the fold; the next frame below lets its
 *  portalled controls mount. The same landing watch covers both frames, so a reader act between
 *  them cancels the focus and scroll together. */
function reachControlInSidebar(
  selector: string,
  landing: AbortController,
  landed: () => void
): void {
  if (landing.signal.aborted) return;
  requestAnimationFrame(() =>
    onceInDetails(
      selector,
      (found) => {
        landing.abort();
        placeInView(found, { block: "nearest" });
        firstUsableIn(found)?.focus({ preventScroll: true });
        landed();
      },
      DRAWING_FRAMES,
      landing
    )
  );
}

/**
 * Prepares the hold of the place a key or an address reaches in the sidebar. Observation starts
 * before navigation or the history's effects can land its cached heading. The request's abort
 * ends that observation, and the returned callback passes the captured heading to the hold once
 * focus lands. A new request or unmount releases the observation or hold already running.
 * Pages without a sidebar keep no place.
 */
function useLandedPlaceHold(
  drawsSidebar: boolean
): (target: string, frames: number, landing: AbortController) => () => void {
  const release = useRef<(() => void) | undefined>(undefined);
  useEffect(() => () => release.current?.(), []);
  return useCallback(
    (target: string, frames: number, landing: AbortController) => {
      release.current?.();
      let heading: Element | undefined;
      const noteLanding = (event: Event) => {
        if (event.target instanceof Element) heading = event.target;
      };
      const stopObserving = () => {
        document.removeEventListener(HISTORY_HEADING_LANDED_EVENT, noteLanding);
        landing.signal.removeEventListener("abort", stopObserving);
      };
      if (drawsSidebar && !landing.signal.aborted) {
        document.addEventListener(HISTORY_HEADING_LANDED_EVENT, noteLanding);
        landing.signal.addEventListener("abort", stopObserving, { once: true });
      }
      release.current = stopObserving;
      return () => {
        stopObserving();
        release.current = drawsSidebar ? holdLandedPlace(target, frames, heading) : undefined;
      };
    },
    [drawsSidebar]
  );
}

/**
 * Keeps the focus a key or an address put in Details where it landed in Details' view: the
 * Collaborators control, which `t o` and its address focus two frames after they bring its row
 * into view (`reachControlInSidebar`), and the history, which `t v` focuses once Details draws
 * it. A row above it that reads what it shows - Blocked by, which reads each issue it names
 * (`IssueKeyList`) - grows when that read lands, after the focus, and would push the
 * focused element down, out of the view where the reader sees the focus; a focused element
 * keeps its own place, as the CSS scroll-anchoring spec takes the focused element first.
 * So once the focus is inside `target` - up to `frames` frames are waited for it, and nothing is
 * held if it never gets there - each change of height of the content of Details' scrolling box
 * around the focused element, at every depth (`watchedIn`), scrolls the box by as far as the
 * focused element then stands from the top kept. That top is measured afresh each time, so a move
 * anything else made, the browser's own scroll anchoring among them, is made good rather than
 * added to.
 *
 * The opener brings the control's whole row into the view, not the control itself: a row taller
 * than the view - the collaborators' row with its list open - that the box comes to from below,
 * once the reader has read far down Details, shows its foot, and the control at its head stays
 * above the view. So as the focus lands, a focused element no taller than the view and not wholly
 * in it is brought into it first, by the least scroll that shows it whole (`nearest`). An element
 * taller than the view, as the history `t v` focuses, is left where it is: its heading's own
 * landing places it (below). Where that landing already fired before the focus arrived and a row
 * above the history changed height in between, the hold brings the heading back to the top of
 * Details' box. That scroll is the hold's own, and the hold claims the box before its event is
 * raised, so neither the hold nor the history's anchor takes it for the reader's.
 *
 * The top kept is where the reader last saw the element: where the focus found it, once brought
 * into the view, and again where each scroll of the box the hold did not make itself left it -
 * the reader's wheel, a key, a drag, the browser's own anchoring. The hold tells its own scroll
 * from those by a mark of its own, built by the same rule as the history's anchor's
 * (`ownScrollMark`), since both scroll Details' box and the event of one's scroll can reach the
 * other. While a scroll has left the element wholly outside the view, the hold yields: it
 * corrects nothing, so whatever keeps the rows in view keeps them - the browser's own anchoring,
 * or the history's anchor where it keeps a place - and a scroll that brings the element back into
 * the view takes it as the place again.
 *
 * One keeper keeps Details' box at a time. While the hold keeps a top, it claims the box
 * (`claimBox`): the history's anchor lets its own place there go, keeps none and moves the box for
 * nothing, so no change of height is made good toward two places, the focused element's and an
 * entry of the history's. The hold gives the box back as it yields and as it ends, and the
 * anchor keeps places again by its own rules from the next one it records: an act of the
 * reader's, the history's own `keepRow`, a scroll.
 *
 * The reader's act that takes the box back, as `ViewportAnchor`'s `takeBox` states, ends the
 * hold, and its claim with it (`claimBox`'s `end`), and the history's anchor keeps the entry that
 * act names from then on. So a new event above the reader's entry, or an entry above it that
 * grows, leaves that entry where the reader sees it, where the hold of the history's top would
 * keep the heading and let the entry move.
 *
 * One move is the place the key asked for rather than one to make good: `t v` often reaches the
 * history while its list is still the loading line, at the end of what Details holds, and once
 * the list is drawn the history's own landing brings its heading to the top of Details' view
 * (`IssueHistory.tsx`). The heading says so with an event that bubbles through the focused
 * history (`HISTORY_HEADING_LANDED_EVENT`), and the top kept from then on is the one that landing
 * left.
 *
 * The hold lasts while the focus stays on the element and the reader names no place in the
 * history: a key, a press, the wheel or a touch that leaves the focus there and names none leaves
 * the hold on. The focus leaving the element ends it, and so do the reader's act that names a
 * place in the history and (`useLandedPlaceHold`) Details closing, the page going and the next
 * landing. Returns what ends the hold.
 */
function holdLandedPlace(target: string, frames: number, landed: Element | undefined): () => void {
  let frame = 0;
  let stop: (() => void) | undefined;
  // Keep observing while the hold waits for focus, starting with the heading captured before
  // navigation. A cached heading can land before this hold starts, and a row above the history
  // can change height before `findFocus` runs two frames later.
  const noteLanding = (event: Event) => {
    if (event.target instanceof Element) landed = event.target;
  };
  document.addEventListener(HISTORY_HEADING_LANDED_EVENT, noteLanding);
  function release(): void {
    cancelAnimationFrame(frame);
    document.removeEventListener(HISTORY_HEADING_LANDED_EVENT, noteLanding);
    stop?.();
    stop = undefined;
  }
  const findFocus = (left: number): void => {
    const control = document.activeElement;
    const focused =
      control instanceof HTMLElement && document.querySelector(target)?.contains(control) === true;
    if (!focused && left > 0) {
      frame = requestAnimationFrame(() => findFocus(left - 1));
      return;
    }
    // The wait ends here, with the focus found or not, and its watch of the landings with it.
    document.removeEventListener(HISTORY_HEADING_LANDED_EVENT, noteLanding);
    if (!focused) return;
    // The box that scrolls the control: the sidebar keeps no scroller of its own, so on the
    // new issue page it is the page's, which is the box the history's anchor scrolls too
    // (`scrollingAncestor`, the same rule). `null` is the page there, as it is for every other
    // reader of a box in this file: its view is the window's, it is moved by `moveTheBox`'s own
    // `window.scrollBy`, its scroll is the window's event, and its claim is keyed on the page's
    // root, which the anchor hears under the same name (`claimedElement`).
    const scroller = scrollingAncestor(control);
    const viewOf = () => scroller?.getBoundingClientRect() ?? placingPort(null);
    const claimed = scroller ?? document.documentElement;
    // The control's top as the place to keep, or null while it lies wholly outside the view; and
    // the claim of the box (`claimBox`) while a top is kept, which the history's anchor ends, and
    // the hold with it, as the reader takes the box back (`takeBox`).
    let kept: number | null = null;
    let claim: (() => void) | undefined;
    const keepTop = () => {
      const at = control.getBoundingClientRect();
      kept = overlaps(at, viewOf()) ? at.top : null;
      if (kept !== null) {
        claim ??= claimBox(claimed, release);
        return;
      }
      claim?.();
      claim = undefined;
    };
    // The hold moves Details' box alone, never the page under it, and marks each move its own.
    // Where the page is that box it moves the page, which is then the one box there is.
    const own = ownScrollMark();
    const scrollOwn = (by: number) => {
      const before = whereTheReaderIs(scroller);
      moveTheBox(scroller, by);
      own.move(before, whereTheReaderIs(scroller));
    };
    // Where the focused control holds a heading that landed before `findFocus` ran - the
    // history's, which `t v` focuses - that heading is brought back to the top of Details' box
    // whatever the section's height: a row above the history can shrink or grow in that window
    // and pull the heading off the top, and the section is taller than the view so
    // `nearestScroll` would leave it there. Every other control no taller than the view is
    // brought into it before its top is kept: the opener brings the control's row into the view,
    // not the control, and `nearestScroll` brings it in by its top from above the view and by its
    // foot from below it.
    const landing = control.getBoundingClientRect();
    const view = viewOf();
    if (landed !== undefined && control.contains(landed)) {
      const drift = landed.getBoundingClientRect().top - view.top;
      if (drift !== 0) scrollOwn(drift);
    } else if (landing.height <= view.bottom - view.top) {
      const by = nearestScroll(landing, view);
      if (by !== 0) scrollOwn(by);
    }
    keepTop();
    // What of the box's content around the control is watched, brought up to that content as it
    // is at each change: what is drawn around the control later is watched from then on.
    let watched: ReadonlySet<Element> = new Set();
    const watch = () => {
      const now = watchedIn(control, claimed);
      rewatch(sizes, watched, now);
      watched = now;
    };
    const sizes = new ResizeObserver(() => {
      if (document.activeElement !== control) {
        release();
        return;
      }
      watch();
      if (kept === null) return;
      const drift = control.getBoundingClientRect().top - kept;
      if (drift !== 0) scrollOwn(drift);
    });
    const scrolled = () => {
      if (!own.take(whereTheReaderIs(scroller))) keepTop();
    };
    watch();
    control.addEventListener("focusout", release);
    control.addEventListener(HISTORY_HEADING_LANDED_EVENT, keepTop);
    const scrollsHeard: EventTarget = scroller ?? window;
    scrollsHeard.addEventListener("scroll", scrolled, { passive: true });
    stop = () => {
      own.end();
      claim?.();
      claim = undefined;
      sizes.disconnect();
      control.removeEventListener("focusout", release);
      control.removeEventListener(HISTORY_HEADING_LANDED_EVENT, keepTop);
      scrollsHeard.removeEventListener("scroll", scrolled);
    };
  };
  // The opener focuses the control in its second frame, and this looks in that frame, after it.
  frame = requestAnimationFrame(() => {
    frame = requestAnimationFrame(() => findFocus(frames));
  });
  return release;
}
