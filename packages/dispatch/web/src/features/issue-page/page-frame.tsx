import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { framePageInsetSource } from "../../theme/shell-classes";
import { MD_VIEWPORT_QUERY } from "../shell/useDialog";

interface FrameSize {
  readonly width: number;
  readonly rem: number;
}

interface FrameSizeSource {
  read(): FrameSize;
  subscribe(listener: () => void): () => void;
  update(next: FrameSize): void;
}

export function createFrameSizeSource(initial: FrameSize): FrameSizeSource {
  let size = initial;
  const listeners = new Set<() => void>();
  return {
    read: () => size,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    update(next: FrameSize) {
      if (size.width === next.width && size.rem === next.rem) return;
      size = next;
      for (const listener of listeners) listener();
    },
  };
}

/** The nearest frame's size: the page frame P's from `PageFrame`, and the body frame B's inside
 *  `BodyFrame`. */
export const FrameSizeContext = createContext<FrameSizeSource | null>(null);
const noSubscription = () => () => {};

function frameSize(width: number): FrameSize {
  return { width, rem: Number.parseFloat(getComputedStyle(document.documentElement).fontSize) };
}

/** The icon rail's width (`IconRail.tsx`'s `w-14`), which the frame holds as its
 *  `--issue-rail-width` from `MD_VIEWPORT_QUERY` up, where the shell draws the rail. */
const RAIL_REM = 3.5;

/**
 * What a frame calls from its layout effect where its first reading of the laid-out box changed
 * its source. A reader subscribes to the source in a passive effect (`useSyncExternalStore`), so
 * a change the frame makes as it mounts reaches no reader until after the paint. A state update
 * from a layout effect renders before the paint, and React first runs the readers' pending
 * subscriptions, which find their answers changed and draw them in that same render.
 */
function useRedrawBeforePaint(): () => void {
  const [, redraw] = useReducer((count: number) => count + 1, 0);
  return redraw;
}

/**
 * The page frame P: the window less the open comment drawer, the icon rail's room included. Its
 * inner box owns the rail's width (`--issue-rail-width`) and resolves the page's one inset
 * (`--page-inset`, `framePageInsetSource`) for every box inside it, but pads nothing: each box of
 * the page keeps clear of the rail by its own margin (`frameRailOffset`), and the body frame's
 * row deducts the rail once (`BodyFrame`). So a sticky box of the page still stands in the
 * page's whole box. The shell supplies the width before the first render. The frame reads the
 * laid-out box before the first paint, and the observer reads it from then on.
 */
export function PageFrame({
  children,
  readInitialWidth,
}: {
  children: ReactNode;
  readInitialWidth: () => number;
}): ReactNode {
  const element = useRef<HTMLDivElement>(null);
  const [size] = useState(() => createFrameSizeSource(frameSize(readInitialWidth())));
  const redraw = useRedrawBeforePaint();
  useLayoutEffect(() => {
    const frame = element.current;
    if (frame === null) return;
    const estimate = size.read();
    size.update(frameSize(frame.getBoundingClientRect().width));
    if (size.read() !== estimate) redraw();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(([entry]) => {
      if (entry !== undefined) size.update(frameSize(entry.contentRect.width));
    });
    observer.observe(frame);
    return () => observer.disconnect();
  }, [redraw, size]);

  return (
    <FrameSizeContext.Provider value={size}>
      <div className="@container/frame" data-page-frame="" ref={element}>
        <div className={`md:[--issue-rail-width:3.5rem] ${framePageInsetSource}`}>{children}</div>
      </div>
    </FrameSizeContext.Provider>
  );
}

/** The page's two frames and the rail room the body frame deducts, for the readers that need
 *  more than their nearest frame: the view row, which decides for the body, and the body's own
 *  fit of the Contents pane. Each is a frame size source, so each reader subscribes to the one
 *  it reads and rerenders only when its answer changes. */
interface BodyFrameSizes {
  /** P, the shell's own source (`PageFrame`), as it is: the page frame chooses the inset. */
  readonly page: FrameSizeSource;
  /** B, the body frame (`BodyFrame`): the room beside the property sidebar, where that stands
   *  beside the body, before the Contents pane takes its share; the rail's room included. */
  readonly body: FrameSizeSource;
  /** The rail's room B's row deducts, as laid out: its `width` is that room, in px. */
  readonly rail: FrameSizeSource;
}

export const BodyFrameSizeContext = createContext<BodyFrameSizes | null>(null);

/** B and the rail before the body frame is laid out: P less the sidebar's declared width beside
 *  the body, and the rail's width where the shell draws the rail. `BodyFrame` measures both
 *  before the first paint. */
function estimateBodyFrame(page: FrameSizeSource, sidebarRem: number): BodyFrameSizes {
  const { rem, width } = page.read();
  const rail = window.matchMedia(MD_VIEWPORT_QUERY).matches ? RAIL_REM * rem : 0;
  return {
    body: createFrameSizeSource({ rem, width: width - sidebarRem * rem }),
    page,
    rail: createFrameSizeSource({ rem, width: rail }),
  };
}

/**
 * Holds the sources of P, B and the rail for the page under its header (`BodyFrameSizeContext`).
 * P is the nearest frame's source here, above the body frame, and is kept as it is: no reader
 * recovers P from a frame that B overrides. B is made once, from P less `sidebarRem`, the
 * property sidebar's declared width where it stands beside the body (0 where it stands above or
 * after it), and from then on follows the body frame's own box.
 */
export function BodyFrameSizeProvider({
  children,
  sidebarRem,
}: {
  children: ReactNode;
  sidebarRem: number;
}): ReactNode {
  const page = useContext(FrameSizeContext);
  const [sizes] = useState(() => (page === null ? null : estimateBodyFrame(page, sidebarRem)));
  return <BodyFrameSizeContext.Provider value={sizes}>{children}</BodyFrameSizeContext.Provider>;
}

/**
 * The body frame B, inside `BodyFrameSizeProvider`: the `frame` container and frame size source
 * of everything it holds, so a body view's frame queries, its `@…/frame:` classes and the
 * `layout-*` variants read B, while the header and the view row above it read P. B includes the
 * rail's room, and its one row deducts that room once, as padding (`--issue-rail-width`); the
 * row turns where the Contents pane stands beside the column, on the pane's own fit
 * (`useContentsPaneFit`), so the row and the pane follow one decision. Its width is what the
 * property sidebar leaves beside it, where that stands beside the body.
 *
 * B and the rail are read from the laid-out boxes before the first paint, then on each resize of
 * either box: B from its observed box, the rail from the row's own padding, which changes the
 * row's content box and not B's. Outside a `BodyFrameSizeProvider` it reads nothing, and what it
 * holds reads its nearest frame.
 */
export function BodyFrame({ children }: { children: ReactNode }): ReactNode {
  const sizes = useContext(BodyFrameSizeContext);
  const nearest = useContext(FrameSizeContext);
  const frame = useRef<HTMLDivElement>(null);
  const row = useRef<HTMLDivElement>(null);
  const redraw = useRedrawBeforePaint();
  const paned = useContentsPaneFit()?.stands === true;
  useLayoutEffect(() => {
    const body = frame.current;
    const inner = row.current;
    if (sizes === null || body === null || inner === null) return;
    const readRail = () =>
      sizes.rail.update(frameSize(Number.parseFloat(getComputedStyle(inner).paddingLeft) || 0));
    const bodyEstimate = sizes.body.read();
    const railEstimate = sizes.rail.read();
    sizes.body.update(frameSize(body.getBoundingClientRect().width));
    readRail();
    if (sizes.body.read() !== bodyEstimate || sizes.rail.read() !== railEstimate) redraw();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver((entries) => {
      for (const entry of entries) {
        if (entry.target === body) sizes.body.update(frameSize(entry.contentRect.width));
      }
      readRail();
    });
    observer.observe(body);
    observer.observe(inner);
    return () => observer.disconnect();
  }, [redraw, sizes]);

  return (
    <div className="@container/frame min-w-0 flex-1" data-body-frame="" ref={frame}>
      <FrameSizeContext.Provider value={sizes?.body ?? nearest}>
        <div
          className={`flex min-w-0 pl-[var(--issue-rail-width,0px)] ${paned ? "flex-row items-start" : "flex-col items-stretch"}`}
          ref={row}
        >
          {children}
        </div>
      </FrameSizeContext.Provider>
    </div>
  );
}

/** Only the named frame is observed. A resize rerenders a reader only if its answer changes. A
 *  reader reads its nearest frame, or the one it names: P or B from `BodyFrameSizeContext`
 *  where its nearest frame is the other. */
export function useFrameQuery(query: string, named?: FrameSizeSource): boolean {
  const nearest = useContext(FrameSizeContext);
  const frame = named ?? nearest;
  const [, negated, bound, length, unit] =
    /^(not all and )?\((min|max)-width: (\d+(?:\.\d+)?)(px|rem)\)$/.exec(query) ?? [];
  if (length === undefined) throw new Error(`Unsupported frame query: ${query}`);
  return useSyncExternalStore(frame?.subscribe ?? noSubscription, () => {
    const size = frame?.read();
    if (size === undefined) return false;
    const limit = Number(length) * (unit === "rem" ? size.rem : 1);
    const matches = bound === "min" ? size.width >= limit : size.width <= limit;
    return negated === undefined ? matches : !matches;
  });
}

/** What the Contents pane takes of the body frame B, and whether it stands there at all. */
export interface ContentsPaneFit {
  /** The pane's width, in px: a quarter of B, rounded and held to 280-420 px. */
  readonly width: number;
  /** Whether the pane stands beside the column. Where it does not, the view row's Outline
   *  control opens the same list in a sheet (`OutlineSheet`), and the conversation's tree is read
   *  one node at a time (`IssueTree.tsx`). */
  readonly stands: boolean;
}

/**
 * How the Contents pane fits a body frame B `frameWidth` px wide: it takes a quarter of B,
 * rounded and held to 280-420 px, and stands beside the column only from a B of 64rem (`remPx`
 * the root font's size), and only where the column keeps 600 px once B's row has deducted the
 * rail's room (`railWidth`) once, the page's inset (`insetPx`, which P chooses) on each side, and
 * the pane itself.
 */
export function computeContentsPaneFit({
  frameWidth,
  insetPx,
  railWidth,
  remPx,
}: {
  readonly frameWidth: number;
  readonly insetPx: number;
  readonly railWidth: number;
  readonly remPx: number;
}): ContentsPaneFit {
  const width = Math.min(420, Math.max(280, Math.round(frameWidth * 0.25)));
  const remainingBody = frameWidth - railWidth - 2 * insetPx - width;
  return { stands: frameWidth >= 64 * remPx && remainingBody >= 600, width };
}

/**
 * The Contents pane's fit (`computeContentsPaneFit`) on the page's measured frames
 * (`BodyFrameSizeContext`): B's width and rem, the rail's room B's row deducts, and the inset P
 * chooses. Every reader of the decision reads it here - the pane, the body frame's row that holds
 * it (`BodyFrame`), the view row's Outline control and the tree read one node at a time
 * (`IssueTree.tsx`) - so no width draws both the pane and the Outline control, or neither. A
 * reader rerenders only where the pane's width or the decision changes. Undefined outside a
 * `BodyFrameSizeProvider`, where there is no body frame to fit.
 */
export function useContentsPaneFit(): ContentsPaneFit | undefined {
  const sizes = useContext(BodyFrameSizeContext);
  const subscribe = useCallback(
    (listener: () => void) => {
      const stops =
        sizes === null
          ? []
          : [sizes.page, sizes.body, sizes.rail].map((source) => source.subscribe(listener));
      return () => {
        for (const stop of stops) stop();
      };
    },
    [sizes]
  );
  const held = useRef<ContentsPaneFit | undefined>(undefined);
  const read = useCallback((): ContentsPaneFit | undefined => {
    if (sizes === null) return undefined;
    const body = sizes.body.read();
    const page = sizes.page.read();
    const next = computeContentsPaneFit({
      frameWidth: body.width,
      insetPx: (page.width >= 48 * page.rem ? 1.5 : 0.875) * page.rem,
      railWidth: sizes.rail.read().width,
      remPx: body.rem,
    });
    // A source can change without moving the pane's width or its display decision. Keep the
    // snapshot stable then: a fresh object on every read would redraw forever.
    const previous = held.current;
    if (previous?.width === next.width && previous.stands === next.stands) return previous;
    held.current = next;
    return next;
  }, [sizes]);
  return useSyncExternalStore(subscribe, read);
}
