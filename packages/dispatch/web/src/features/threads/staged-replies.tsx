import {
  type ReactNode,
  type RefObject,
  startTransition,
  useCallback,
  useEffect,
  useState,
} from "react";
import { flushSync } from "react-dom";

import { INBOX_OPEN_LATER_ATTRIBUTE } from "../../lib/timing-contract";

/** How many of a thread's shown replies its first draw holds past the top of the drawn order, and
 *  past the reply the thread opens at: more than two tall panes show, so the first screen and the
 *  next are replies, not the place of the ones still to draw. */
const FIRST_DRAWN_REPLIES = 40;
/** How many more each later frame draws, so no frame lays out hundreds of replies at once. */
const LATER_REPLIES_PER_FRAME = 40;
/** The keys that move a view, select or find, beside any key with Control, Meta or Alt held:
 *  each draws every reply before the browser acts on it. A key that only moves the selection to
 *  another row (`j`, `k`) draws nothing more: the thread is about to go. */
const VIEW_KEYS = new Set([
  " ",
  "ArrowDown",
  "ArrowUp",
  "End",
  "Home",
  "PageDown",
  "PageUp",
  "Tab",
]);
/** The scrollers a thread's replies stand in: the Inbox's reading column and a margin sheet. A
 *  thread elsewhere scrolls with the page. */
const THREAD_SCROLLERS = "[data-inbox-pane-scroller], [data-margin-sheet]";

/**
 * The replies of `shown` drawn so far. A thread of hundreds of replies, read whole, draws the
 * first `FIRST_DRAWN_REPLIES` of them (more where the reply it opens at, `current`, is a later
 * one), paints its first screen, and draws the rest `LATER_REPLIES_PER_FRAME` a frame after,
 * below every reply already drawn, so nothing the reader sees moves. `later` holds the place of
 * the replies still to draw (`LaterReplies`). Until all are drawn, every one is drawn at once, in
 * the same task and before the browser acts on it, by: a press, a wheel or a touch in the
 * scroller that holds that place, which the listeners take as cancellable so the browser waits
 * for them rather than scrolling first; a key of `VIEW_KEYS`; a scroll that brings that place
 * within two screens; and `finish`. New data of the thread (`dataAt`) is drawn whole at once
 * too, so no update waits on the staging.
 */
export function useStagedReplies<Reply extends { readonly id: string }>(
  shown: readonly Reply[],
  current: string | undefined,
  key: string,
  dataAt: number,
  later: RefObject<HTMLElement | null>
): { readonly drawn: readonly Reply[]; readonly finish: () => void } {
  const target = shown.findIndex((reply) => reply.id === current);
  const first = target < 0 ? FIRST_DRAWN_REPLIES : target + 1 + FIRST_DRAWN_REPLIES;
  // `at` is when the answer the staging draws came, null until the thread holds a reply.
  const [stage, setStage] = useState<{
    readonly key: string;
    readonly at: number | null;
    readonly count: number;
  }>({ at: null, count: first, key });
  if (stage.key !== key) setStage({ at: null, count: first, key });
  // The staging is of the answer the thread first draws: a later answer is drawn whole.
  if (stage.key === key && stage.at === null && shown.length > 0) {
    setStage({ ...stage, at: dataAt });
  }
  const count =
    stage.key === key && stage.at !== null && stage.at !== dataAt
      ? Number.POSITIVE_INFINITY
      : Math.max(stage.count, first);
  const staged = count < shown.length;
  const drawAll = useCallback(() => {
    flushSync(() => setStage((prior) => ({ ...prior, count: Number.POSITIVE_INFINITY })));
  }, []);
  useEffect(() => {
    if (!staged) return;
    const scroller: HTMLElement | Window =
      later.current?.closest<HTMLElement>(THREAD_SCROLLERS) ?? window;
    const pressed = () => drawAll();
    const keyed = (event: KeyboardEvent) => {
      if (VIEW_KEYS.has(event.key) || event.ctrlKey || event.metaKey || event.altKey) drawAll();
    };
    const scrolled = () => {
      const place = later.current?.getBoundingClientRect();
      if (place !== undefined && place.top < 2 * window.innerHeight) drawAll();
    };
    const taking = { capture: true, passive: false } as const;
    for (const type of ["pointerdown", "touchstart", "wheel"] as const) {
      scroller.addEventListener(type, pressed, taking);
    }
    window.addEventListener("keydown", keyed, taking);
    scroller.addEventListener("scroll", scrolled, { passive: true });
    const frame = requestAnimationFrame(() =>
      startTransition(() =>
        setStage((prior) =>
          prior.key === key ? { ...prior, count: prior.count + LATER_REPLIES_PER_FRAME } : prior
        )
      )
    );
    return () => {
      for (const type of ["pointerdown", "touchstart", "wheel"] as const) {
        scroller.removeEventListener(type, pressed, taking);
      }
      window.removeEventListener("keydown", keyed, taking);
      scroller.removeEventListener("scroll", scrolled);
      cancelAnimationFrame(frame);
    };
  }, [count, drawAll, key, later, staged]);
  return { drawn: staged ? shown.slice(0, count) : shown, finish: drawAll };
}

/** The place of the `count` replies `useStagedReplies` has still to draw, below the drawn ones:
 *  an open is not complete while it is in view (`INBOX_OPEN_LATER_ATTRIBUTE`). */
export function LaterReplies({
  count,
  place,
}: {
  count: number;
  place: RefObject<HTMLDivElement | null>;
}): ReactNode {
  if (count === 0) return null;
  return (
    <div
      {...{ [INBOX_OPEN_LATER_ATTRIBUTE]: "" }}
      ref={place}
      style={{ height: `${count * 4}rem` }}
    />
  );
}
