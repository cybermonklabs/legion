import { Component, type RefObject, useCallback, useEffect, useLayoutEffect, useRef } from "react";

import { AnchoringHold } from "../../lib/native-anchoring";
import { movesTheReader } from "../doc/readers-scroll";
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

function holdHeight(replies: HTMLElement, height: number, foot: Element): void {
  if (replies.style.height !== "") return;
  replies.style.height = `${height}px`;
  foot.addEventListener("focusout", () => replies.style.removeProperty("height"), { once: true });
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

interface PlaceBeforeRepliesProps {
  readonly count: number;
  readonly see: () => void;
}

export class PlaceBeforeReplies extends Component<PlaceBeforeRepliesProps> {
  getSnapshotBeforeUpdate(previous: Readonly<PlaceBeforeRepliesProps>): null {
    if (this.props.count > previous.count) this.props.see();
    return null;
  }

  componentDidUpdate(): void {}

  render(): null {
    return null;
  }
}

export function useRepliesPlace(
  areaRef: RefObject<HTMLElement | null>,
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
): () => void {
  const placed = useRef<{
    readonly count: number;
    readonly open: boolean;
    readonly order: ThreadOrder;
  }>({ count, open: false, order });
  const held = useRef<HeldPlace | null>(null);
  const stood = useRef<ReadersPlace | null>(null);
  const grownFrom = useRef(0);
  const seePlace = useCallback(() => {
    if (areaRef.current === null) return;
    grownFrom.current = areaRef.current.offsetHeight;
    if (order === "newest") stood.current = readersPlace(areaRef.current);
  }, [areaRef, order]);
  useLayoutEffect(() => {
    const was = placed.current;
    placed.current = { count, open, order };
    const replies = areaRef.current;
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
      const foot = replies.closest("[data-held-foot]");
      const typing = foot !== null && typingIn(foot);
      if (mine && (sent || !typing)) {
        hold(() => showFrom(replies, drawn.at(-1)));
        return;
      }
      if (typing) {
        held.current?.letGo();
        holdHeight(replies, grownFrom.current, foot);
        return;
      }
      if (showsTheEndOf(replies, drawn.at(-landed - 1))) {
        hold(() => showFrom(replies, drawn.at(-landed)));
        return;
      }
    }
    held.current?.keep();
  }, [areaRef, count, mine, open, order, sent]);
  useLayoutEffect(() => {
    if (unread) held.current?.keep();
  }, [unread]);
  useLayoutEffect(() => {
    if (sent) areaRef.current?.style.removeProperty("height");
  }, [areaRef, sent]);
  useEffect(() => () => held.current?.letGo(), []);
  return seePlace;
}
