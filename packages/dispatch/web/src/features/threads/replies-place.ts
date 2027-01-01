import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";

import { movesTheReader } from "../doc/readers-scroll";
import { AnchoringHold } from "../shell/native-anchoring";
import type { ThreadOrder } from "./thread-order";

const REPLY = "[data-inbox-thread-turn], [data-reply]";
const UNREAD_REPLY = "[data-inbox-thread-unread], [data-reply-unread]";
const REPLIES_TOP_ROOM = 12;
const READERS_PRESSES = ["click", "pointerdown", "touchmove", "wheel"] as const;

export function typingIn(foot: Element): boolean {
  const focused = document.activeElement;
  return focused instanceof HTMLTextAreaElement && foot.contains(focused);
}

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

interface ReadersPlace {
  readonly atNewest: boolean;
  readonly reply: Element | undefined;
  readonly top: number;
}

function readersPlace(replies: HTMLElement): ReadersPlace {
  const edge = replies.getBoundingClientRect().top;
  const reply = [...replies.querySelectorAll(REPLY)].find(
    (one) => one.getBoundingClientRect().bottom > edge
  );
  return {
    atNewest: replies.scrollTop <= REPLIES_TOP_ROOM,
    reply,
    top: reply === undefined ? 0 : reply.getBoundingClientRect().top - edge,
  };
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
  const stood = useRef<ReadersPlace | null>(null);
  if (open && order === "newest" && count > placed.current.count && area.current !== null) {
    stood.current = readersPlace(area.current);
  }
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
      const before = stood.current;
      if (mine || before === null || before.atNewest) {
        hold(() => showNewest(replies, order));
        return;
      }
      if (before.reply?.isConnected === true) {
        const top = before.reply.getBoundingClientRect().top - replies.getBoundingClientRect().top;
        replies.scrollTop += top - before.top;
      }
    } else if (landed > 0) {
      const drawn = [...replies.querySelectorAll(REPLY)];
      if (mine) {
        hold(() => showFrom(replies, drawn.at(-1)));
        return;
      }
      const foot = replies.closest("[data-held-foot]");
      if (foot !== null && typingIn(foot)) {
        held.current?.letGo();
        return;
      }
      if (showsTheEndOf(replies, drawn.at(-landed - 1))) {
        hold(() => showFrom(replies, drawn.at(-landed)));
        return;
      }
    }
    held.current?.keep();
  }, [area, count, mine, open, order, sent, unread]);
  useEffect(() => () => held.current?.letGo(), []);
}
