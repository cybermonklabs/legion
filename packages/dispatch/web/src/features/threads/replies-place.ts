import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";

import { movesTheReader } from "../doc/readers-scroll";
import { AnchoringHold } from "../shell/native-anchoring";
import type { ThreadOrder } from "./thread-order";

const REPLY = "[data-inbox-thread-turn], [data-reply]";
const UNREAD_REPLY = "[data-inbox-thread-unread], [data-reply-unread]";
const REPLIES_TOP_ROOM = 12;
const READERS_PRESSES = ["click", "pointerdown", "touchmove", "wheel"] as const;

interface HeldPlace {
  readonly keep: () => void;
  readonly letGo: () => void;
}

function holdPlace(replies: HTMLElement, content: Element, place: () => void): HeldPlace {
  const anchoring = new AnchoringHold();
  const reader = new AbortController();
  let left = 0;
  const keep = () => {
    if (reader.signal.aborted) return;
    place();
    left = replies.scrollTop;
  };
  const sizes = new ResizeObserver(keep);
  const letGo = () => {
    reader.abort();
    sizes.disconnect();
    anchoring.release();
  };
  const heard = { capture: true, passive: true, signal: reader.signal };
  for (const press of READERS_PRESSES) replies.addEventListener(press, letGo, heard);
  replies.addEventListener(
    "keydown",
    (event) => {
      if (movesTheReader(event)) letGo();
    },
    heard
  );
  replies.addEventListener(
    "scroll",
    () => {
      if (Math.abs(replies.scrollTop - left) >= 1) letGo();
    },
    heard
  );
  anchoring.hold(replies);
  sizes.observe(replies);
  sizes.observe(content);
  keep();
  return { keep, letGo };
}

function showFrom(replies: HTMLElement, reply: Element | undefined): void {
  if (reply?.isConnected !== true) return;
  const top = reply.getBoundingClientRect().top - replies.getBoundingClientRect().top;
  replies.scrollTop += top - replies.clientTop - REPLIES_TOP_ROOM;
}

function showsTheEndOf(replies: HTMLElement, reply: Element | undefined): boolean {
  return (
    reply === undefined ||
    reply.getBoundingClientRect().bottom <= replies.getBoundingClientRect().bottom + 1
  );
}

function showNewest(replies: HTMLElement, order: ThreadOrder): void {
  replies.scrollTop = order === "newest" ? 0 : replies.scrollHeight;
}

function placeToOpenAt(replies: HTMLElement, order: ThreadOrder, sent: boolean): () => void {
  let unread: Element | null = null;
  return () => {
    if (order === "oldest" && !sent && unread?.isConnected !== true) {
      unread = replies.querySelector(UNREAD_REPLY);
    }
    if (unread === null) showNewest(replies, order);
    else showFrom(replies, unread);
  };
}

function heightAbove(reply: Element | undefined, first: Element | undefined): number {
  if (reply === undefined || first === undefined) return 0;
  return reply.getBoundingClientRect().top - first.getBoundingClientRect().top;
}

function showedTheStartOf(
  replies: HTMLElement,
  reply: Element | undefined,
  landedAbove: number
): boolean {
  return (
    reply === undefined ||
    reply.getBoundingClientRect().top - landedAbove >= replies.getBoundingClientRect().top - 1
  );
}

export function useRepliesPlace(
  area: RefObject<HTMLElement | null>,
  {
    count,
    mine,
    open,
    order,
    sent,
    unread,
  }: {
    count: number;
    mine: boolean;
    open: boolean;
    order: ThreadOrder;
    sent: boolean;
    unread: boolean;
  }
): void {
  const placed = useRef<{
    readonly count: number;
    readonly open: boolean;
    readonly order: ThreadOrder;
  }>({ count, open: false, order });
  const held = useRef<HeldPlace | null>(null);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `unread` is a trigger: the commit that marks the unread replies can come after the conversation opens and change no size, and the effect then finds the first of them in the page
  useLayoutEffect(() => {
    const was = placed.current;
    placed.current = { count, open, order };
    const replies = area.current;
    const content = replies?.firstElementChild;
    if (!open || replies == null || content == null) {
      held.current?.letGo();
      return;
    }
    const hold = (place: () => void) => {
      held.current?.letGo();
      held.current = holdPlace(replies, content, place);
    };
    if (!was.open) {
      hold(placeToOpenAt(replies, order, sent));
      return;
    }
    if (was.order !== order) {
      hold(() => showNewest(replies, order));
      return;
    }
    const landed = count - was.count;
    if (landed > 0 && order === "newest") {
      const drawn = [...replies.querySelectorAll(REPLY)];
      const above = heightAbove(drawn[landed], drawn[0]);
      if (mine || showedTheStartOf(replies, drawn[landed], above)) {
        hold(() => showNewest(replies, order));
        return;
      }
      replies.scrollTop += above;
    } else if (landed > 0) {
      const drawn = [...replies.querySelectorAll(REPLY)];
      if (mine || showsTheEndOf(replies, drawn.at(-landed - 1))) {
        const first = drawn.at(mine ? -1 : -landed);
        hold(() => showFrom(replies, first));
        return;
      }
    }
    held.current?.keep();
  }, [area, count, mine, open, order, sent, unread]);
  useEffect(() => () => held.current?.letGo(), []);
}
