import { useEffect, useState, useSyncExternalStore } from "react";
import { flushSync } from "react-dom";

import { afterComponents } from "../../components/after-components";
import { paintAcrossTasks, type SliceYield } from "../../lib/paint-tasks";

/** How long `RowPaint`'s `#slices` draws rows before it yields their batch (`yield "page"`),
 *  which ends the task (`paintSlice`): it draws one row after another until this much time has
 *  passed, the last of them whole. What the task does after those rows - publishing their batch,
 *  placing the landing, the reader's row and the pending line, and reading the tree's geometry
 *  for the next slice (`#batch`) - is bounded neither by this nor by a document paint's bound
 *  (`lib/paint-tasks.ts`'s `SLICE_MS`). The bound is elapsed time, not a row count: rows have
 *  different bodies and controls. */
const ROW_SLICE_MS = 25;

/** How long the task of a reader's act on the tree goes on drawing the rows that act changes or
 *  brings, counted from the act's own render (`RowPaint`'s `actInCommit`) rather than from the
 *  first of those rows: the act's commit, its effects, the read before the rows and each row's
 *  draw with its effects all count against it, and the act's task draws no row once it has run
 *  this long (`#drawAct`). The rest of that task is bounded by what it drew, not by this clock:
 *  one tree render where the queue starts or ends there, the slice placing's reads and scroll,
 *  and the browser's layout and paint of the rows drawn, which took at most this long to draw.
 *  Measured with the CPU slowed two times, a zoom out that drew 160 rows with their bodies in one
 *  task took 258 ms of script and 170 ms more to lay them out and paint them; so this leaves the
 *  rest of an act's task three times its length under 200 ms, and an act on an outline of a few
 *  dozen rows is still drawn whole in its own task. */
const ACT_TASK_MS = 50;

/** The mark of the line an outline draws while it holds rows it has not drawn yet. */
export const ROW_PAINT_PENDING_ATTRIBUTE = "data-row-paint-pending";

/** A row the page's own focus is about to land on: the row is drawn, from its first draw, as the
 *  focus will leave it - focused, its body open, placing itself as that focus will - so the
 *  focus landing a frame later moves no row drawn under it. */
export interface Arrival {
  readonly key: string;
  readonly placesItself: boolean;
  /** The caller's live permission, read immediately before a row applies the arrival's props. */
  readonly mayFocus?: () => boolean;
}

/** What a tree places after a slice's batch (`RowPaint`'s `aroundSlices`). It reads the geometry
 *  it needs and makes any scroll that answers it - a scroll leaves the layout laid out - and
 *  answers its writes that change the layout, which run once the next slice's geometry is read. */
type SlicePlacing = () => () => void;

/** One outline's pending row draws. Each draw updates its own mounted React component.
 *  Only the first batch and batches needed by waiting tree effects publish another tree render. */
export class RowPaint {
  /** Each queued draw, in the order it was queued, with the key of the row it draws. */
  readonly #due = new Map<() => void, string>();
  /** The row the queue draws outward from (`drawFrom`), at its place in the outline's order. */
  #from: Place | undefined;
  readonly #listeners = new Set<() => void>();
  readonly #arrivals = new Map<string, Set<Arrival>>();
  readonly #arrivalWatchers = new Map<string, Set<() => void>>();
  /** Independent draw waits by row key; `undefined` waits for the next batch. */
  readonly #waits = new Map<string | undefined, Set<object>>();
  /** Geometry around each slice (`aroundSlices`), independent of tree renders. */
  #around: (() => SlicePlacing) | undefined;
  /** What the read for the next slice answered, held until that slice starts. */
  #upcoming: SlicePlacing | undefined;
  /** What the read for this slice answered, which places after the slice's batch. */
  #placing: SlicePlacing | undefined;
  #seen = false;
  /** Whether this batch drew a row the tree waits on. */
  #woken = false;
  #state = { pending: false };
  #stop: (() => void) | undefined;
  #drawing = false;
  #publishing = false;
  /** Until when, on the page's clock, a row rendered now is drawn in the commit being rendered
   *  rather than queued (`drawInCommit`); 0 while no commit asks it. */
  #inCommitUntil = 0;
  /** The rows a reader's act changed or brought that still wait to be drawn, which are drawn
   *  before every row but those an arrival or a wait needs (`#next`). */
  readonly #acted = new Set<string>();
  /** The row the last act's rows are drawn outward from (`actInCommit`). */
  #actFrom: Place | undefined;
  /** Whether the commit being rendered and laid out is a reader's act's (`actInCommit`). */
  #inAct = false;
  /** Whether that commit queued a row of the act's, which the act's task draws (`endCommit`). */
  #actQueued = false;
  /** The row the commit being rendered acts from (`actInCommit`), drawn in that commit's own
   *  task where it shows older props than its newest (`endCommit`). */
  #actAnchor: string | undefined;
  /** When the act being drawn was rendered, on the page's clock (`ACT_TASK_MS`). */
  #actStart = 0;
  /** The act's row `endCommit` drew, which `#drawAct` wakes a tree effect for where one waits
   *  on it. */
  #actPublished: string | undefined;
  /** The queued draws of rows the page already shows with older props (`add`). */
  readonly #shown = new Set<() => void>();

  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  };

  readonly snapshot = (): { readonly pending: boolean } => this.#state;

  /** Whether this synchronous batch publication has a held placing to run after its commit,
   *  in the same task before paint. Other commits place their own geometry, including a first
   *  batch whose preparatory read was dropped (`add`). */
  get placesAfterPublication(): boolean {
    return this.#publishing && this.#placing !== undefined;
  }

  /** Has the rows the commit being rendered changes or brings drawn in that commit rather than
   *  queued: those rendered within `ROW_SLICE_MS` of this call (`"slice"`), so a commit that
   *  brings thousands of rows still draws the rest in the queue's slices, or none (`"none"`). The
   *  tree asks it as it renders, and each of its commits ends it once laid out (`endCommit`). */
  drawInCommit(rows: "slice" | "none"): void {
    this.#inCommitUntil = rows === "slice" ? performance.now() + ROW_SLICE_MS : 0;
    this.#inAct = false;
    this.#actQueued = false;
  }

  /** Whether a row rendered now is drawn in the commit being rendered (`drawInCommit`). */
  drawsInCommit(): boolean {
    return performance.now() < this.#inCommitUntil;
  }

  /** Marks the commit being rendered as a reader's act on the tree, made from row `anchor`: the
   *  node the act names, or the row the reader is at. That commit draws no row but those that
   *  answer the act at once (`TreeRows.tsx`'s `drawsAtOnce`); every other row it changes or
   *  brings, and every row `under` the anchor still waiting to be drawn, is queued as the act's
   *  (`add`, `expedite`). The anchor's own row, shown with older props than its newest, is drawn
   *  in the commit's own task apart from the rest (`endCommit`), and the rest in the act's task
   *  as far as `ACT_TASK_MS` goes, nearest row `from` first - the anchor, or the row the reader is
   *  at where the act leaves the focus away from the anchor's row - in `keys`, the outline's rows
   *  in their order (`#drawAct`), then in the queue's slices before the rows no act needs. */
  actInCommit(
    anchor: string | undefined,
    keys: readonly string[],
    under: readonly string[],
    from: string | undefined
  ): void {
    if (!this.#inAct) this.#actStart = performance.now();
    this.#inCommitUntil = 0;
    this.#inAct = true;
    this.#actQueued = false;
    this.#actAnchor = anchor;
    this.#actFrom = placeIn(from, keys, this.#actFrom?.order);
    if (under.length === 0) return;
    const held = new Set(under);
    for (const key of this.#due.values()) {
      if (!held.has(key)) continue;
      this.#acted.add(key);
      this.#actQueued = true;
    }
  }

  /** Makes row `key`, queued already and changed again by the commit being laid out, one of the
   *  act's rows where that commit is a reader's act (`actInCommit`). */
  expedite(key: string): void {
    if (!this.#inAct) return;
    this.#acted.add(key);
    this.#actQueued = true;
  }

  /** Ends what the commit being laid out asked (`drawInCommit`, `actInCommit`), once every row's
   *  own layout effects have run. For a reader's act, the act's row, where the page shows it
   *  with older props than its newest - a fold control pressed on a row whose last change still
   *  waits, which keeps the focus where it was - is drawn now, in an update React makes before
   *  the page is painted, whatever waits or arrivals the queue holds and whatever time the rest
   *  takes; its row is drawn by its latest committed props, so the press's own held focus opens
   *  no body on it. The act's other rows are drawn in its task once this commit and its effects
   *  have placed the reader's row (`#drawAct`). */
  endCommit(): void {
    this.#inCommitUntil = 0;
    if (!this.#inAct) return;
    this.#inAct = false;
    const anchor = this.#actAnchor;
    this.#actAnchor = undefined;
    const queued = this.#actQueued;
    this.#actQueued = false;
    this.#actPublished = anchor !== undefined && this.#drawShown(anchor) ? anchor : undefined;
    if (queued || this.#actPublished !== undefined) queueMicrotask(() => this.#drawAct());
  }

  /** Takes the queued draw of row `key` off the queue and runs it, where it redraws a row the
   *  page shows with older props (`add`); answers whether it did. The draw only updates the
   *  row's state, which React draws once the effect that called this has run. */
  #drawShown(key: string): boolean {
    for (const [draw, queued] of this.#due) {
      if (queued !== key || !this.#shown.has(draw)) continue;
      this.#due.delete(draw);
      this.#shown.delete(draw);
      this.#acted.delete(key);
      draw();
      return true;
    }
    return false;
  }

  /** Draws row `key` as the page's own focus will leave it, and before the rows nothing needs
   *  (`#next`), until the answer is handed to `arrived`. Each call is its own arrival, so two
   *  landings on one row stay apart. */
  arrive(key: string, placesItself: boolean, mayFocus?: () => boolean): Arrival {
    const arrival = { key, mayFocus, placesItself };
    holdIn(this.#arrivals, key, arrival);
    this.#arrivalChanged(key);
    return arrival;
  }

  /** Ends `arrival`: its row is drawn by its own props again. */
  arrived(arrival: Arrival): void {
    const held = this.#arrivals.get(arrival.key);
    if (held?.delete(arrival) !== true) return;
    if (held.size === 0) this.#arrivals.delete(arrival.key);
    this.#arrivalChanged(arrival.key);
  }

  /** The arrival row `key` is drawn by, the same value while its arrivals are unchanged. */
  arrivalOf(key: string): Arrival | undefined {
    return this.#arrivals.get(key)?.values().next().value;
  }

  /** Calls `changed` whenever row `key`'s arrivals change, until the answer is called. */
  watchArrival(key: string, changed: () => void): () => void {
    return holdIn(this.#arrivalWatchers, key, changed);
  }

  /** Publishes batches that draw any of `keys`, which are drawn before the rows nothing needs
   *  (`#next`), or the next batch when `keys` is omitted. Each registration has an independent,
   *  idempotent release. */
  awaitDraw(keys?: readonly string[]): () => void {
    const wait: object = {};
    const rows: readonly (string | undefined)[] = keys ?? [undefined];
    const ends = rows.map((key) => holdIn(this.#waits, key, wait));
    return () => {
      for (const end of ends) end();
    };
  }

  /** Registers geometry around every slice. `read` reads what the slice's placing needs before
   *  the slice draws any row, where the layout is laid out already, so no slice starts by laying
   *  the page out: for a queue's first slice in a task of its own before it (`add`), and for each
   *  slice after that in the batch before it, between that batch placing's reads and its writes
   *  (`#batch`). A slice that follows in a zero-delay task gets no frame, and so no layout, of its
   *  own first. `readAgain` takes the read again until the slice starts. The placing it answers
   *  runs after the slice's batch, in the same task before paint. The tree owns one callback; a
   *  later registration replaces it. */
  aroundSlices(read: () => SlicePlacing): () => void {
    this.#around = read;
    return () => {
      if (this.#around === read) this.#around = undefined;
    };
  }

  /** Takes the read for the next slice again (`aroundSlices`), where one is held: what it read
   *  has moved since - the tree listens with this for a scroll or a focus change - and the slice
   *  is to start from the page as it stands. A slice under way holds the read it started from, so
   *  what moves during it is its placing's to answer. */
  readonly readAgain = (): void => {
    if (this.#upcoming !== undefined) this.#upcoming = this.#around?.();
  };

  #arrivalChanged(key: string): void {
    for (const changed of this.#arrivalWatchers.get(key) ?? []) changed();
  }

  /** Draws the queued rows outward from row `key`: that row first, then the rows nearest it in
   *  `keys`, the outline's rows in their order, one below it before one above it at the same
   *  distance. Where `key` is undefined, or not in `keys`, the rows are drawn from the top, in
   *  the order they were queued. Either way a row an arrival or a wait needs comes first
   *  (`#next`). The tree asks this at each of its commits, mostly with the rows it gave the last
   *  time, whose places are then kept rather than taken again. */
  drawFrom(key: string | undefined, keys: readonly string[]): void {
    this.#from = placeIn(key, keys, this.#from?.order);
  }

  /** Queues `draw`, the draw of row `key`, at the end of the queue, and starts drawing where
   *  nothing is pending, or, in a reader's act's commit, makes it one of the act's rows, which the
   *  act's task draws (`actInCommit`). `shown` says the page shows the row already, with older
   *  props than the draw gives it. Answers its release, which takes the draw off the queue and
   *  stops the drawing where nothing else is queued. A row waiting to be drawn keeps the one
   *  registration it made, whatever its props become, so it keeps its place, and its callback
   *  reads its latest committed props (`TreeRows.tsx`'s `QueuedNodeRow`). */
  add(key: string, draw: () => void, shown = false): () => void {
    this.#due.set(draw, key);
    if (shown) this.#shown.add(draw);
    if (this.#inAct) {
      this.#acted.add(key);
      this.#actQueued = true;
    } else if (!this.#state.pending) {
      this.#publish(true);
      this.#start();
    }
    return () => {
      this.#due.delete(draw);
      this.#shown.delete(draw);
      this.#acted.delete(key);
      if (this.#due.size !== 0 || this.#drawing) return;
      this.#stop?.();
      this.#stop = undefined;
      this.#upcoming = undefined;
      if (this.#state.pending) this.#publish(false);
    };
  }

  /** Draws the queue across tasks, its first slice in the task after the frame after this one,
   *  under the pending state the caller has published. */
  #start(): void {
    this.#seen = false;
    this.#woken = false;
    // The first slice's read, in a task of its own (`aroundSlices`). Set before the frame the
    // slice waits for, it runs before the slice's task unless the browser holds it back (a
    // nested timer's 4 ms): a read not taken by then is dropped, and that slice holds nothing
    // rather than lay the page out as it starts. Once cancelled it reads nothing, even where
    // its timer fires after all (`afterComponents`).
    let reading = true;
    const read = window.setTimeout(() => {
      if (reading) this.#upcoming = this.#around?.();
    }, 0);
    const stopReading = () => {
      reading = false;
      window.clearTimeout(read);
    };
    // The pending line must reach a paint before any NodeRow is mounted.
    const painting = afterComponents(() => {
      stopReading();
      let running = true;
      const stop = paintAcrossTasks(this.#slices(), this.#batch, () => {
        running = false;
        this.#stop = undefined;
        this.#upcoming = undefined;
        this.#publish(false);
      });
      if (running) this.#stop = stop;
    });
    this.#stop = () => {
      stopReading();
      painting();
    };
  }

  *#slices(): Generator<SliceYield> {
    while (this.#due.size > 0) {
      // The read for this slice, taken before it started (`aroundSlices`): none is taken here.
      this.#placing = this.#upcoming;
      this.#upcoming = undefined;
      const until = performance.now() + ROW_SLICE_MS;
      do {
        const draw = this.#next();
        if (draw === undefined) break;
        this.#drawOne(draw);
      } while (this.#due.size > 0 && performance.now() < until);
      yield "page";
    }
  }

  /** Draws one queued row, taking it off the queue first. */
  #drawOne(draw: () => void): void {
    // Capture the key before removing the queued draw.
    const key = this.#due.get(draw);
    this.#due.delete(draw);
    this.#shown.delete(draw);
    if (key !== undefined) this.#acted.delete(key);
    this.#drawing = true;
    try {
      flushSync(draw);
    } finally {
      this.#drawing = false;
    }
    // flushSync also runs pending effects, which may have just registered a wait for this row.
    if (key !== undefined && this.#waits.has(key)) this.#woken = true;
  }

  /** The queued draw to run next. A row an arrival or a wait needs (`arrive`, `awaitDraw`) comes
   *  before every other: the row the page's own focus is about to land on, the row a key, a zoom
   *  or the Contents list takes the reader to, and the tree's tab stop. A row a reader's act
   *  changed or brought (`actInCommit`) comes next, the one nearest the act's row first, and
   *  every other row after those. Among the rows needed, and among the rest, it is the first
   *  queued where no row is drawn from, else the one whose row is nearest the row drawn from
   *  (`drawFrom`). With `actOnly`, no other row is drawn: undefined where only those are left. */
  #next(actOnly = false): (() => void) | undefined {
    // A wait for the next batch (`awaitDraw()`) names no row, so it needs none.
    const needs =
      this.#arrivals.size > 0 || this.#waits.size > (this.#waits.has(undefined) ? 1 : 0);
    if (!actOnly && this.#from === undefined && !needs && this.#acted.size === 0) {
      return this.#due.keys().next().value;
    }
    let next: (() => void) | undefined;
    // 0 for a row needed, 1 for an act's row, 2 for any other.
    let nextTier = Number.POSITIVE_INFINITY;
    let nearest = Number.POSITIVE_INFINITY;
    for (const [draw, key] of this.#due) {
      const tier =
        needs && (this.#arrivals.has(key) || this.#waits.has(key))
          ? 0
          : this.#acted.has(key)
            ? 1
            : 2;
      if (tier > nextTier) continue;
      const rank = rankFrom(tier === 1 ? this.#actFrom : this.#from, key);
      if (tier < nextTier || rank < nearest) {
        next = draw;
        nextTier = tier;
        nearest = rank;
      }
    }
    return actOnly && nextTier === 2 ? undefined : next;
  }

  readonly #batch = (): void => {
    if (!this.#seen || this.#woken || this.#waits.has(undefined)) {
      this.#seen = true;
      this.#woken = false;
      this.#drawing = true;
      this.#publishing = true;
      try {
        flushSync(() => this.#publish(true));
      } finally {
        this.#publishing = false;
        this.#drawing = false;
      }
    }
    // Run after any published commit and its effects have finished changing the rows: the
    // placing's reads and its scroll, then the next slice's read while the layout those reads
    // laid out still stands, then the placing's writes that change it.
    const placing = this.#placing;
    this.#placing = undefined;
    const write = placing?.();
    this.#upcoming = this.#around?.();
    write?.();
  };

  /** The reader's act's own slice, in the task of the act, once its commit and that commit's
   *  effects have placed the reader's row (`endCommit`): the rows the act changed or brought,
   *  and any row a wait needs, nearest the act's row first, while the act's task has run less
   *  than `ACT_TASK_MS` since the act's render; then the tree's placing, as after a slice's batch.
   *  The rest stay queued before the rows no act needs, for the queue's slices, which start here
   *  where nothing was pending and end here where the act's rows were the last. */
  #drawAct(): void {
    const idle = !this.#state.pending;
    // A tree effect waiting on the act's row, which its commit drew (`endCommit`), runs again.
    const published = this.#actPublished;
    this.#actPublished = undefined;
    if (published !== undefined && this.#waits.has(published)) this.#woken = true;
    const until = this.#actStart + ACT_TASK_MS;
    const acting = this.#next(true) !== undefined && performance.now() < until;
    if (acting) {
      this.#placing = this.#around?.();
      while (performance.now() < until) {
        const draw = this.#next(true);
        if (draw === undefined) break;
        this.#drawOne(draw);
      }
    }
    const left = this.#due.size > 0;
    // The queue's state changes here where the act's rows started or ended it.
    if (!left && !idle) {
      this.#stop?.();
      this.#stop = undefined;
    }
    // A tree render where the queue's state changes, or where a tree effect waits on a row
    // drawn here, held as a batch's is (`placesAfterPublication`).
    if (left === idle || this.#woken || this.#waits.has(undefined)) {
      this.#woken = false;
      this.#drawing = true;
      this.#publishing = true;
      try {
        flushSync(() => this.#publish(left));
      } finally {
        this.#publishing = false;
        this.#drawing = false;
      }
    }
    if (acting) {
      const placing = this.#placing;
      this.#placing = undefined;
      const write = placing?.();
      this.#upcoming = left && !idle ? this.#around?.() : undefined;
      write?.();
    }
    if (idle && this.#due.size > 0) {
      if (!this.#state.pending) this.#publish(true);
      this.#start();
    }
  }

  /** Cancels queued work and releases the tree's arrivals, waits and geometry callback. */
  stop(): void {
    this.#stop?.();
    this.#stop = undefined;
    this.#due.clear();
    this.#arrivals.clear();
    this.#waits.clear();
    this.#around = undefined;
    this.#upcoming = undefined;
    this.#placing = undefined;
    this.#seen = false;
    this.#woken = false;
    this.#acted.clear();
    this.#shown.clear();
    this.#actFrom = undefined;
    this.#actAnchor = undefined;
    this.#actPublished = undefined;
    this.#inAct = false;
    this.#actQueued = false;
    this.#inCommitUntil = 0;
    this.#state = { pending: false };
  }

  #publish(pending: boolean): void {
    this.#state = { pending };
    for (const listener of this.#listeners) listener();
  }
}

/** Registers a value under its key and returns an idempotent release. */
function holdIn<K, V>(sets: Map<K, Set<V>>, key: K, value: V): () => void {
  const held = sets.get(key) ?? new Set<V>();
  held.add(value);
  sets.set(key, held);
  return () => {
    if (held.delete(value) && held.size === 0 && sets.get(key) === held) sets.delete(key);
  };
}

/** A row's place in the outline's order (`RowPaint`'s `drawFrom`). */
interface Place {
  readonly at: number;
  readonly order: ReadonlyMap<string, number>;
}

/** Row `key`'s place in `keys`, the outline's rows in their order, or undefined where `key` is
 *  undefined or not among them. The order `held` gives is kept where it is exactly the places
 *  `keys` gives: each key at its index and nothing else. A repeated key cannot stand at two
 *  indices, so `keys` holding one takes its places again, the repeated key at its last. */
function placeIn(
  key: string | undefined,
  keys: readonly string[],
  held: ReadonlyMap<string, number> | undefined
): Place | undefined {
  if (key === undefined) return undefined;
  const order =
    held !== undefined &&
    held.size === keys.length &&
    keys.every((each, index) => held.get(each) === index)
      ? held
      : new Map(keys.map((each, index) => [each, index]));
  const at = order.get(key);
  return at === undefined ? undefined : { at, order };
}

/** How near row `key` is to `from`: 0 for that row, then 1, 3, 5... below it and 2, 4, 6...
 *  above it; every row the same where none is drawn from, so the first queued is taken. */
function rankFrom(from: Place | undefined, key: string): number {
  if (from === undefined) return 0;
  const at = from.order.get(key);
  if (at === undefined) return Number.POSITIVE_INFINITY;
  return at >= from.at ? Math.max(0, 2 * (at - from.at) - 1) : 2 * (from.at - at);
}

/** Draws row `key` as the page's own focus will leave it (`RowPaint`'s `arrive`), before the rows
 *  nothing waits on (`#next`), and wakes the effect that calls this in the batch that draws it
 *  (`awaitDraw`), until the answer is called. `movedOn` is the caller's own live permission watch:
 *  once it aborts, the row is drawn by its own props again. `mayFocus` is also read immediately
 *  before applying those overrides, since permission can change without an event. The wait stays,
 *  so the batch that draws the row runs the effect again and finds the move ended. */
export function arriveWhileWaiting(
  paint: RowPaint,
  key: string,
  placesItself: boolean,
  movedOn: AbortSignal | undefined,
  mayFocus?: () => boolean
): () => void {
  const arrival = paint.arrive(key, placesItself, mayFocus);
  const drawn = paint.awaitDraw([key]);
  const end = () => paint.arrived(arrival);
  if (movedOn?.aborted === true) end();
  else movedOn?.addEventListener("abort", end, { once: true });
  return () => {
    movedOn?.removeEventListener("abort", end);
    end();
    drawn();
  };
}

/** Draws row `key` as a landing will leave it (`RowPaint`'s `arrive`) until `landing` ends, by
 *  its frame or by the reader's act. */
export function arriveUntil(
  paint: RowPaint,
  key: string,
  placesItself: boolean,
  landing: AbortSignal
): void {
  if (landing.aborted) return;
  const arrival = paint.arrive(key, placesItself);
  landing.addEventListener("abort", () => paint.arrived(arrival), { once: true });
}

/** Cancels the frame the opening asked to focus a row in, and ends the arrival that row is drawn
 *  by until then. */
export function cancelNext(
  paint: RowPaint,
  next: { readonly arrival: Arrival; readonly frame: number }
): void {
  cancelAnimationFrame(next.frame);
  paint.arrived(next.arrival);
}

/** The queue and its committed batches, shared by one tree and its rows (`TreeRows.tsx`). */
export function useRowPaint(): {
  readonly paint: RowPaint;
  readonly pending: boolean;
} {
  const [paint] = useState(() => new RowPaint());
  const { pending } = useSyncExternalStore(paint.subscribe, paint.snapshot);
  useEffect(() => () => paint.stop(), [paint]);
  return { paint, pending };
}
