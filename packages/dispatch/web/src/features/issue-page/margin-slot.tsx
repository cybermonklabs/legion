import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { flushSync } from "react-dom";

import {
  afterComponents,
  afterFrameAhead,
  FRAME_WAIT_MS,
  inNextFrame,
} from "../../components/after-components";
import { useFollowing } from "./slots/following";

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

/** The drawer's known scrollport, shared across the panel's portal without reading layout. */
export const DetailsScrollBoxContext = createContext<RefObject<HTMLElement | null> | undefined>(
  undefined
);

/** An explicit reader command, or a change observed from an owner or an address. */
export type MarginDrawerCause = "reader" | "automatic";

/**
 * The margin as a drawer: on the issue page the panel opens over the right of the page, the
 * Details drawer, instead of keeping a column of its own, so the page's own column is the window
 * less the navigation rail. The shell holds whether it is open (`DetailsHold`), outside the state
 * of any component it draws, and a page reads it to draw the control that opens it. Undefined
 * wherever the margin is a column, which is every other page.
 */
export interface MarginDrawer {
  /** The live explicit-close choice of this following, including before the page's read answers. */
  readonly closedByReader: () => boolean;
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
  /** Whether the opening's prepared readers may start, without revealing their sections. */
  readonly readsReady?: boolean;
  /** Ties an opening read to its section (`DETAILS_STAGES`): a rows read draws the rows as it
   *  settles, or draws them again where they are drawn; a history read holds only that section's
   *  commit until it settles, within its bounds, and a `required` one past them. */
  readonly holdRead?: (
    section: DetailsReadSection,
    read: Promise<unknown>,
    required?: boolean
  ) => void;
  /** Opens or shuts it for `cause`; `press` stages an opening from the Details toggle. */
  readonly setOpen: (open: boolean, cause: MarginDrawerCause, press?: boolean) => void;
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
  readonly closedByReader: MarginDrawer["closedByReader"];
  /** The page read at the time of a command, without subscribing its caller to page changes. */
  readonly page: MarginDrawer["page"];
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
 * A press paints the open drawer and the history's busy place first. Its read task is queued
 * before notifying React, rather than behind the acknowledgment's passive effects. Only read
 * starters are notified in that task; no drawer component needs to render to send a request.
 *
 * Once that first paint is acknowledged - by the read task where the acknowledgment's frame ran
 * before it, else by a task after that frame, as `afterComponents` waits - independent promise
 * groups reveal:
 * - `rows`: Development and Blocks, without waiting for History.
 * - `history`: Pinned and the whole first page, without waiting for Development.
 * - `parts`: the other sections and Legion, after both preceding sections have painted.
 *
 * Rows draw at the first of their reads to settle, or 120 ms without one, and each rows read that
 * settles after that draws them again in its own answer's task, so no row waits for another
 * row's answer or for TanStack's notification. History allows 80 ms after its first answer, or
 * 120 ms without one. The actively fetching history log is required and holds its group past
 * both bounds; a paused log is not registered. The group commits as that read settles where a
 * bound has ended or nothing else is out, and otherwise allows the rest 40 ms where no earlier
 * answer started the 80. Rows and history commit in separate tasks: the second waits for the
 * frame that paints the first, then goes ahead of the tasks already queued (`afterFrameAhead`).
 * Parts wait for the second section's frame. An address, key or landing draws every stage
 * immediately, including when it takes over a press's unfinished opening.
 */
export const DETAILS_STAGES = ["rows", "history", "parts"] as const;

/** One of `DETAILS_STAGES`. */
export type DetailsStage = (typeof DETAILS_STAGES)[number];

/** The independently answered sections of a press's opening. */
type DetailsReadSection = Exclude<DetailsStage, "parts">;

/** Details open for an issue. `press` stages the sections independently after acknowledgment;
 *  other openings draw every stage immediately. `drawn` counts committed stages, from zero
 *  through `DETAILS_STAGES.length`; `rows` and `history` identify which sections committed, and
 *  `rowsRedrawn` how many rows reads that settled after the rows committed drew them again;
 *  `rowsOut` is how many rows reads were still out at the last rows draw. */
interface DetailsOpening {
  readonly drawn: number;
  readonly history: boolean;
  readonly identity: object;
  readonly issue: string;
  readonly press: boolean;
  readonly readsReady: boolean;
  readonly rows: boolean;
  readonly rowsRedrawn: number;
  readonly rowsOut: number;
}

/** One section's promises and bounds, owned by a single opening. */
interface DetailsSectionReads {
  pending: number;
  /** The pending reads the section never commits without, whatever its bounds. */
  requiredPending: number;
  ready: boolean;
  /** Whether a bound ended while a required read was still out. */
  timedOut: boolean;
  first: number | undefined;
  late: number | undefined;
}

/** Read readiness is independent of React's snapshot and of the acknowledgment paint. */
interface DetailsOpeningReads {
  /** Whether the acknowledgment's frame has run, or `FRAME_WAIT_MS` has passed without one. */
  ackFrameRan: boolean;
  ackPainted: boolean;
  painting: boolean;
  readonly opening: DetailsOpening;
  readonly rows: DetailsSectionReads;
  readonly history: DetailsSectionReads;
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
 * load does. A press's sections draw independently after the acknowledgment frame: rows and
 * history each in a task of its own, the second after the first one's frame
 * (`afterFrameAhead`), and the parts after the second section's frame (`afterComponents`). A
 * shut, navigation, or non-press opening that takes over an unfinished press cancels its read
 * task, acknowledgment wait, bounds and next stage.
 */
export class DetailsHold {
  #held: DetailsHeld = {};
  readonly #listeners = new Set<() => void>();
  readonly #readListeners = new Set<() => void>();
  #readTask: number | undefined;
  /** Ends the wait for the next stage of a press's opening, while one is out. */
  #stopStage: (() => void) | undefined;
  #openingReads: DetailsOpeningReads | undefined;
  #visit: { closed: boolean; following: string; owner: string | undefined } | undefined;

  /** Calls `listener` at each change of what the hold holds, until the answer is called. */
  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  /** Read starters alone observe read readiness; sending requests redraws no drawer component. */
  readonly subscribeReads = (listener: () => void): (() => void) => {
    this.#readListeners.add(listener);
    return () => {
      this.#readListeners.delete(listener);
    };
  };

  /** What the hold holds now: the same object until it changes. */
  readonly held = (): DetailsHeld => this.#held;

  /** Whether Details is open for `issue`. */
  isOpen(issue: string): boolean {
    return this.#held.opening?.issue === issue;
  }

  /** Selects the current owner and following without notifying open-state readers. */
  visit(owner: string | undefined, following: string): void {
    if (this.#visit === undefined || this.#visit.following !== following) {
      this.#visit = { closed: false, following, owner };
    } else {
      this.#visit.owner = owner;
    }
  }

  /** Whether a callback still belongs to the selected owner and following. */
  isCurrent(owner: string | undefined, following: string): boolean {
    return this.#visit?.owner === owner && this.#visit?.following === following;
  }

  /** The current following's explicit reader-close choice. */
  closedByReader(): boolean {
    return this.#visit?.closed === true;
  }

  /** Opens Details for `issue`, or shuts it for `cause`; `press` stages a toggle's opening. A
   *  non-press request during a staged opening draws every stage now, so its address or key
   *  measures the whole drawer. A request for an already complete opening changes nothing. */
  setOpen(
    issue: string,
    open: boolean,
    cause: MarginDrawerCause = "automatic",
    press = false
  ): void {
    const visit = this.#visit;
    if (visit?.owner === issue) {
      if (cause === "automatic" && open && visit.closed) return;
      if (cause === "reader") visit.closed = !open;
    }
    const current = this.#held.opening;
    if (open && current?.issue === issue) {
      if (press || !current.press || current.drawn >= DETAILS_STAGES.length) return;
    } else if (!open && current === undefined) return;
    this.#stopStage?.();
    this.#stopStage = undefined;
    this.#cancelReads();
    if (!open) {
      this.#set({ ...this.#held, opening: undefined });
      return;
    }
    const opening: DetailsOpening = {
      drawn: press ? 0 : DETAILS_STAGES.length,
      history: !press,
      identity: {},
      issue,
      press,
      readsReady: !press,
      rows: !press,
      rowsRedrawn: 0,
      rowsOut: 0,
    };
    if (press) {
      const section = (): DetailsSectionReads => ({
        first: undefined,
        late: undefined,
        pending: 0,
        ready: false,
        requiredPending: 0,
        timedOut: false,
      });
      const batch: DetailsOpeningReads = {
        ackFrameRan: false,
        ackPainted: false,
        history: section(),
        opening,
        painting: false,
        rows: section(),
      };
      this.#openingReads = batch;
      // Register before React can post its passive-effect task. Leaving the timer callback
      // clears act-read-attribution's activeTimer, including for the initial steps GET.
      this.#readTask = window.setTimeout(() => {
        queueMicrotask(() => this.#startReads(opening, batch));
      }, 0);
      this.#stopStage = this.#afterAck(batch);
    }
    this.#set({ ...this.#held, opening });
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

  /** Registers a promise only with the section and opening that still own its commit. A rows read
   *  draws the rows where none of theirs has, and draws drawn rows again; a history read holds
   *  its section within the bounds, and a `required` one past them, until it settles. */
  holdRead(
    opening: DetailsOpening,
    section: DetailsReadSection,
    read: Promise<unknown>,
    required = false
  ): void {
    const batch = this.#openingReads;
    if (batch === undefined || batch.opening.identity !== opening.identity) return;
    const group = batch[section];
    if (section === "rows") {
      group.pending += 1;
      const answered = () => {
        if (this.#openingReads !== batch) return;
        group.pending -= 1;
        if (group.ready) this.#redrawRows(batch);
        else this.#ready(batch, section);
      };
      void read.then(answered, answered);
      return;
    }
    if (group.ready) return;
    group.pending += 1;
    if (required) group.requiredPending += 1;
    const settled = () => {
      if (this.#openingReads !== batch || group.ready) return;
      group.pending -= 1;
      if (required) group.requiredPending -= 1;
      if (group.requiredPending === 0 && (group.pending === 0 || group.timedOut)) {
        this.#ready(batch, section);
      } else if (group.first === undefined && !group.timedOut) {
        // Once the last required read has answered, the rest of the section gets less time.
        const bound = required && group.requiredPending === 0 ? 40 : 80;
        group.first = window.setTimeout(() => this.#bound(batch, section), bound);
      }
    };
    void read.then(settled, settled);
  }

  #startReads(from: DetailsOpening, batch: DetailsOpeningReads): void {
    if (this.#held.opening !== from || this.#openingReads !== batch) return;
    this.#readTask = undefined;
    // No React store notification: readsReady changes only the prepared read starters.
    this.#held = { ...this.#held, opening: { ...from, readsReady: true } };
    for (const listener of [...this.#readListeners]) listener();
    if (this.#openingReads !== batch) return;
    // The acknowledgment's frame ran before this task, so it has painted: this task, which has
    // sent the reads first, says so rather than one queued behind React's passive effects.
    if (batch.ackFrameRan && !batch.ackPainted) {
      this.#stopStage?.();
      this.#stopStage = undefined;
      batch.ackPainted = true;
    }
    for (const section of ["rows", "history"] as const) {
      const group = batch[section];
      if (group.pending === 0) group.ready = true;
      else group.late = window.setTimeout(() => this.#bound(batch, section), 120);
    }
    this.#drawReady(batch);
  }

  /** Waits for the acknowledgment's frame, or `FRAME_WAIT_MS` without one, and marks it painted
   *  a task later, as `afterComponents` waits; `#startReads` marks it painted at once where that
   *  frame ran before the read task. Answers what cancels the wait. */
  #afterAck(batch: DetailsOpeningReads): () => void {
    let task: number | undefined;
    const go = () => {
      if (this.#openingReads !== batch || batch.ackFrameRan) return;
      batch.ackFrameRan = true;
      window.cancelAnimationFrame(frame);
      window.clearTimeout(late);
      task = window.setTimeout(() => {
        if (this.#openingReads !== batch || batch.ackPainted) return;
        this.#stopStage = undefined;
        batch.ackPainted = true;
        this.#drawReady(batch);
      }, 0);
    };
    const frame = window.requestAnimationFrame(go);
    const late = window.setTimeout(go, FRAME_WAIT_MS);
    return () => {
      window.cancelAnimationFrame(frame);
      window.clearTimeout(late);
      window.clearTimeout(task);
    };
  }

  /** A bound ends a section's wait, unless a required read of it is still out. */
  #bound(batch: DetailsOpeningReads, section: DetailsReadSection): void {
    if (this.#openingReads !== batch) return;
    const group = batch[section];
    if (group.requiredPending > 0) group.timedOut = true;
    else this.#ready(batch, section);
  }

  #ready(batch: DetailsOpeningReads, section: DetailsReadSection): void {
    if (this.#openingReads !== batch) return;
    const group = batch[section];
    window.clearTimeout(group.first);
    window.clearTimeout(group.late);
    group.ready = true;
    this.#drawReady(batch);
  }

  #cancelReads(): void {
    window.clearTimeout(this.#readTask);
    this.#readTask = undefined;
    const batch = this.#openingReads;
    if (batch === undefined) return;
    for (const group of [batch.rows, batch.history]) {
      window.clearTimeout(group.first);
      window.clearTimeout(group.late);
    }
    this.#openingReads = undefined;
  }

  /** Each section commits in a task of its own, including when both answers arrived before the
   *  ack paint; the second waits for the first one's frame - history, after the rows, then
   *  commits inside the callbacks of the frame after it - and the parts wait until the second
   *  section has painted. */
  #drawReady(batch: DetailsOpeningReads, inFrame = false): void {
    const from = this.#held.opening;
    if (this.#openingReads !== batch || !batch.ackPainted || batch.painting || !from) return;
    const section =
      !from.rows && batch.rows.ready
        ? "rows"
        : !from.history && batch.history.ready
          ? "history"
          : undefined;
    if (section === undefined && (!from.rows || !from.history)) return;
    // History after the rows commits in a frame's own callbacks, so that frame paints it at once
    // rather than after the tasks queued before it - TanStack's notifications among them. Rows
    // after history draw in their answer's task, as rows always do.
    if (section === "history" && from.rows && !inFrame) {
      batch.painting = true;
      this.#stopStage = inNextFrame(() => {
        if (this.#openingReads !== batch) return;
        this.#stopStage = undefined;
        batch.painting = false;
        this.#drawReady(batch, true);
      });
      return;
    }
    const opening: DetailsOpening = {
      ...from,
      ...(section === undefined ? {} : { [section]: true }),
      drawn: from.drawn + 1,
      rowsOut: batch.rows.pending,
    };
    batch.painting = true;
    flushSync(() => this.#set({ ...this.#held, opening }));
    if (this.#openingReads !== batch) return;
    if (section === undefined) {
      this.#cancelReads();
      return;
    }
    const release = () => {
      if (this.#openingReads !== batch) return;
      this.#stopStage = undefined;
      batch.painting = false;
      this.#drawReady(batch);
    };
    if (opening.rows && opening.history) {
      this.#stopStage = afterComponents(release);
      return;
    }
    // The other section's commit waits for this one's paint, then runs ahead of the tasks queued
    // before it - TanStack's notifications among them - rather than behind them.
    this.#stopStage = afterFrameAhead(release);
  }

  /** Draws the drawn rows again for a rows read that settled after they drew, at once and with
   *  no read listener told: rows that have not drawn yet read that answer as they draw. */
  #redrawRows(batch: DetailsOpeningReads): void {
    const from = this.#held.opening;
    if (this.#openingReads !== batch || from === undefined || !from.rows) return;
    this.#held = {
      ...this.#held,
      opening: { ...from, rowsOut: batch.rows.pending, rowsRedrawn: from.rowsRedrawn + 1 },
    };
    flushSync(() => {
      for (const listener of [...this.#listeners]) listener();
    });
  }

  #set(held: DetailsHeld): void {
    this.#held = held;
    for (const listener of [...this.#listeners]) listener();
    for (const listener of [...this.#readListeners]) listener();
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
  readonly following?: string;
}

/** Where the drawer's readers read it (`MarginSlotProvider`). */
interface DrawerSource {
  /** The drawer's stable part (`MarginDrawerControls`). */
  readonly controls: MarginDrawerControls;
  /** The drawer as it stands: the same object for as long as nothing it holds changes. */
  readonly drawer: () => MarginDrawer;
  /** The number of committed stages, or -1 while shut. */
  readonly drawn: () => number;
  /** -1 until the rows are drawn, then how many later rows reads drew them again. */
  readonly rowsDrawn: () => number;
  /** Whether the rows are drawn with no rows read of the opening still out, or the opening is
   *  drawn whole. */
  readonly rowsSettled: () => boolean;
  readonly stageDrawn: (stage: DetailsStage) => boolean;
  readonly subscribe: (listener: () => void) => () => void;
  readonly subscribeReads: (listener: () => void) => () => void;
}

/** What a reader of a drawer that never changes, or of none, subscribes to: nothing. */
const noChanges = (): (() => void) => () => undefined;

/** What a reader outside every drawer reads. */
const noDrawer = (): undefined => undefined;

/** The drawer of `issue` as `hold` holds it. `setOpen` and `setPage` stay the same for as long as
 *  the issue does, so an open or a shut draws no reader of `useMarginDrawerControls` again. */
function heldSource(hold: DetailsHold, issue: string | undefined, following: string): DrawerSource {
  const isOpen = () => issue !== undefined && hold.isOpen(issue);
  const closedByReader = () => hold.isCurrent(issue, following) && hold.closedByReader();
  const setOpen: MarginDrawer["setOpen"] = (open, cause, press = false) => {
    if (issue !== undefined && hold.isCurrent(issue, following)) {
      hold.setOpen(issue, open, cause, press);
    }
  };
  const setPage = (page: MarginDrawerPage | undefined) => hold.setPage(page);
  let last: MarginDrawer | undefined;
  return {
    controls: {
      closedByReader,
      get page() {
        return hold.held().page;
      },
      isOpen,
      setOpen,
      setPage,
    },
    drawer: () => {
      const { opening, page } = hold.held();
      const open = issue !== undefined && opening?.issue === issue;
      const pressed = open && opening?.press === true;
      const readsReady = open && opening?.readsReady === true;
      if (
        last === undefined ||
        last.open !== open ||
        last.pressed !== pressed ||
        last.readsReady !== readsReady ||
        last.page !== page
      ) {
        last = {
          closedByReader,
          holdRead:
            opening === undefined
              ? undefined
              : (section, read, required) => hold.holdRead(opening, section, read, required),
          open,
          page,
          pressed,
          readsReady,
          setOpen,
          setPage,
        };
      }
      return last;
    },
    drawn: () => {
      const opening = hold.held().opening;
      return opening !== undefined && opening.issue === issue ? opening.drawn : -1;
    },
    rowsDrawn: () => {
      const opening = hold.held().opening;
      return opening !== undefined && opening.issue === issue && opening.rows
        ? opening.rowsRedrawn
        : -1;
    },
    rowsSettled: () => {
      const opening = hold.held().opening;
      return (
        opening !== undefined &&
        opening.issue === issue &&
        opening.rows &&
        (opening.rowsOut === 0 || opening.drawn === DETAILS_STAGES.length)
      );
    },
    stageDrawn: (stage) => {
      const opening = hold.held().opening;
      if (opening === undefined || opening.issue !== issue) return false;
      return stage === "parts" ? opening.drawn === DETAILS_STAGES.length : opening[stage];
    },
    subscribe: hold.subscribe,
    subscribeReads: hold.subscribeReads,
  };
}

export const DrawerSourceContext = createContext<DrawerSource | undefined>(undefined);

/** The drawer's stable part (`MarginDrawerControls`), which an open or a close leaves as it was. */
export const MarginDrawerControlsContext = createContext<MarginDrawerControls | undefined>(
  undefined
);

/** A controlled reader of the same hold the shell uses, for standalone drawer hosts. */
export function useMarginDrawerState(owner: string | undefined): MarginDrawer {
  const following = useFollowing();
  const hold = useDetailsHold();
  hold.visit(owner, following);
  const source = useMemo(() => heldSource(hold, owner, following), [following, hold, owner]);
  useLayoutEffect(() => {
    hold.follow(owner);
  }, [hold, owner]);
  return useSyncExternalStore(source.subscribe, source.drawer);
}

/** The attribute the Details drawer and the control that opens it carry, so the outline can tell
 *  the focus moving to Details - where the facts of the node it leaves are read - from the focus
 *  leaving for the rest of the page (`IssueTree.tsx`'s `releaseFocus`). */
export const DETAILS_ATTRIBUTE = "data-details";

/**
 * The margin's slot and Details, held by the shell (`DetailsHold`): the provider never reads the
 * drawer, so an open or a shut draws neither the provider nor what it is handed again, only the
 * readers of the drawer.
 */
export function MarginSlotProvider({
  children,
  drawsSlot = false,
  held,
}: {
  children: ReactNode;
  /** Whether the margin is keeping a column for the page's panel right now. The shell answers
   *  it, because the shell holds the reader's collapse preference and the width. */
  drawsSlot?: boolean;
  /** Details as the shell holds it, the drawer the margin is on the new page's frame. */
  held?: HeldDetails;
}): ReactNode {
  const [fill, setFill] = useState<MarginFill | undefined>(undefined);
  const scrollBox = useRef<HTMLElement | null>(null);
  // A fill is a function, and React reads a function handed to a setter as an updater, so a
  // registration always wraps it in one.
  const register = useCallback((next: MarginFill | undefined) => setFill(() => next), []);
  const hold = held?.hold;
  const heldIssue = held?.issue;
  const following = held?.following ?? "";
  hold?.visit(heldIssue, following);
  const source = useMemo(
    () =>
      hold === undefined || heldIssue === undefined
        ? undefined
        : heldSource(hold, heldIssue, following),
    [following, heldIssue, hold]
  );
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
            <DetailsScrollBoxContext.Provider value={scrollBox}>
              <MarginFillContext.Provider value={fill}>{children}</MarginFillContext.Provider>
            </DetailsScrollBoxContext.Provider>
          </MarginDrawsSlotContext.Provider>
        </MarginDrawerControlsContext.Provider>
      </DrawerSourceContext.Provider>
    </MarginFillRegistry.Provider>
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

/** Whether Details is open, without subscribing to its page or opening-stage changes. */
export function useMarginDrawerOpen(enabled = true): boolean | undefined {
  const source = useContext(DrawerSourceContext);
  return useSyncExternalStore(enabled ? (source?.subscribe ?? noChanges) : noChanges, () =>
    enabled ? source?.controls.isOpen() : undefined
  );
}

/** The page's drawer metadata, without subscribing to opens, closes or opening stages. */
export function useMarginDrawerPage(): MarginDrawerPage | undefined {
  const source = useContext(DrawerSourceContext);
  return useSyncExternalStore(source?.subscribe ?? noChanges, () => source?.controls.page);
}

/**
 * Runs with committed inputs on the drawer's read notifications: a press queues its read-start
 * task before notifying React; other openings notify synchronously. Subscribing before checking
 * also covers an opening during registration. Stage advances keep the same read owners.
 */
export function useDetailsReadEffect(
  changed: (drawer: MarginDrawer | undefined, drawn: number) => void
): void {
  const source = useContext(DrawerSourceContext);
  useLayoutEffect(() => {
    const update = () => changed(source?.drawer(), source?.drawn() ?? -1);
    const stop = source?.subscribeReads(update);
    update();
    return stop;
  }, [changed, source]);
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
  return useSyncExternalStore(
    source?.subscribe ?? noChanges,
    () => source?.stageDrawn(stage) ?? false
  );
}

/**
 * -1 while Details' rows are not drawn, as `useDetailsDrawn("rows")` is false; once they are, how
 * many rows reads of a press's opening that settled after them drew them again. A reader is drawn
 * again by each of those answers, in that answer's own task, rather than by TanStack's later
 * notification.
 */
export function useDetailsRowsDrawn(): number {
  const source = useContext(DrawerSourceContext);
  return useSyncExternalStore(source?.subscribe ?? noChanges, () => source?.rowsDrawn() ?? -1);
}

/** Whether Details' rows are drawn with every rows read of a press's opening settled, or with the
 *  opening drawn whole: true from the draw where no press opened Details. The readers that adopt
 *  one opening read for several rows mount here together, before any of them releases it. */
export function useDetailsRowsSettled(): boolean {
  const source = useContext(DrawerSourceContext);
  return useSyncExternalStore(source?.subscribe ?? noChanges, () => source?.rowsSettled() ?? false);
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
