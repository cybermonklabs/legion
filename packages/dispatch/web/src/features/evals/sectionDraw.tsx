import {
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

/** How long a section waiting below the first screen waits for the page to be idle before it draws
 *  anyway (`requestIdleCallback`'s `timeout`), so every section is drawn within the ruling's 2 s
 *  of the navigation with no scroll, however busy the page stays. */
const IDLE_TIMEOUT_MS = 250;

/** How long a section that shows its box waits for every section to be settled, and for the first
 *  screen to be presented, before the page's idle time draws it anyway: a view that never answers
 *  (refused late, or held back) must not keep the sections around it from drawing within the
 *  ruling's 2 s. */
const SETTLE_WAIT_MS = 1000;

/**
 * Whether the charts of the section around draw their marks (a chart's bars, lines and points),
 * or only their frame: the same elements at the same size, with nothing drawn in them. A chart
 * outside a section that holds its drawing back (anywhere but the Evals tab, or a part a test
 * renders alone) draws at once.
 */
const ChartsDrawn = createContext(true);

/** Whether the charts here draw their marks (`ChartsDrawn`). */
export function useChartsDrawn(): boolean {
  return useContext(ChartsDrawn);
}

/** Holds something of the section around back while a part of it waits: the hold, given back by
 *  the function it returns. */
type Hold = () => () => void;

/** The holds on the box of the section around (a CI job list's items view, whose answer sets its
 *  size) and on its drawing (its code, while it has not loaded). */
const SectionHolds = createContext<{ readonly box: Hold; readonly draw: Hold } | null>(null);

/**
 * Holds the box of the section around back while `waiting`: the section shows its box, and is
 * planned, only once nothing in it waits any more, so its box has the size it has once drawn
 * (INFRA-979's ruling (A), item 4). Outside a section it holds nothing.
 */
export function useHoldBox(waiting: boolean): void {
  const holds = useContext(SectionHolds);
  useLayoutEffect(() => (waiting && holds !== null ? holds.box() : undefined), [holds, waiting]);
}

/**
 * Holds the drawing of the section around back while `waiting`: the section shows its box, at the
 * size it draws at, but the plan draws its charts only once nothing holds it, as with a section
 * whose code has not loaded yet (`LaterSection`, EvalsTab.tsx), wherever it lies. Outside a
 * section it holds nothing.
 */
export function useHoldDraw(waiting: boolean): void {
  const holds = useContext(SectionHolds);
  useLayoutEffect(() => (waiting && holds !== null ? holds.draw() : undefined), [holds, waiting]);
}

/** Whether the section around lies where the plan would draw its charts at once were nothing to
 *  hold its drawing back (`useHoldDraw`): any part of it in the viewport, every section above it
 *  settled. A part that holds the drawing for its code (`LaterSection`, EvalsTab.tsx) asks for
 *  that code at once where this is so, and not before the page's first paint otherwise. */
const InFirstScreen = createContext(false);

/** Whether the section around lies in the first screen (`InFirstScreen`). */
export function useInFirstScreen(): boolean {
  return useContext(InFirstScreen);
}

/** One section of the plan: its element, where it stands, and what draws it. */
interface PlannedSection {
  element: HTMLElement;
  /** Whether it lies where it stays for every section below it: its views have answered or been
   *  refused, or none is served. A part that still holds its box back (`useHoldBox`) only grows
   *  it, which moves a section below that lies out of the viewport further out. */
  settled: boolean;
  /** Whether it shows its box: it is settled, and nothing in it holds its box back
   *  (`useHoldBox`). */
  shown: boolean;
  /** Whether it shows its box, has not drawn its charts yet, and nothing holds its drawing back
   *  (`useHoldDraw`). */
  waiting: boolean;
  /** Whether it shows its box, has not drawn its charts yet, and something holds its drawing back
   *  (`useHoldDraw`): its code, while it has not loaded. */
  held: boolean;
  /** Whether it has drawn its charts. */
  drawn: boolean;
  /** Draws its charts. */
  readonly draw: () => void;
  /** Tells the section that it lies in the first screen (`InFirstScreen`). */
  readonly reach: () => void;
  /** Whether it has told that. */
  reached: boolean;
}

/** The plan of the tab's sections' drawing, which each section tells where it stands. A stopped
 *  plan that starts again, as StrictMode's second mount starts it, plans the sections that tell it
 *  where they stand and says the first screen and every section drawn as a new plan would. */
interface DrawPlan {
  readonly update: (section: PlannedSection) => void;
  readonly remove: (section: PlannedSection) => void;
  readonly start: () => void;
  readonly stop: () => void;
}

const SectionDrawPlan = createContext<DrawPlan | null>(null);

/** Whether any part of `element` lies in the viewport now: a section with a part in it draws its
 *  charts at once. An element the DOM lays out nowhere (a unit test's) lies at the viewport's top
 *  corner, so it is in it. */
function inViewport(element: Element): boolean {
  const rect = element.getBoundingClientRect();
  return (
    rect.top < window.innerHeight &&
    rect.bottom >= 0 &&
    rect.left < window.innerWidth &&
    rect.right >= 0
  );
}

/** Runs `run` once the page is idle, or after IDLE_TIMEOUT_MS at the latest; where the browser
 *  has no idle callback, on the next turn of the event loop. The function it returns cancels it. */
function whenIdle(run: () => void): () => void {
  if (typeof requestIdleCallback === "function") {
    const handle = requestIdleCallback(run, { timeout: IDLE_TIMEOUT_MS });
    return () => cancelIdleCallback(handle);
  }
  const handle = setTimeout(run, 0);
  return () => clearTimeout(handle);
}

/**
 * The plan by which the Evals tab draws its sections (INFRA-979's ruling (A)). A section whose
 * views have answered shows its header and its box: one element of the height it draws at
 * (`SectionBox`, `sectionSizes.ts`). The section that leads the page draws
 * its charts with its box, in the commit that shows it (`useSectionDraw`'s `leads`). Once every
 * section above it is settled, so that it lies where it stays or only moves down, any other
 * section with any part in the viewport draws its charts at once, in the commit that showed its
 * box, before the browser paints. Every other one waits: once every section is settled, or
 * SETTLE_WAIT_MS after the first box was shown while one still is not, the waiting ones draw one
 * at a time in the page's idle time, in the order of the page, each in an idle callback of its
 * own, once the first screen the plan said drawn (`firstScreenDrawn`) has been presented: two
 * animation frames after it said so, as `firstScreenDrawn` of `firstPaint.ts` reads it, or
 * SETTLE_WAIT_MS after a section first waited to draw where that has not come (a box held back
 * keeps the first screen from being said drawn). The browser may run an idle callback before it
 * renders the next frame, and a section drawn in one then delays the presentation of the first
 * screen. One the reader scrolls into view before then draws as it comes into view. The plan
 * says, once each, after the task that made it so: that the first screen is drawn
 * (`firstScreenDrawn`), once every section it plans shows its box, each in the viewport drawn
 * unless its drawing is held (`useHoldDraw`), or once it waits for that no more; and that every
 * section it plans has drawn (`everySectionDrawn`).
 * A section whose drawing is held back (`useHoldDraw`) that lies where the plan would draw it at
 * once, any part of it in the viewport and every section above it settled, is told so, once
 * (`reach`), so that what holds it, its code, is asked for at once.
 */
function createDrawPlan(firstScreenDrawn: () => void, everySectionDrawn: () => void): DrawPlan {
  const sections = new Set<PlannedSection>();
  let cancelIdle: (() => void) | null = null;
  let observer: IntersectionObserver | null = null;
  // Whether the plan still waits for every section to be settled before it draws the waiting
  // ones, and the timer that ends that wait.
  let patient = true;
  let patience: ReturnType<typeof setTimeout> | null = null;
  // Whether the plan has said the first screen drawn, and every section, or is about to see
  // whether either is.
  let toldFirstScreen = false;
  let toldEverySection = false;
  let telling = false;
  // Whether the first screen the plan told drawn has been presented (two animation frames after
  // it told it, or SETTLE_WAIT_MS after a section first waited to draw where that has not come: a
  // box held back keeps the first screen from being told drawn), the cancelling of the frames
  // that wait for that, and the timer that ends that wait. Until then the plan drains no waiting
  // section in the page's idle time, which the browser may run before it renders the frame that
  // shows the first screen.
  let presented = false;
  let cancelFrames: (() => void) | null = null;
  let presentation: ReturnType<typeof setTimeout> | null = null;
  // Whether the plan was stopped (its tab unmounted, or StrictMode's first mount undone).
  let stopped = false;
  const inOrder = () =>
    [...sections].sort((a, b) =>
      a.element.compareDocumentPosition(b.element) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1
    );
  /** Says the first screen drawn, and every section drawn, where each is, once the code under
   *  way has run: a commit plans each of its sections in a layout effect of its own, so a section
   *  planned in its own effect is seen with every section that commit planned, each one in the
   *  viewport drawn by the last of those effects. */
  const tellOnceDrawn = () => {
    if (toldEverySection || telling) return;
    telling = true;
    queueMicrotask(() => {
      telling = false;
      if (toldEverySection || sections.size === 0) return;
      const planned = [...sections];
      if (!toldFirstScreen && (!patient || planned.every((one) => one.shown))) {
        toldFirstScreen = true;
        firstScreenDrawn();
        awaitPresented();
      }
      if (!planned.every((one) => one.drawn)) return;
      toldEverySection = true;
      everySectionDrawn();
    });
  };
  const drawNow = (section: PlannedSection, draw: (run: () => void) => void) => {
    section.waiting = false;
    section.drawn = true;
    observer?.unobserve(section.element);
    draw(section.draw);
    tellOnceDrawn();
  };
  /** Whether every section above `section` is settled, or the plan waits for that no more. */
  const settledAbove = (section: PlannedSection) => {
    const ordered = inOrder();
    return !patient || ordered.slice(0, ordered.indexOf(section)).every((one) => one.settled);
  };
  const watch = () => {
    if (observer !== null || typeof IntersectionObserver === "undefined") return observer;
    observer = new IntersectionObserver((entries) => {
      for (const entry of entries) {
        const section = [...sections].find((one) => one.element === entry.target);
        if (entry.isIntersecting && section?.waiting && settledAbove(section))
          drawNow(section, (draw) => draw());
      }
    });
    return observer;
  };
  const drainWhenIdle = () => {
    if (cancelIdle !== null) return;
    cancelIdle = whenIdle(() => {
      cancelIdle = null;
      const next = inOrder().find((section) => section.waiting);
      if (next === undefined) return;
      // Drawn inside this idle callback, so the next waits for the page to be idle again.
      drawNow(next, (draw) => flushSync(draw));
      if ([...sections].some((section) => section.waiting)) drainWhenIdle();
    });
  };
  const replan = () => {
    let above = true;
    for (const section of inOrder()) {
      // A section's layout effect plans, so a draw here renders before the browser paints.
      if (section.waiting && above && inViewport(section.element))
        drawNow(section, (draw) => draw());
      // A section held back that lies where the plan would draw it now is told so, once: its code
      // is asked for with the first paint's, not after it (`useInFirstScreen`).
      if (section.held && !section.reached && above && inViewport(section.element)) {
        section.reached = true;
        section.reach();
      }
      if (section.waiting) watch()?.observe(section.element);
      above &&= section.settled;
    }
    const waiting = [...sections].some((section) => section.waiting);
    if (waiting && (above || !patient)) {
      // Before the first screen is presented it arms nothing in idle time: the plan replans once
      // it is, or once SETTLE_WAIT_MS has passed without it (the timer armed here).
      if (presented) drainWhenIdle();
      else if (presentation === null) {
        presentation = setTimeout(() => {
          presentation = null;
          presented = true;
          replan();
        }, SETTLE_WAIT_MS);
      }
    } else if (waiting && patience === null)
      patience = setTimeout(() => {
        patient = false;
        replan();
        tellOnceDrawn();
      }, SETTLE_WAIT_MS);
  };
  /** Replans once the first screen the plan told drawn has been presented: two animation frames
   *  after it told it, as `firstScreenDrawn` of `firstPaint.ts` reads the presentation. */
  const awaitPresented = () => {
    let frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() => {
        cancelFrames = null;
        clearTimeout(presentation ?? undefined);
        presentation = null;
        presented = true;
        replan();
      });
    });
    cancelFrames = () => cancelAnimationFrame(frame);
  };
  return {
    remove: (section) => {
      if (!sections.delete(section)) return;
      observer?.unobserve(section.element);
      replan();
      tellOnceDrawn();
    },
    start: () => {
      // A new plan is started already: only a stopped one starts again.
      if (!stopped) return;
      stopped = false;
      patient = true;
      presented = false;
      clearTimeout(presentation ?? undefined);
      presentation = null;
      toldFirstScreen = false;
      toldEverySection = false;
      replan();
      tellOnceDrawn();
    },
    stop: () => {
      stopped = true;
      cancelFrames?.();
      cancelFrames = null;
      clearTimeout(presentation ?? undefined);
      presentation = null;
      cancelIdle?.();
      cancelIdle = null;
      clearTimeout(patience ?? undefined);
      patience = null;
      observer?.disconnect();
      observer = null;
      sections.clear();
      toldFirstScreen = true;
      toldEverySection = true;
    },
    update: (section) => {
      sections.add(section);
      replan();
      tellOnceDrawn();
    },
  };
}

/** Draws the Evals tab's sections inside by one plan (`createDrawPlan`), as INFRA-979's ruling
 *  (A) on where the tab's first paint ends says
 *  (dispatch://INFRA-2918/comment/75af800e-9db9-47d9-9c4d-427b0cff36c0), and calls, each as it
 *  was when the plan was made, `onFirstScreenDrawn` once the first screen is drawn (every section
 *  shows its box, each in the viewport its charts) and `onEverySectionDrawn` once each section it
 *  plans has drawn its charts. */
export function SectionDrawing({
  children,
  onEverySectionDrawn,
  onFirstScreenDrawn,
}: {
  children: ReactNode;
  onEverySectionDrawn?: () => void;
  onFirstScreenDrawn?: () => void;
}): ReactNode {
  const [plan] = useState(() =>
    createDrawPlan(
      () => onFirstScreenDrawn?.(),
      () => onEverySectionDrawn?.()
    )
  );
  useLayoutEffect(() => {
    plan.start();
    return () => plan.stop();
  }, [plan]);
  return <SectionDrawPlan.Provider value={plan}>{children}</SectionDrawPlan.Provider>;
}

/** What `useSectionDraw` gives a section: whether it draws its charts, whether it lies in the
 *  first screen (`InFirstScreen`), and the holds its parts take on its box and on its drawing
 *  (`SectionCharts`). */
interface SectionDraw {
  readonly drawn: boolean;
  readonly inFirstScreen: boolean;
  readonly holds: { readonly box: Hold; readonly draw: Hold };
}

/** What a section's parts read of it: whether its charts draw (`useChartsDrawn`), whether it lies
 *  in the first screen (`useInFirstScreen`), and the holds they take on its box (`useHoldBox`)
 *  and on its drawing (`useHoldDraw`). */
export function SectionCharts({
  children,
  draw,
}: {
  children: ReactNode;
  draw: SectionDraw;
}): ReactNode {
  return (
    <SectionHolds.Provider value={draw.holds}>
      <ChartsDrawn.Provider value={draw.drawn}>
        <InFirstScreen.Provider value={draw.inFirstScreen}>{children}</InFirstScreen.Provider>
      </ChartsDrawn.Provider>
    </SectionHolds.Provider>
  );
}

/**
 * Where one section of the Evals tab stands in the tab's plan (`createDrawPlan`): whether it draws
 * its charts yet (`drawn`, at once outside a plan). Its element (`element`) is `settled` once its
 * views have answered or been refused, or none is served, and it shows its `box` once it is
 * settled and drawn (not hidden) and nothing in it holds the box back (`useHoldBox`); the plan
 * draws its charts from then on, once nothing in it holds its drawing back (`useHoldDraw`). The
 * section that `leads` the page, the first of its sections, draws its charts from its first
 * render, so its box and its charts come in one commit: a page opens at its top, where that
 * section lies, and the plan reads no layout to learn it, nor renders the section a second time
 * before the browser paints; nothing may hold its drawing back. The commit in which a section
 * first shows its box is marked `boxMark` on the page's performance timeline, from its layout
 * effect, as `useDrawnMark` marks a drawing; the mark goes once it stops showing it or unmounts.
 */
export function useSectionDraw(
  element: RefObject<HTMLElement | null>,
  {
    box,
    boxMark,
    leads = false,
    settled,
  }: { box: boolean; boxMark: string; leads?: boolean; settled: boolean }
): SectionDraw {
  const plan = useContext(SectionDrawPlan);
  const [drawn, setDrawn] = useState(plan === null || leads);
  const boxHolds = useRef(0);
  const drawHolds = useRef(0);
  const [, setReleased] = useState(0);
  const [reached, setReached] = useState(false);
  const [holds] = useState(() => {
    const holding =
      (count: { current: number }): Hold =>
      () => {
        count.current += 1;
        return () => {
          count.current -= 1;
          // The section plans again: a part's own commit runs none of the section's effects.
          setReleased((released) => released + 1);
        };
      };
    return { box: holding(boxHolds), draw: holding(drawHolds) };
  });
  const planned = useRef<PlannedSection | null>(null);
  const marked = useRef(false);
  // Every commit: a part's hold, taken in its own layout effect, runs before this one.
  useLayoutEffect(() => {
    const shown = box && boxHolds.current === 0;
    if (shown !== marked.current) {
      if (shown) performance.mark(boxMark);
      else performance.clearMarks(boxMark);
      marked.current = shown;
    }
    if (plan === null) return;
    const node = element.current;
    const entry = planned.current;
    if (node === null) {
      if (entry !== null) plan.remove(entry);
      return;
    }
    const now = {
      held: shown && !drawn && drawHolds.current > 0,
      settled,
      shown,
      waiting: shown && !drawn && drawHolds.current === 0,
    };
    if (
      entry !== null &&
      entry.element === node &&
      entry.held === now.held &&
      entry.settled === now.settled &&
      entry.shown === now.shown &&
      entry.waiting === now.waiting
    )
      return;
    // A leading section has drawn its charts once it has shown its box; any other, once the plan
    // has drawn it.
    const section =
      entry === null
        ? {
            ...now,
            draw: () => setDrawn(true),
            drawn: leads ? shown : drawn,
            element: node,
            reach: () => setReached(true),
            reached: false,
          }
        : Object.assign(entry, now, { drawn: entry.drawn || (leads && shown), element: node });
    planned.current = section;
    plan.update(section);
  });
  useLayoutEffect(
    () => () => {
      if (marked.current) performance.clearMarks(boxMark);
      marked.current = false;
      // Forgotten with the plan's entry, so a section mounted again (as StrictMode does) plans anew.
      if (planned.current !== null) plan?.remove(planned.current);
      planned.current = null;
    },
    [boxMark, plan]
  );
  return { drawn, holds, inFirstScreen: reached };
}
