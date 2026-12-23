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
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";

/** How much one draw of a thread holds, in characters of the replies' Markdown: its first draw
 *  past the top of the drawn order, and past the reply the thread opens at, so an open lays out
 *  the few long replies its screens show and not dozens, and each later frame past the replies
 *  already drawn, so no frame lays out more than that first draw. The text is 14 px on 20 px
 *  lines, about 7 px a character: a screen shows at most about 9,200 characters at the desktop
 *  layout (1440 × 900, 205 a line, 45 lines) even with the column as wide as the window, 5,500 at
 *  the intermediate one (1024 × 768) and 2,300 on a phone (390 × 844). This is about two of the
 *  widest, so the first screen and the next are replies, not the place of the ones still to draw;
 *  text that draws shorter than its Markdown (a link's address, a code line that scrolls) is made
 *  up before the paint. */
const DRAWN_CHARACTERS = 18_000;
/** The most replies one draw holds however short they are: one with a line of text stands about
 *  60 px tall with its head and padding, so this many fill two tall screens too. */
const DRAWN_REPLIES = 40;
/** The keys that move a view, select or find: one that lands in the scroller a thread stands in,
 *  or in the page where the thread scrolls with it, draws every reply before the browser acts on
 *  it, as any key with Control, Meta or Alt held does wherever it lands. One that lands outside
 *  that scroller, as the Inbox list's ArrowDown that moves the selection to another row, draws
 *  nothing more, and nor does a key that only moves the selection (`j`, `k`): the thread is about
 *  to go. */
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

/** Where a draw of `shown` from `from` ends: past the replies whose Markdown reaches
 *  `DRAWN_CHARACTERS`, `DRAWN_REPLIES` of them at most. */
function drawnEnd(shown: readonly { readonly body: string }[], from: number): number {
  let end = from;
  for (
    let characters = 0;
    end < shown.length && end - from < DRAWN_REPLIES && characters < DRAWN_CHARACTERS;
    end += 1
  ) {
    characters += shown[end].body.length;
  }
  return end;
}

/** How far a thread's replies are drawn, in the open of the thread they were drawn for. `at` is
 *  when the answer the staging draws came, null until the thread holds a reply. */
interface Stage {
  readonly key: string;
  readonly opening: string | undefined;
  readonly at: number | null;
  readonly count: number;
}

function isStaging(stage: Stage, key: string, opening: string | undefined): boolean {
  return stage.key === key && stage.opening === opening;
}

/** `finish` of a thread drawn whole from its first commit, which has nothing left to draw. */
function drawnWhole(): void {}

/**
 * The replies of `shown` drawn so far. A thread of hundreds of replies, read whole, draws from the
 * top of the drawn order the replies whose text fills two screens (`drawnEnd`), more where the
 * reply it opens at, `current`, is a later one: every reply through it and those that fill two
 * screens past it. Where they still leave the place of the rest in view, it draws as many again
 * before the paint until that place is below the view. It paints its first screen, and draws the
 * rest a frame at a time after, each frame as much as a first draw holds, below every reply
 * already drawn, so nothing the reader sees moves. `later` holds the place of the replies still
 * to draw (`LaterReplies`). Until all are drawn, every one is drawn at once, in the same task and
 * before the browser acts on it, by: a press, a wheel or a touch in the scroller that holds that
 * place, whose wheel and touch listeners block its scroll until the draw ends so the reader never
 * scrolls onto the stand-in; a key of `VIEW_KEYS` in that scroller, and any key with Control, Meta
 * or Alt held; a scroll that brings that place within two screens; and `finish`. New data of the
 * thread (`dataAt`) is drawn whole at once too, so no update waits on the staging. With `stages`
 * false, `shown` is drawn whole in every commit, with no place of the rest and no listener: an
 * ask's thread on a page outside the Inbox.
 *
 * A thread selected anew as the Inbox's result builds every body it has drawn again, tagged for
 * that open (`useInboxOpenElementTiming`), so one drawn whole beside the selected result, as a
 * decision block's card beside the selected decision in one document, draws from its first
 * screens again, as a first open does. Leaving the selection keeps the tag, and draws nothing
 * again.
 */
export function useStagedReplies<Reply extends { readonly id: string; readonly body: string }>(
  shown: readonly Reply[],
  current: string | undefined,
  key: string,
  dataAt: number,
  later: RefObject<HTMLElement | null>,
  stages = true
): { readonly drawn: readonly Reply[]; readonly finish: () => void } {
  const opening = useInboxOpenElementTiming();
  const target = shown.findIndex((reply) => reply.id === current);
  const first = drawnEnd(shown, target + 1);
  const [stage, setStage] = useState<Stage>({ at: null, count: first, key, opening });
  const ours = isStaging(stage, key, opening);
  if (!ours) setStage({ at: null, count: first, key, opening });
  // The staging is of the answer the thread first draws: a later answer is drawn whole.
  if (stages && ours && stage.at === null && shown.length > 0) {
    setStage({ ...stage, at: dataAt });
  }
  const count =
    !stages || (ours && stage.at !== null && stage.at !== dataAt)
      ? Number.POSITIVE_INFINITY
      : Math.max(stage.count, first);
  const staged = count < shown.length;
  const next = staged ? drawnEnd(shown, count) : count;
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
      isStaging(prior, key, opening) ? { ...prior, count: Math.max(prior.count, 2 * count) } : prior
    );
  }, [count, key, later, opening, staged]);
  useEffect(() => {
    if (!staged) return;
    const holder = later.current?.closest<HTMLElement>(THREAD_SCROLLERS) ?? null;
    const scroller: HTMLElement | Window = holder ?? window;
    const pressed = () => drawAll();
    const keyed = (event: KeyboardEvent) => {
      const inScroller =
        holder === null || (event.target instanceof Node && holder.contains(event.target));
      if (
        (VIEW_KEYS.has(event.key) && inScroller) ||
        event.ctrlKey ||
        event.metaKey ||
        event.altKey
      ) {
        drawAll();
      }
    };
    const scrolled = () => {
      const place = later.current?.getBoundingClientRect();
      if (place !== undefined && place.top < 2 * window.innerHeight) drawAll();
    };
    const heard = (type: "pointerdown" | "touchstart" | "wheel") =>
      ({ capture: true, passive: type === "pointerdown" }) as const;
    for (const type of ["pointerdown", "touchstart", "wheel"] as const) {
      scroller.addEventListener(type, pressed, heard(type));
    }
    window.addEventListener("keydown", keyed, { capture: true, passive: true });
    scroller.addEventListener("scroll", scrolled, { passive: true });
    const frame = requestAnimationFrame(() =>
      startTransition(() =>
        setStage((prior) =>
          isStaging(prior, key, opening) ? { ...prior, count: Math.max(prior.count, next) } : prior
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
  }, [count, drawAll, key, later, next, opening, staged]);
  return {
    drawn: staged ? shown.slice(0, count) : shown,
    finish: stages ? drawAll : drawnWhole,
  };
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
