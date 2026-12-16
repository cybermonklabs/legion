import {
  type ReactNode,
  type RefObject,
  startTransition,
  useCallback,
  useEffect,
  useLayoutEffect,
  useState,
} from "react";
import { flushSync } from "react-dom";

import { INBOX_OPEN_LATER_ATTRIBUTE } from "../../lib/inbox-open-end";

/** How much a thread's first draw holds past the top of the drawn order, and past the reply the
 *  thread opens at, in characters of the replies' Markdown, so an open lays out the few long
 *  replies its screens show and not dozens. The text is 14 px on 20 px lines, about 7 px a
 *  character: a screen shows at most about 9,200 characters at the desktop layout (1440 × 900,
 *  205 a line, 45 lines) even with the column as wide as the window, 5,500 at the intermediate one
 *  (1024 × 768) and 2,300 on a phone (390 × 844). This is about two of the widest, so the first
 *  screen and the next are replies, not the place of the ones still to draw; text that draws
 *  shorter than its Markdown (a link's address, a code line that scrolls) is made up before the
 *  paint. */
const FIRST_DRAWN_CHARACTERS = 18_000;
/** The most replies the first draw holds however short they are: one with a line of text stands
 *  about 60 px tall with its head and padding, so this many fill two tall screens too. */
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

/** Where a first draw of `shown` from `from` ends: past the replies whose Markdown reaches
 *  `FIRST_DRAWN_CHARACTERS`, `FIRST_DRAWN_REPLIES` of them at most. */
function firstDrawnEnd(shown: readonly { readonly body: string }[], from: number): number {
  let end = from;
  for (
    let characters = 0;
    end < shown.length && end - from < FIRST_DRAWN_REPLIES && characters < FIRST_DRAWN_CHARACTERS;
    end += 1
  ) {
    characters += shown[end].body.length;
  }
  return end;
}

/**
 * The replies of `shown` drawn so far. A thread of hundreds of replies, read whole, draws from the
 * top of the drawn order the replies whose text fills two screens (`firstDrawnEnd`), more where
 * the reply it opens at, `current`, is a later one: every reply through it and those that fill two
 * screens past it. Where they still leave the place of the rest in view, it draws as many again
 * before the paint until that place is below the view. It paints its first screen, and draws the
 * rest `LATER_REPLIES_PER_FRAME` a frame after, below every reply already drawn, so nothing the
 * reader sees moves. `later` holds the place of the replies still to draw (`LaterReplies`). Until
 * all are drawn, every one is drawn at once, in the same task and before the browser acts on it,
 * by: a press, a wheel or a touch in the scroller that holds that place, whose wheel and touch
 * listeners block its scroll until the draw ends so the reader never scrolls onto the stand-in; a
 * key of `VIEW_KEYS`; a scroll that brings that place within two screens; and `finish`. A thread
 * with no scroller of its own scrolls with the page, whose every scroll a blocking listener on
 * the window would hold, so there the wheel and touch are heard passively and the scroll can show
 * the stand-in until the draw ends. New data of the thread (`dataAt`) is drawn whole at once too,
 * so no update waits on the staging.
 */
export function useStagedReplies<Reply extends { readonly id: string; readonly body: string }>(
  shown: readonly Reply[],
  current: string | undefined,
  key: string,
  dataAt: number,
  later: RefObject<HTMLElement | null>
): { readonly drawn: readonly Reply[]; readonly finish: () => void } {
  const target = shown.findIndex((reply) => reply.id === current);
  const first = firstDrawnEnd(shown, target + 1);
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
  // Each draw doubles what is drawn, so however little the replies stand, the draws before the
  // paint stay few, far under the 50 updates in a row React allows.
  useLayoutEffect(() => {
    const place = later.current;
    if (!staged || place === null) return;
    const { bottom, top } = place.getBoundingClientRect();
    const view = place.closest(THREAD_SCROLLERS)?.getBoundingClientRect();
    const viewTop = Math.max(0, view?.top ?? 0);
    const viewBottom = Math.min(window.innerHeight, view?.bottom ?? Number.POSITIVE_INFINITY);
    if (top >= viewBottom || bottom <= viewTop) return;
    setStage((prior) =>
      prior.key === key ? { ...prior, count: Math.max(prior.count, 2 * count) } : prior
    );
  }, [count, key, later, staged]);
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
    const heard = (type: "pointerdown" | "touchstart" | "wheel") =>
      ({ capture: true, passive: type === "pointerdown" || scroller === window }) as const;
    for (const type of ["pointerdown", "touchstart", "wheel"] as const) {
      scroller.addEventListener(type, pressed, heard(type));
    }
    window.addEventListener("keydown", keyed, { capture: true, passive: true });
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
        scroller.removeEventListener(type, pressed, heard(type));
      }
      window.removeEventListener("keydown", keyed, { capture: true });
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
