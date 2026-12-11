import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { afterComponents } from "../../components/after-components";

/**
 * The slot a page fills in the shell's margin.
 *
 * The margin is mounted once beside the router and every page shares it, so the margin must not
 * know which page is showing: it offers this slot and draws whatever the page put in it. A page
 * that fills nothing leaves the margin exactly as it was, which is every page but the issue
 * page's own (`IssueMargin.tsx`).
 *
 * A fill takes the margin's own content and answers what the margin draws in its place, so the
 * page wraps the conversation rather than sitting beside it: the issue page's panel is the
 * properties, the facts of the focused node and that conversation, in one panel (R12).
 */
export type MarginFill = (content: ReactNode) => ReactNode;

/** What the page put in the slot, read by the margin. */
const MarginFillContext = createContext<MarginFill | undefined>(undefined);

/** Where a page registers its fill. A page outside the provider - a test's bare margin, a
 *  component rendered on its own - registers with nobody and draws no panel of its own. */
const MarginFillRegistry = createContext<(fill: MarginFill | undefined) => void>(() => {});

/** Whether the shell's margin has a column of its own at this width that draws what the page
 *  put in the slot. False outside the provider, and false while the margin is collapsed to its
 *  rail or is the phone sheet, so a page that draws a panel draws it itself rather than
 *  handing it to a margin that is not there. */
const MarginDrawsSlotContext = createContext(false);

/**
 * The margin as a drawer: on the issue page the panel opens over the right of the page, the
 * Details drawer, instead of keeping a column of its own, so the page's own column is the window
 * less the navigation rail. The shell holds whether it is open (`DetailsHold`), outside the state
 * of any component it draws, and a page reads it to draw the control that opens it. Undefined
 * wherever the margin is a column, which is every other page.
 */
export interface MarginDrawer {
  readonly open: boolean;
  /** The new page's words and its address rule, where its root has set them (`setPage`):
   *  undefined until then, and on every page that is not the new one. */
  readonly page?: MarginDrawerPage;
  /** Whether the reader's press opened it - the new page's Details control, or `Shift+M` - for as
   *  long as it stays open. Details then draws what it draws only while open in stages after the
   *  frame that answers the press (`DETAILS_STAGES`), so that frame is painted first. False, or
   *  unset, for an open by anything else - an address, a key or a control that opens Details at a
   *  place in it, a landing - which looks for that place as Details draws. */
  readonly pressed?: boolean;
  /** Opens or shuts it; `press` says the reader's press opened it (`pressed`). */
  readonly setOpen: (open: boolean, press?: boolean) => void;
  /** Sets `page`, and with `undefined` takes it away again when the new page goes. */
  readonly setPage: (page: MarginDrawerPage | undefined) => void;
}

/**
 * What of the drawer stays the same as it opens and shuts (`useMarginDrawerControls`). A reader
 * that only opens or shuts it, hands it the page, or asks whether there is one reads this, and is
 * drawn again by none of its opens and closes: the new page's root among them, which draws every
 * slot of the page (`drawer-page.ts`).
 */
export interface MarginDrawerControls {
  /** Whether the drawer is open now, read when called, for a reader that asks it inside a
   *  callback and draws nothing from it. */
  readonly isOpen: () => boolean;
  readonly setOpen: MarginDrawer["setOpen"];
  readonly setPage: MarginDrawer["setPage"];
}

/**
 * What the new issue page hands the shell through the drawer, so that the shell draws the page's
 * words and follows its address rule with no import of the page's word list or its model: the
 * page's lazy root sets it. While it is not set, Details draws no head words and the margin
 * names no item.
 */
export interface MarginDrawerPage {
  /** The attributes that mark the drawer's own words as the page's own. */
  readonly chrome: Readonly<Record<string, string>>;
  /** Asks the drawer's next open from the phone's width up to leave the focus where it is rather
   *  than put it on the drawer's Close: the new page's Details control calls it right before
   *  `setOpen(true)`, since Details follows the focus there and the node the reader stands on
   *  keeps it (`IssueIdentityRow.tsx`). Consumed once by `takesLeaveFocus`, and cleared when the
   *  drawer closes so an unconsumed request never reaches a later open. */
  readonly leaveFocusOnNextOpen: () => void;
  /** The item the address names, by its id, and whether it stands beside the document the
   *  address opens (`?mark=`, or an item at a pinned version) rather than as a node of the
   *  outline; `undefined` where the address names no item. */
  readonly routeItem: (location: {
    readonly hash: string;
    readonly pathname: string;
    readonly search: string;
  }) => { readonly besideDocument: boolean; readonly id: string } | undefined;
  /** Reads and clears whether the drawer's open asked to leave the focus where it is
   *  (`leaveFocusOnNextOpen`). False, the drawer puts the focus on its Close, as on `main`
   *  (#4189); the drawer's `page` itself is absent on every page but the new one, so those pages
   *  focus Close too. */
  readonly takesLeaveFocus: () => boolean;
  /** The drawer's head words: its name, and the name of the control that closes it. */
  readonly words: { readonly close: string; readonly details: string };
}

/**
 * What Details draws only while it is open, in order after a press
 * (`MarginDrawer.pressed`). The press draws the drawer, the Details control and the history's
 * busy place, and the commit that draws them sends every read of the opening
 * (`IssueHistory`, `PanelOpeningReads`) in the press's own task, through each read's own key and
 * options. The history's read observers stay mounted while its entries wait. Each stage
 * runs a frame and a task after the one before it (`DetailsHold`), so the frame that shows what
 * came before is painted first. A history commit that draws entries or a failure reserves its
 * next paint frame, but a pending read holds no stage back. Other openings draw every stage at
 * once, including an address or key that takes over a press's unfinished opening.
 *
 * - `history`: mounts the entries over the history's existing read observers.
 * - `rows`: draws Development and References' deferred rows and mounts the Legion block.
 *   The rows' HTTP reads are already answered or in flight.
 */
export const DETAILS_STAGES = ["history", "rows"] as const;

/** One of `DETAILS_STAGES`. */
export type DetailsStage = (typeof DETAILS_STAGES)[number];

/** Details open: the issue it is open for, whether the reader's press opened it
 *  (`MarginDrawer.pressed`), and how many of `DETAILS_STAGES` it has drawn, every one of them
 *  where no press opened it. */
interface DetailsOpening {
  readonly drawn: number;
  readonly issue: string;
  readonly press: boolean;
}

/** What a `DetailsHold` holds: Details' opening, undefined while it is shut, and what the new
 *  page's root hands it (`MarginDrawer.page`). */
interface DetailsHeld {
  readonly opening?: DetailsOpening;
  readonly page?: MarginDrawerPage;
}

/**
 * Details as the shell holds it (`app.tsx`, `useDetailsHold`): whether it is open, held outside
 * the state of every component the shell draws, so an open or a shut draws again only what reads
 * it (`useMarginDrawer`, `useDetailsDrawn`) - the drawer, the Details control and the parts of
 * the panel that draw whether Details is open - and neither the shell, nor the routes under it,
 * nor the new page's root and its slots. Whether it is open is held for the issue it was opened
 * on: the shell makes one hold for its life, so every load opens it shut, and leaving the issue
 * forgets it (`follow`), so coming back to the issue - by a link or by Back - finds it shut, as a
 * load does. A press's opening draws each of `DETAILS_STAGES` a frame and a task after the one
 * before it (`afterComponents`), the first after the press. A part drawing an answer can reserve
 * its next paint frame (`useDetailsPaintFrame`); waiting for a read never reserves a frame. A
 * shut, or a non-press opening that takes over an unfinished press, ends the staged opening.
 */
export class DetailsHold {
  #held: DetailsHeld = {};
  readonly #listeners = new Set<() => void>();
  /** Ends the wait for the next stage of a press's opening, while one is out. */
  #stopStage: (() => void) | undefined;
  /** How many parts hold the stages after the first (`holdLaterStages`). */
  #holds = 0;
  /** The press's opening whose next stage was due while a part held it, drawn a task after the
   *  last hold lets go. */
  #dueStage: DetailsOpening | undefined;

  /** Calls `listener` at each change of what the hold holds, until the answer is called. */
  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  /** What the hold holds now: the same object until it changes. */
  readonly held = (): DetailsHeld => this.#held;

  /** Whether Details is open for `issue`. */
  isOpen(issue: string): boolean {
    return this.#held.opening?.issue === issue;
  }

  /** Opens Details for `issue`, or shuts it; `press` says the reader's press opened it. A
   *  non-press request during a staged opening draws every stage now, so its address or key
   *  measures the whole drawer. A request for an already complete opening changes nothing. */
  setOpen(issue: string, open: boolean, press = false): void {
    const current = this.#held.opening;
    if (open && current?.issue === issue) {
      if (press || !current.press || current.drawn >= DETAILS_STAGES.length) return;
    } else if (!open && current === undefined) return;
    this.#stopStage?.();
    this.#stopStage = undefined;
    this.#dueStage = undefined;
    if (!open) {
      this.#set({ ...this.#held, opening: undefined });
      return;
    }
    const opening: DetailsOpening = { drawn: press ? 0 : DETAILS_STAGES.length, issue, press };
    this.#set({ ...this.#held, opening });
    if (press) this.#stopStage = afterComponents(() => this.#drawStage(opening));
  }

  /** Sets what the new page's root hands Details, or with `undefined` takes it away. */
  setPage(page: MarginDrawerPage | undefined): void {
    if (page !== this.#held.page) this.#set({ ...this.#held, page });
  }

  /** Forgets Details held open for any issue but `issue`, the one the shell is at now: undefined
   *  outside the new page's frame. */
  follow(issue: string | undefined): void {
    const opening = this.#held.opening;
    if (opening !== undefined && opening.issue !== issue) this.setOpen(opening.issue, false);
  }

  /** Holds the stages after a press's first until the answer is called, once. A stage that came
   *  due meanwhile is drawn a frame and a task after the last hold lets go, while it is still
   *  Details' opening: after the frame that shows what the holder drew. */
  holdLaterStages(): () => void {
    this.#holds += 1;
    let held = true;
    return () => {
      if (!held) return;
      held = false;
      this.#holds -= 1;
      const due = this.#dueStage;
      if (this.#holds > 0 || due === undefined) return;
      this.#dueStage = undefined;
      if (this.#held.opening === due) {
        this.#stopStage = afterComponents(() => this.#drawStage(due));
      }
    };
  }

  /** Draws the next stage of the press's opening `from`, while it is still Details' opening, and
   *  waits a frame and a task for the one after it (`afterComponents`), so the frame that shows
   *  this stage is painted before the next is drawn. A stage after the first that comes due while
   *  a part holds it (`holdLaterStages`) waits for that part instead. */
  #drawStage(from: DetailsOpening): void {
    if (this.#held.opening !== from) return;
    if (from.drawn > 0 && this.#holds > 0) {
      this.#stopStage = undefined;
      this.#dueStage = from;
      return;
    }
    const opening: DetailsOpening = { ...from, drawn: from.drawn + 1 };
    this.#stopStage =
      opening.drawn < DETAILS_STAGES.length
        ? afterComponents(() => this.#drawStage(opening))
        : undefined;
    this.#set({ ...this.#held, opening });
  }

  #set(held: DetailsHeld): void {
    this.#held = held;
    for (const listener of [...this.#listeners]) listener();
  }
}

/** The shell's one `DetailsHold`, made as it mounts and kept for its life (`app.tsx`). */
export function useDetailsHold(): DetailsHold {
  const [hold] = useState(() => new DetailsHold());
  return hold;
}

/** Details as the shell hands it to `MarginSlotProvider`: its hold, and the issue the shell is
 *  at, undefined outside the new page's frame, where the margin is no drawer. */
export interface HeldDetails {
  readonly hold: DetailsHold;
  readonly issue: string | undefined;
}

/** Where the drawer's readers read it (`MarginSlotProvider`). */
interface DrawerSource {
  /** The drawer's stable part (`MarginDrawerControls`). */
  readonly controls: MarginDrawerControls;
  /** The drawer as it stands: the same object for as long as nothing it holds changes. */
  readonly drawer: () => MarginDrawer;
  /** How many of `DETAILS_STAGES` Details has drawn, -1 while it is shut. */
  readonly drawn: () => number;
  /** Holds the stages after a press's first (`DetailsHold.holdLaterStages`); undefined where
   *  every stage is drawn as Details opens. */
  readonly holdLaterStages?: () => () => void;
  readonly subscribe: (listener: () => void) => () => void;
}

/** What a reader of a drawer that never changes, or of none, subscribes to: nothing. */
const noChanges = (): (() => void) => () => undefined;

/** What a reader outside every drawer reads. */
const noDrawer = (): undefined => undefined;

/** The drawer of `issue` as `hold` holds it. `setOpen` and `setPage` stay the same for as long as
 *  the issue does, so an open or a shut draws no reader of `useMarginDrawerControls` again. */
function heldSource(hold: DetailsHold, issue: string): DrawerSource {
  const setOpen = (open: boolean, press?: boolean) => hold.setOpen(issue, open, press);
  const setPage = (page: MarginDrawerPage | undefined) => hold.setPage(page);
  let last: MarginDrawer | undefined;
  return {
    controls: { isOpen: () => hold.isOpen(issue), setOpen, setPage },
    drawer: () => {
      const { opening, page } = hold.held();
      const open = opening?.issue === issue;
      const pressed = open && opening?.press === true;
      if (
        last === undefined ||
        last.open !== open ||
        last.pressed !== pressed ||
        last.page !== page
      ) {
        last = { open, page, pressed, setOpen, setPage };
      }
      return last;
    },
    drawn: () => {
      const opening = hold.held().opening;
      return opening !== undefined && opening.issue === issue ? opening.drawn : -1;
    },
    holdLaterStages: () => hold.holdLaterStages(),
    subscribe: hold.subscribe,
  };
}

/** `drawer`, which its caller draws from its own state: it draws every one of `DETAILS_STAGES` as
 *  it opens, whoever opened it. */
function givenSource(drawer: MarginDrawer, controls: MarginDrawerControls): DrawerSource {
  return {
    controls,
    drawer: () => drawer,
    drawn: () => (drawer.open ? DETAILS_STAGES.length : -1),
    subscribe: noChanges,
  };
}

const DrawerSourceContext = createContext<DrawerSource | undefined>(undefined);

/** The drawer's stable part (`MarginDrawerControls`), which an open or a close leaves as it was. */
const MarginDrawerControlsContext = createContext<MarginDrawerControls | undefined>(undefined);

/** The attribute the Details drawer and the control that opens it carry, so the outline can tell
 *  the focus moving to Details - where the facts of the node it leaves are read - from the focus
 *  leaving for the rest of the page (`IssueTree.tsx`'s `releaseFocus`). */
export const DETAILS_ATTRIBUTE = "data-details";

/**
 * The margin's slot and Details, for everything under it. Details is `held` where the shell holds
 * it (`DetailsHold`): the provider never reads it, so an open or a shut draws neither the provider
 * nor what it is handed again, only the readers of the drawer. A `drawer` a caller draws from its
 * own state is read whole, and draws every reader of it again as it changes.
 */
export function MarginSlotProvider({
  children,
  drawer,
  drawsSlot = false,
  held,
}: {
  children: ReactNode;
  /** The drawer the margin is on this page, where it is one and its caller draws it from its own
   *  state; unread where `held` is handed. */
  drawer?: MarginDrawer;
  /** Whether the margin is keeping a column for the page's panel right now. The shell answers
   *  it, because the shell holds the reader's collapse preference and the width. */
  drawsSlot?: boolean;
  /** Details as the shell holds it, the drawer the margin is on the new page's frame. */
  held?: HeldDetails;
}): ReactNode {
  const [fill, setFill] = useState<MarginFill | undefined>(undefined);
  // A fill is a function, and React reads a function handed to a setter as an updater, so a
  // registration always wraps it in one.
  const register = useCallback((next: MarginFill | undefined) => setFill(() => next), []);
  const givenControls = useDrawerControls(drawer);
  const hold = held?.hold;
  const heldIssue = held?.issue;
  const source = useMemo(() => {
    if (hold !== undefined) {
      return heldIssue === undefined ? undefined : heldSource(hold, heldIssue);
    }
    return drawer === undefined || givenControls === undefined
      ? undefined
      : givenSource(drawer, givenControls);
  }, [drawer, givenControls, heldIssue, hold]);
  // Leaving the issue forgets Details held open for it, in the commit that leaves: every reader
  // drew it shut for the issue the shell is at already, as it is held for another.
  useLayoutEffect(() => {
    hold?.follow(heldIssue);
  }, [heldIssue, hold]);
  return (
    <MarginFillRegistry.Provider value={register}>
      <DrawerSourceContext.Provider value={source}>
        <MarginDrawerControlsContext.Provider value={source?.controls}>
          <MarginDrawsSlotContext.Provider value={drawsSlot}>
            <MarginFillContext.Provider value={fill}>{children}</MarginFillContext.Provider>
          </MarginDrawsSlotContext.Provider>
        </MarginDrawerControlsContext.Provider>
      </DrawerSourceContext.Provider>
    </MarginFillRegistry.Provider>
  );
}

/** The stable part of `drawer` (`MarginDrawerControls`), made anew only as one of its setters
 *  changes, so an open or a close draws none of its readers again. */
function useDrawerControls(drawer: MarginDrawer | undefined): MarginDrawerControls | undefined {
  // What `isOpen` answers: each render of the provider writes it, so a reader's callback, which
  // runs after the render that drew the drawer, reads the drawer as that render drew it.
  const openNow = useRef(false);
  openNow.current = drawer?.open === true;
  const setOpen = drawer?.setOpen;
  const setPage = drawer?.setPage;
  return useMemo(
    () =>
      setOpen === undefined || setPage === undefined
        ? undefined
        : { isOpen: () => openNow.current, setOpen, setPage },
    [setOpen, setPage]
  );
}

/** The Details drawer the margin is on this page, or `undefined` where it is a column. A reader of
 *  it is drawn again by each open and close; one that does not draw whether Details is open reads
 *  `useMarginDrawerControls` instead, and one that draws a stage of Details `useDetailsDrawn`. */
export function useMarginDrawer(): MarginDrawer | undefined {
  const source = useContext(DrawerSourceContext);
  return useSyncExternalStore<MarginDrawer | undefined>(
    source?.subscribe ?? noChanges,
    source?.drawer ?? noDrawer
  );
}

/** The stable part of the Details drawer (`MarginDrawerControls`), or `undefined` where the margin
 *  is a column. */
export function useMarginDrawerControls(): MarginDrawerControls | undefined {
  return useContext(MarginDrawerControlsContext);
}

/**
 * Whether Details is open with `stage` drawn (`DETAILS_STAGES`): false while Details is shut and
 * where the margin is no drawer; from its opening where no press opened it; and from the task that
 * draws the stage where a press did. A reader is drawn again only as this answer changes, so the
 * commit that answers a press draws none that draws a stage, and the stage is drawn in a task of
 * its own.
 */
export function useDetailsDrawn(stage: DetailsStage): boolean {
  const source = useContext(DrawerSourceContext);
  const at = DETAILS_STAGES.indexOf(stage);
  return useSyncExternalStore(source?.subscribe ?? noChanges, () => (source?.drawn() ?? -1) > at);
}

/** Whether a press's opening of Details is under way with `stage` not drawn yet
 *  (`useDetailsDrawn`): from the press's own commit until the task that draws the stage.
 *  `PanelOpeningReads` sends the rows' reads in the press's commit, while the history's entries
 *  wait. */
export function useDetailsWaiting(stage: DetailsStage): boolean {
  const source = useContext(DrawerSourceContext);
  const at = DETAILS_STAGES.indexOf(stage);
  return useSyncExternalStore(source?.subscribe ?? noChanges, () => {
    const drawn = source?.drawn() ?? -1;
    return drawn >= 0 && drawn <= at;
  });
}

/** Whether Details stands drawn whole: open with every one of `DETAILS_STAGES` drawn, or no
 *  drawer at all, where the margin is a column of the page. False while the drawer is shut, and
 *  while a press's opening still has a stage to draw. */
export function useDetailsWhole(): boolean {
  const source = useContext(DrawerSourceContext);
  return useSyncExternalStore(
    source?.subscribe ?? noChanges,
    () => source === undefined || source.drawn() >= DETAILS_STAGES.length
  );
}

/** Reserves the next paint frame for a commit that draws an answer (`DetailsHold.holdLaterStages`).
 *  The reservation expires through the existing frame-and-task helper, independently of every
 *  read, and is cancelled if the component leaves or no longer draws that answer. */
export function useDetailsPaintFrame(ready: boolean): void {
  const source = useContext(DrawerSourceContext);
  useLayoutEffect(() => {
    if (
      !ready ||
      source?.holdLaterStages === undefined ||
      source.drawn() >= DETAILS_STAGES.length
    ) {
      return;
    }
    const release = source.holdLaterStages();
    const cancel = afterComponents(release);
    return () => {
      cancel();
      release();
    };
  }, [ready, source]);
}

/**
 * Fills the margin's slot with `fill` for as long as the calling page is mounted, and empties it
 * again when the reader leaves. `fill` must be stable across renders (`useCallback`): the slot
 * holds it in state, so a fresh function every render would register on every commit.
 */
export function useFillMarginSlot(fill: MarginFill | undefined): void {
  const register = useContext(MarginFillRegistry);
  useEffect(() => {
    register(fill);
    return () => register(undefined);
  }, [fill, register]);
}

/** What the page filling the slot draws, or `undefined` while no page fills it. */
export function useMarginSlotFill(): MarginFill | undefined {
  return useContext(MarginFillContext);
}

/** Whether the margin draws the page's panel. A page draws it in its own column wherever this
 *  is false, so every property is on the screen at every width and with every preference
 *  (R11). */
export function useMarginDrawsSlot(): boolean {
  return useContext(MarginDrawsSlotContext);
}

/** The margin's own content, drawn inside whatever the page filling the slot wraps it in, and
 *  drawn plain while `fill` is undefined: the margin hands its content over rather than asking
 *  which page it belongs to. */
export function FilledMarginSlot({
  children,
  fill,
}: {
  children: ReactNode;
  fill: MarginFill | undefined;
}): ReactNode {
  return <>{fill === undefined ? children : fill(children)}</>;
}
