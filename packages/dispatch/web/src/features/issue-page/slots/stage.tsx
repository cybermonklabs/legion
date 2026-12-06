import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useLocation, useNavigationType } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { putThePageAtItsStart } from "../../doc/readers-place";
import { focusOnDocument } from "../../shell/roving";
import { ThreeThingsAbove } from "../contents-frame";
import { DocumentStages } from "../document-stage";
import { bringOnScreen } from "../identity-block";
import { issueAddress } from "../issue-address";
import type { Preset } from "../page-words";
import { useKeepReadersRow } from "../readers-row-record";
import type { SlotProps } from "../slot-props";
import {
  focusAsOpening,
  focusIsLoose,
  STAGE_VIEW_ATTRIBUTE,
  TAB_STOP_ROW,
  takesOpeningFocus,
} from "../tree-focus";
import { BodySlot, ReaderActsWatch } from "./body";
import { FAILED_READ_RETRY, FailedLineLeaves } from "./failed-read-line";
import { useFollowing } from "./following";
import { ViewDashboardSlot } from "./view-dashboard";
import { ViewDecisionsSlot } from "./view-decisions";
import { ViewPlanSlot } from "./view-plan";
import { ViewSpecSlot } from "./view-spec";
import { ViewThreadsSlot } from "./view-threads";
import { ViewVerificationSlot } from "./view-verification";

/**
 * The stage: the outline, or one view in its place, never both. The `preset` the address opens
 * chooses one slot: the body, which draws the outline, with no view on, and that view's own
 * slot under Dashboard, Spec, Verification, Plan, Decisions or Threads. Each slot draws its own
 * measure, so the stage adds no box and no width. A view whose slot is not filled yet draws
 * nothing.
 *
 * An address that names a node beside a view's own address and opens no document - an item
 * beside it (`?ask=`, `?comment=`), as `documentItemPath` writes the address of an item of the
 * spec, or a `#b-` fragment on it - is the outline's on that node (`issue-address.ts`). A view
 * whose part has not filled its slot draws nothing to land on, which left the reader on the
 * page's body: under such a view the stage draws the body, which lands on the node, or says in
 * the outline's place that the tree holds none. A view whose part has filled its slot draws the
 * node in its own tree, with the focus on the row it lands on or on its tree's tab stop, and says
 * whether its tree draws the node (`ViewSlotProps.onAddressDrawn`) once every read it needs has
 * settled, held or refused (`useOutlineReads`'s `readsSettled`): before that the node may not
 * have arrived, and the outline's fallback waits for those reads too (`useAddressFallback`). A
 * refused read that rows come from (`FailedRead.placesRows`) and that the view draws no failed
 * read's line of its own for is no row of the view: where one stands refused, the view says its
 * tree draws no node, and the outline is drawn in its place with that read's line and Retry, as
 * under a view whose part has not filled its slot. Where only reads the view draws its own line
 * for stand refused, the view says nothing and keeps its line, whose Retry takes the focus
 * (`ViewStage`). The stage takes the first thing the view says for each following of the address
 * (`useFollowing`: the location's key with the address) and none after it, so a view may say it
 * again on any render once its reads have settled. Where its tree draws no node - an item the
 * issue holds none of, an item of another issue, an id written short, an item whose read failed,
 * a turn of a thread the history holds (`agents-only.ts`), a block no node carries - the stage
 * draws the body in the view's place for the rest of that following, which lands as the outline
 * does; a new following asks the view again.
 *
 * `DocumentStages` stands around the chosen slot: a document has one editor on the page, which
 * the row being edited in takes onto its own stage (`document-stage.tsx`). The outline is drawn
 * in a stage's box as a view is (`StageBox`), so a failed read's line over its tree gives the
 * focus back as it leaves.
 *
 * Wherever no Contents pane stands - below 1024 px, where the reader hid it, where it gave way to
 * Details - the issue's three sentences stand above the slot (`contents-frame.tsx`'s
 * `ThreeThingsAbove`), but under the Spec view, whose own first group draws them (R13, root R8).
 *
 * While the reader stands at an entry of their history that records the place they left there,
 * the stage, which draws the rows of that place whichever slot it chooses, keeps the record
 * current at the end of each of their scrolls and at each move of their focus
 * (`readers-row-record.ts`'s `useKeepReadersRow`), so Back gives the place they left last.
 */
export function StageSlot({
  filled = SLOT_FILLED,
  views = VIEW_SLOTS,
  ...props
}: SlotProps & {
  /** Whether each slot's own part has filled it: `SLOT_FILLED` where none is given, and a
   *  view's slot set filled in a test, as that view's part will set it. */
  readonly filled?: SlotsFilled;
  /** The slot each view draws in place of the outline: `VIEW_SLOTS` where none is given, and a
   *  stand-in view in a test, which reads the stage's rule apart from what each view draws. */
  readonly views?: ViewSlots;
}): ReactNode {
  const { hash, search } = useLocation();
  const move = useNavigationType();
  // Whether the stage has drawn before: the first draw is the load's, whose move the router
  // calls "POP" too.
  const drawnBefore = useRef(false);
  useEffect(() => {
    drawnBefore.current = true;
  }, []);
  useKeepReadersRow();
  const following = useFollowing();
  const address = issueAddress(props.route, search, hash, primarySpec(props.issue)?.slug);
  const { preset } = address;
  // Whether the address names a node beside the view's own address and opens no document, which
  // is the outline's to land on wherever the view draws none of it.
  const beside = address.target !== undefined && address.document === undefined;
  // Whether the view the address turns on opens at the top of the page (part N's R1,
  // `useOpensAtTop`): unless the address names a node for it to land on - beside a view's own
  // address, a block of the spec on the Spec view's, or a record of Threads (R6) - or it is Back
  // or Forward after the load, where the browser keeps the page's place.
  const opensAtTop =
    address.target === undefined &&
    address.record === undefined &&
    !(move === "POP" && drawnBefore.current);
  // The following of the address whose first call from the view the stage took, which takes no
  // other call in it, and the following for which the view said its tree draws no node the
  // address names (`ViewSlotProps.onAddressDrawn`): the body is drawn in the view's place for the
  // rest of that following. With it, whether the focus was the view's as the view said so: in the
  // box the view is drawn in (`viewBox`), or held by nothing, as where the view's Retry left the
  // page with its line in the render in which the read it asked again answered.
  const told = useRef<string | undefined>(undefined);
  const [undrawn, setUndrawn] = useState<{ following: string; viewsFocus: boolean }>();
  const viewBox = useRef<HTMLDivElement>(null);
  const onAddressDrawn = useCallback(
    (drawn: boolean) => {
      if (!beside || told.current === following) return;
      told.current = following;
      if (drawn) return;
      const box = viewBox.current;
      const viewsFocus = focusIsLoose(box) || box?.contains(document.activeElement) === true;
      setUndrawn({ following, viewsFocus });
    },
    [beside, following]
  );
  // The reader's acts since the address was followed (`ReaderActsWatch`), watched from the
  // following's drawing whichever slot is drawn and handed to the body, so a body drawn in the
  // view's place reads an act made while the view was drawn, as one made before its row drew
  // (`IssueTree`'s `addressActs`, `BodySlot`'s `takesFocus`): a control pressed outside the stage
  // keeps the focus. Where the focus was the view's, nothing outside the view holds it once the
  // body is drawn: the stage hands that body none, and it watches from its own first draw, so it
  // lands as it does where the reader made no act, a press on blank space included.
  const acts = useRef<AbortController | undefined>(undefined);
  const swapped = undrawn?.following === following;
  const outline = beside && (!filled[preset] || swapped);
  const View = outline ? undefined : views[preset];
  return (
    <DocumentStages>
      <ReaderActsWatch into={acts} key={following} />
      {/* Wherever no Contents pane stands, the issue's three sentences above the slot's first
          row (R13, root R8). */}
      <ThreeThingsAbove {...props} view={View !== undefined} />
      {View === undefined ? (
        <StageBox view="conversation">
          <BodySlot {...props} acts={swapped && undrawn.viewsFocus ? undefined : acts} />
        </StageBox>
      ) : (
        <ViewStage box={viewBox} key={preset} opensAtTop={opensAtTop} view={preset}>
          <View {...props} acts={acts} onAddressDrawn={onAddressDrawn} />
        </ViewStage>
      )}
    </DocumentStages>
  );
}

/** What the stage hands the view it draws in place of the outline: the slot's own props, and
 *  how the view tells the stage whether its tree draws the node the address names. */
export interface ViewSlotProps extends SlotProps {
  /** The reader's acts since the address was followed (`ReaderActsWatch`, keyed on the
   *  following): a controller their first act aborts, which a view's landing reads. */
  readonly acts?: RefObject<AbortController | undefined>;
  /**
   * Tells the stage whether the view's tree draws the node the address names (`drawn`). The
   * stage takes the first call of each following of the address (`useFollowing`) that names a
   * node beside the view's own address and opens no document, and no other call, so a view may
   * call it on every render once its reads have settled, by the rule `StageSlot` gives. Given
   * true first, the stage keeps the view, with the focus on the view's tab stop or the row it
   * lands on; given false first, it draws the body in the view's place for the rest of that
   * following, as under a view whose part has not filled its slot, and the body lands on the node
   * or says in the outline's place that the issue holds none of it, with the focus.
   */
  readonly onAddressDrawn: (drawn: boolean) => void;
}

/** The slot each view draws in place of the outline, by preset. */
export type ViewSlots = Readonly<Record<Preset, ((props: ViewSlotProps) => ReactNode) | undefined>>;

/** The slot each view draws in place of the outline; none for Conversation, which is the
 *  outline itself. Dashboard draws in the outline's place as a view does
 *  (`view-dashboard.tsx`). */
export const VIEW_SLOTS: ViewSlots = {
  conversation: undefined,
  dashboard: ViewDashboardSlot,
  decisions: ViewDecisionsSlot,
  plan: ViewPlanSlot,
  spec: ViewSpecSlot,
  threads: ViewThreadsSlot,
  verification: ViewVerificationSlot,
};

/** Whether each slot's own part has filled it, by preset. */
export type SlotsFilled = Readonly<Record<Preset, boolean>>;

/** Whether each slot's own part has filled it: a view whose part has not draws nothing, and an
 *  address naming a node beside it draws the outline (`StageSlot`). Each view's part sets its
 *  entry here when it fills its slot; from then the address is that view's, which is to land on
 *  its tab stop or the row its tree draws for the node, and to tell the stage where it draws none
 *  (`ViewSlotProps.onAddressDrawn`): the stage then draws the outline in the view's place. */
export const SLOT_FILLED: SlotsFilled = {
  conversation: true,
  dashboard: true,
  decisions: true,
  plan: true,
  spec: true,
  threads: true,
  verification: true,
};

/** A slot's tree itself, which holds the focus only where it has no row to give it to. */
const SLOT_TREE = '[role="tree"]';

/**
 * One view, drawn where the outline is, which takes the keyboard focus on its tree's tab-stop
 * row once that row is drawn, where the tester found the focus left on the page's body: a page
 * opened at a view's address, or a view turned on while the focus was on the outline it
 * replaced, leaves the focus on the view and never on the page's body. A view whose read failed
 * draws that read's Retry (`FailedReadLine`) and no row, which left the focus on the body all the
 * same, so there the Retry takes it. The focus is taken only while nothing holds it - on the
 * page itself, or on an element that holds the stage, as the app's main element does when a
 * view's address is opened from another page - so a reader who pressed a control keeps it there,
 * and once it is taken this does nothing more for that view until the view's tree itself takes
 * the focus.
 *
 * The chord that opens a view (`t` then the view's key) reaches the stage through the view's
 * tree: where the tree draws no tab-stop row the chord focuses the tree itself (`reachPart`,
 * `useIssueKeymap.ts`), from wherever the focus was. A tree with no row holds nothing to act on,
 * and Tab from it never reaches the Retry over it, so a focus on the tree itself from outside the
 * view is taken as held by nothing: the stage gives it to a failed read's Retry, or to the
 * tab-stop row, now or once the view draws one. A focus the reader moves onto the tree from
 * inside the view - from its Retry, or a screen reader's cursor - rests there, except in the
 * frame the stage placed the focus itself, which is the chord's own focus of the tree. Where rows
 * are drawn a focus on the tree stays there, since a press on what the tree draws outside its
 * rows focuses the tree and moves no row's focus.
 *
 * A failed read's line that leaves the page with the focus in it after the reader's own Retry
 * gives the focus back as every stage's box does, and one a read nobody asked for takes away
 * leaves it on the page's body (`StageBox`); the view draws its own measure. The stage draws one
 * for each view, keyed on it, so a view turned on is a new one, which takes the focus once.
 *
 * A view opens at the top of the page (part N's R1) where `opensAtTop` says so (`StageSlot`,
 * `useOpensAtTop`): every way a view opens draws a new stage - a cold load of its address, its
 * control on the row, its chord or the palette's row of it, a brief row of Contents - and a change
 * that keeps the view on, as words typed, draws none, so it moves no page.
 *
 * The focus the take places is the view's opening focus (`focusAsOpening`): the row takes it
 * without placing itself on screen, so the page stays at the top as the view opens, as the
 * outline's first row the page opens on does not place itself (`IssueTree.tsx`); a row the reader
 * moves to later places itself as before. The chord that opens a view gives the same focus
 * (`reachPart`), on the tab-stop row or on the tree itself, and shows nothing of the view.
 */
export function ViewStage({
  box: given,
  children,
  opensAtTop = false,
  view,
}: {
  /** The box's element, for a caller that reads it too (`StageSlot`); else the stage's own. */
  box?: RefObject<HTMLDivElement | null>;
  children: ReactNode;
  /** Whether the view opens at the top of the page (`StageSlot`, `useOpensAtTop`). */
  opensAtTop?: boolean;
  /** The view it draws, which its box's mark names (`StageBox`); none for a test's stand-in. */
  view?: Preset;
}): ReactNode {
  const own = useRef<HTMLDivElement>(null);
  const box = given ?? own;
  useOpensAtTop(opensAtTop);
  useEffect(() => {
    const stage = box.current;
    if (stage === null) return;
    // Whether the focus placed is brought on screen too: once a focus on the tree itself from
    // outside the view started the take again - a failed read's line leaving with it, or a press
    // on the tree - but not the chord's, which is the view's opening focus and shows nothing.
    let bring = false;
    // What the take gave the focus to, until the next frame. The chord that opens a view
    // focuses the tree a frame after it opens it (`reachPart`), so where the view draws its
    // Retry at once the stage has already given the Retry the focus, and the chord's focus on the
    // tree comes from that Retry: in that frame it is the chord's, and the take runs again. No
    // reader moves that fast, so after that frame a focus moved off the Retry onto the tree is
    // the reader's.
    let placed: Element | null = null;
    // The frames that end `placed`, which go with the stage: one left to run after the view is
    // gone would focus what the take placed the focus on, off the page.
    const ending = new Set<number>();
    // Puts the focus on `to`, and brings it on screen too once `bring`.
    // Without `bring` the focus is the view's opening focus, which places no row on screen and
    // draws no ring until the reader's first key (`focusAsOpening`'s `quiet`).
    const place = (to: HTMLElement): void => {
      if (bring) focusOn(to);
      else focusAsOpening(to, { quiet: true });
    };
    // True once the focus is placed, or once something other than the view's tree holds it.
    // Nothing holds it on the page itself, or on an element that holds the stage
    // (`focusIsLoose`): the app focuses its main element at each page change but the first
    // (`app.tsx`). A view that draws its row or Retry in a later commit than the page change
    // finds the focus there. One that draws them in the commit the page mounts in - its reads
    // cached, as on Back to its address - places the focus first, and the app then moves it to
    // its main element, since React runs a child's effects before its parent's. So the frame
    // that ends `placed` takes the focus again where nothing holds it then (which the element
    // placed no longer does), as the outline's opening waits a frame for its first row; a focus
    // the reader or a script put elsewhere in that frame stays.
    const take = (): boolean => {
      const active = document.activeElement;
      const onTree = active?.matches(SLOT_TREE) === true && stage.contains(active);
      if (!focusIsLoose(stage) && !onTree) return true;
      const to =
        stage.querySelector<HTMLElement>(TAB_STOP_ROW) ??
        stage.querySelector<HTMLElement>(FAILED_READ_RETRY);
      if (to === null) return false;
      place(to);
      placed = to;
      const frame = requestAnimationFrame(() => {
        ending.delete(frame);
        placed = null;
        if (focusIsLoose(stage)) place(to);
      });
      ending.add(frame);
      return true;
    };
    // A view draws its tree once its reads have answered, a frame or several after it mounts.
    const drawn = new MutationObserver(() => {
      if (take()) drawn.disconnect();
    });
    const watch = () => {
      if (!take()) drawn.observe(stage, { childList: true, subtree: true });
    };
    watch();
    // A focus on the tree itself, where it draws no tab-stop row, starts the take again,
    // whatever held the focus before outside the view: the chord's, or the stage's own once a
    // line left. A focus that moves onto the tree from inside the view - from its Retry, or a
    // screen reader's cursor - is the reader's, and rests there, but for one from what the take
    // focused in the frame it did so (`placed`).
    const treeFocused = (event: FocusEvent) => {
      const target = event.target;
      if (!(target instanceof Element) || !target.matches(SLOT_TREE)) return;
      const from = event.relatedTarget;
      if (from instanceof Node && from !== placed && stage.contains(from)) return;
      if (stage.querySelector(TAB_STOP_ROW) !== null) return;
      bring = !takesOpeningFocus(target);
      watch();
    };
    stage.addEventListener("focusin", treeFocused);
    return () => {
      drawn.disconnect();
      stage.removeEventListener("focusin", treeFocused);
      for (const frame of ending) cancelAnimationFrame(frame);
    };
  }, [box]);
  return (
    <StageBox box={box} view={view}>
      {children}
    </StageBox>
  );
}

/**
 * Puts the page at its top, 0 px, with no smooth scroll, as a view is first drawn, where `opens`
 * (part N's R1: "a cold load of a view's address, or a press that turns a view on, scrolls the
 * page 0 px"). It runs in the commit that draws it, after what it holds has laid itself out and
 * before the browser paints. The window kept the place of what the stage drew before:
 * Conversation scrolled 900 px down left Spec 784 px down at 390 px, as far down as the shorter
 * view let the page stand. `opens` is read as the stage is first drawn alone.
 *
 * It reads no place to do so: a reading of the window lays out, in Blink, the render this commit
 * has just drawn, in the commit of every press that turns a view on. It writes the page's start
 * instead, 0 px down and 0 px across as a load opens it, which needs no layout and leaves a page
 * already there where it is (`putThePageAtItsStart`).
 */
function useOpensAtTop(opens: boolean): void {
  const atTop = useRef(opens);
  useLayoutEffect(() => {
    if (atTop.current) putThePageAtItsStart();
  }, []);
}

/**
 * What the stage draws a slot in, the outline or a view: a box that adds none
 * (`display: contents`), a place to look for the slot's tree, which draws its own measure. It
 * carries the stage's mark (`STAGE_VIEW_ATTRIBUTE`), which names the view it draws, by which a
 * move to another view finds the focus in the view it leaves (`tree-focus.ts`'s `leaveTheView`).
 * A failed read's line drawn in it that leaves the page with the focus in it says so
 * (`FailedLineLeaves`). Where it leaves after the reader's own Retry - their press of its Retry
 * stands while the read it asked again is out (`pressed`) - the focus goes to the next failed
 * read's Retry, to the tree's tab-stop row, or to the tree itself, in that order, without
 * scrolling (decisions 207 and 214); if something else took the focus in the render the line left
 * in, it stays there. Where it leaves with no such press standing - a read the page asked again on
 * its own, as an event's refresh or the window's focus does, answers - the reader did not cause
 * it: the focus stays on the page's body, where the browser put it, and nothing scrolls (decision
 * 645).
 */
function StageBox({
  box: given,
  children,
  view,
}: {
  /** The box's element, for a caller that reads it too (`ViewStage`): the box keeps a ref of its
   *  own where none is given. */
  box?: RefObject<HTMLDivElement | null>;
  children: ReactNode;
  /** The view it draws, which its mark names (`STAGE_VIEW_ATTRIBUTE`): Conversation for the
   *  outline, wherever the stage draws it, and none for a test's stand-in view. */
  view?: Preset;
}): ReactNode {
  const own = useRef<HTMLDivElement>(null);
  const box = given ?? own;
  // The reader's own Retry: the failed read's Retry they pressed, recorded in the click that
  // starts its act (a press, or Enter or Space, which the browser makes a click), and whether the
  // read has run since, its Retry busy (`aria-busy`). The press stands while the read it asked
  // again is out, as each Retry of the page's own follows it (`useRetryHandOff`,
  // `details-error.tsx`): it is spent once that read is refused again with the line still drawn,
  // its Retry idle again after it ran, and it belongs to the Retry it was made on, so it is
  // forgotten once the focus moves to another control. A Retry's act is its read, so no count of
  // frames answers it.
  const pressed = useRef<{ ran: boolean; readonly retry: Element } | null>(null);
  useEffect(() => {
    const stage = box.current;
    if (stage === null) return;
    const listening = new AbortController();
    const runs = new MutationObserver(() => {
      const held = pressed.current;
      if (held === null) return;
      if (held.retry.getAttribute("aria-busy") === "true") held.ran = true;
      else if (held.ran && held.retry.isConnected) forget();
    });
    const forget = () => {
      pressed.current = null;
      runs.disconnect();
    };
    const press = (event: Event) => {
      const retry =
        event.target instanceof Element ? event.target.closest(FAILED_READ_RETRY) : null;
      if (retry === null) return;
      forget();
      // A press while the read runs joins that run, which answers it as it ends.
      pressed.current = { ran: retry.getAttribute("aria-busy") === "true", retry };
      runs.observe(retry, { attributeFilter: ["aria-busy"] });
    };
    const moved = (to: EventTarget | null) => {
      if (pressed.current !== null && to !== pressed.current.retry) forget();
    };
    stage.addEventListener("click", press, { capture: true, signal: listening.signal });
    stage.addEventListener("focusin", (event) => moved(event.target), {
      signal: listening.signal,
    });
    stage.addEventListener(
      "focusout",
      (event) => {
        const next = event.relatedTarget;
        if (next instanceof Node && !stage.contains(next)) moved(next);
      },
      { signal: listening.signal }
    );
    return () => {
      listening.abort();
      forget();
    };
  }, [box]);
  // The line calls this while React takes it off the page, before what replaces it is drawn: the
  // focus in it is on its Retry, and whether the reader's press of that Retry stands is read now.
  // The focus is placed once that render is on the page.
  const lineLeaves = useCallback(() => {
    const caused = pressed.current !== null && pressed.current.retry === document.activeElement;
    pressed.current = null;
    if (!caused) return;
    queueMicrotask(() => {
      const stage = box.current;
      if (stage === null || !focusOnDocument()) return;
      const to =
        stage.querySelector<HTMLElement>(FAILED_READ_RETRY) ??
        stage.querySelector<HTMLElement>(TAB_STOP_ROW) ??
        stage.querySelector<HTMLElement>(SLOT_TREE);
      to?.focus({ preventScroll: true });
    });
  }, [box]);
  return (
    <FailedLineLeaves.Provider value={lineLeaves}>
      <div className="contents" ref={box} {...{ [STAGE_VIEW_ATTRIBUTE]: view ?? "" }}>
        {children}
      </div>
    </FailedLineLeaves.Provider>
  );
}

/** Puts the focus on `to` without scrolling to it, then brings it on screen on the next frame
 *  where it still holds the focus (`bringOnScreen`), once the page has laid out the render that
 *  drew it: a focus on the tree itself from outside the view that the take hands on to what the
 *  view draws (`ViewStage`'s `bring`). */
function focusOn(to: HTMLElement): void {
  to.focus({ preventScroll: true });
  requestAnimationFrame(() => {
    if (document.activeElement === to) bringOnScreen(to);
  });
}
