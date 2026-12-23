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

const DRAWN_CHARACTERS = 18_000;
const DRAWN_REPLIES = 40;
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
const THREAD_SCROLLERS = "[data-inbox-pane-scroller], [data-margin-sheet]";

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

interface Stage {
  readonly key: string;
  readonly opening: string | undefined;
  readonly at: number | null;
  readonly count: number;
}

function isStaging(stage: Stage, key: string, opening: string | undefined): boolean {
  return stage.key === key && stage.opening === opening;
}

function drawnWhole(): void {}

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
