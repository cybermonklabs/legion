import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { whoAmIQuery } from "../../api/queries";
import type { Actor, DisplayTree } from "../../api/types";
import { useRelativeTimeTick } from "../../components/list/age";
import { compactAgeWords } from "../../components/list/relative-time";
import { unreadDotBg } from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { useFootReplySent } from "../ask-body/held-foot";
import { useAgentText } from "../refs/AgentName";
import { isViewer } from "../refs/actor";
import { PlainText } from "../refs/plain-text";
import { EMPTY_CUT } from "../refs/task-comments";
import { conversationOpens, openRepliesCap, repliesWords } from "./foot-conversation";

export interface FootReply {
  readonly author: Actor;
  readonly body: string;
  readonly created_at: string;
  readonly id: string;
  readonly tree?: DisplayTree | undefined;
}

const OPENING_MS = 2500;

const DRAWING = '[aria-busy="true"]';
const REPLY = "[data-inbox-thread-turn], [data-reply]";
const UNREAD_REPLY = "[data-inbox-thread-unread], [data-reply-unread]";
const REPLIES_TOP_ROOM = 12;

const readersChoices = new WeakMap<QueryClient, Map<string, boolean>>();

function choicesOf(client: QueryClient): Map<string, boolean> {
  let choices = readersChoices.get(client);
  if (choices === undefined) {
    choices = new Map();
    readersChoices.set(client, choices);
  }
  return choices;
}

interface FootState {
  readonly cap: number;
  readonly open: boolean;
}

function typingIn(foot: HTMLElement): boolean {
  const focused = document.activeElement;
  return focused instanceof HTMLTextAreaElement && foot.contains(focused);
}

function engagedIn(foot: HTMLElement): boolean {
  return (
    foot.contains(document.activeElement) ||
    [...foot.querySelectorAll("textarea")].some((field) => field.value !== "")
  );
}

interface FootParts {
  readonly area: RefObject<HTMLElement | null>;
  readonly line: RefObject<HTMLElement | null>;
}

function handFocusToTheLine({ area, line }: FootParts): void {
  if (area.current?.contains(document.activeElement)) line.current?.focus({ preventScroll: true });
}

function useFootOpen(
  root: HTMLElement | null,
  parts: FootParts,
  { sent, threadId }: { sent: boolean; threadId: string }
): [FootState, (open: boolean) => void] {
  const { area } = parts;
  const choices = choicesOf(useQueryClient());
  const [state, setState] = useState<FootState>({ cap: 0, open: false });
  useLayoutEffect(() => {
    const foot = root?.closest<HTMLElement>("[data-held-foot]");
    const column = root?.closest("[data-held-foot-slot]")?.parentElement;
    const scroller = column?.querySelector<HTMLElement>(":scope > [data-inbox-pane-scroller]");
    const drawn = scroller?.firstElementChild;
    if (foot == null || column == null || scroller == null || !(drawn instanceof HTMLElement)) {
      return;
    }
    const read = (): FootState => {
      const style = getComputedStyle(scroller);
      const padding =
        (Number.parseFloat(style.paddingTop) || 0) + (Number.parseFloat(style.paddingBottom) || 0);
      const pane = column.clientHeight;
      return {
        cap: openRepliesCap(pane),
        open:
          choices.get(threadId) ??
          conversationOpens({
            foot: foot.offsetHeight - (area.current?.offsetHeight ?? 0),
            item: drawn.offsetHeight + padding,
            pane,
          }),
      };
    };
    let drawnAt: number | null = null;
    let loading: MutationObserver | null = null;
    const itemDrew = () => {
      if (drawn.querySelector(DRAWING) !== null) return false;
      drawnAt ??= performance.now();
      return true;
    };
    const decideForItem = () => {
      if (drawnAt !== null && performance.now() - drawnAt > OPENING_MS) {
        loading?.disconnect();
        return;
      }
      if (!itemDrew() || engagedIn(foot)) return;
      setState(read());
    };
    setState(
      itemDrew()
        ? read()
        : { cap: openRepliesCap(column.clientHeight), open: choices.get(threadId) ?? false }
    );
    let width = column.clientWidth;
    let height = column.clientHeight;
    const paneSizes = new ResizeObserver(() => {
      if (column.clientWidth === width && column.clientHeight === height) return;
      width = column.clientWidth;
      height = column.clientHeight;
      const next = read();
      if (typingIn(foot) || drawnAt === null) {
        setState((was) => ({ ...was, cap: next.cap }));
        return;
      }
      if (!next.open) handFocusToTheLine(parts);
      setState(next);
    });
    paneSizes.observe(column);
    const itemSizes = new ResizeObserver(decideForItem);
    itemSizes.observe(drawn);
    itemSizes.observe(foot);
    if (drawnAt === null) {
      loading = new MutationObserver(decideForItem);
      loading.observe(drawn, { attributeFilter: ["aria-busy"], childList: true, subtree: true });
    }
    return () => {
      paneSizes.disconnect();
      itemSizes.disconnect();
      loading?.disconnect();
    };
  }, [area, choices, parts, root, threadId]);
  const choose = useCallback(
    (open: boolean) => {
      if (!open) handFocusToTheLine(parts);
      choices.set(threadId, open);
      setState((was) => ({ ...was, open }));
    },
    [choices, parts, threadId]
  );
  useLayoutEffect(() => {
    if (sent) choose(true);
  }, [choose, sent]);
  return [state, choose];
}

function showFrom(replies: HTMLElement, reply: Element | undefined): void {
  if (reply === undefined) return;
  const top = reply.getBoundingClientRect().top - replies.getBoundingClientRect().top;
  replies.scrollTop += top - replies.clientTop - REPLIES_TOP_ROOM;
}

function useRepliesPlace(
  area: RefObject<HTMLElement | null>,
  { count, mine, open, sent }: { count: number; mine: boolean; open: boolean; sent: boolean }
): void {
  const placed = useRef<{ readonly count: number; readonly open: boolean }>({ count, open: false });
  useLayoutEffect(() => {
    const was = placed.current;
    placed.current = { count, open };
    const replies = area.current;
    if (!open || replies === null) return;
    if (!was.open) {
      const unread = sent ? null : replies.querySelector(UNREAD_REPLY);
      if (unread === null) replies.scrollTop = replies.scrollHeight;
      else showFrom(replies, unread);
      return;
    }
    const landed = count - was.count;
    if (landed <= 0) return;
    const drawn = [...replies.querySelectorAll(REPLY)];
    if (mine) {
      showFrom(replies, drawn.at(-1));
      return;
    }
    const lastSeen = drawn.at(-landed - 1);
    const sawTheEnd =
      lastSeen === undefined ||
      lastSeen.getBoundingClientRect().bottom <= replies.getBoundingClientRect().bottom + 1;
    if (sawTheEnd) showFrom(replies, drawn.at(-landed));
  }, [area, count, mine, open, sent]);
}

function UnreadDot(): ReactNode {
  return (
    <span
      aria-label="Unread"
      className={`size-2 shrink-0 rounded-full ${unreadDotBg}`}
      data-foot-line-unread-mark=""
      role="img"
    />
  );
}

function Chevron({ up }: { up: boolean }): ReactNode {
  return (
    <svg aria-hidden="true" className="size-3.5" fill="none" viewBox="0 0 16 16">
      <path
        d={up ? "M4 10l4-4 4 4" : "M4 6l4 4 4-4"}
        stroke="currentColor"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="1.5"
      />
    </svg>
  );
}

export function FootConversation({
  children,
  count,
  newest,
  threadId,
  unread,
}: {
  children: ReactNode;
  count: number;
  newest: FootReply;
  threadId: string;
  unread: boolean;
}): ReactNode {
  useRelativeTimeTick();
  const [root, setRoot] = useState<HTMLDivElement | null>(null);
  const area = useRef<HTMLDivElement>(null);
  const line = useRef<HTMLButtonElement>(null);
  const [parts] = useState<FootParts>({ area, line });
  const sent = useFootReplySent();
  const [{ cap, open }, choose] = useFootOpen(root, parts, { sent, threadId });
  const areaId = useId();
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const names = useAgentText(newest.author);
  const mine = isViewer(newest.author, viewer);
  const [seen, setSeen] = useState(newest.id);
  useEffect(() => {
    if (open || mine) setSeen(newest.id);
  }, [mine, newest.id, open]);
  const fresh = !open && !mine && (unread || newest.id !== seen);
  useRepliesPlace(area, { count, mine, open, sent });
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: Escape inside the conversation closes it; the keys belong to the line and the replies it holds.
    <div
      data-foot-conversation={open ? "open" : "line"}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || !open || event.nativeEvent.isComposing) return;
        event.preventDefault();
        event.stopPropagation();
        choose(false);
      }}
      ref={setRoot}
    >
      {open ? (
        <div
          className="space-y-4 overflow-y-auto px-4 pt-3 pb-2 max-md:px-3"
          data-foot-replies=""
          id={areaId}
          ref={area}
          style={cap > 0 ? { maxHeight: `${cap}px` } : undefined}
        >
          {children}
        </div>
      ) : null}
      {/* biome-ignore lint/plugin/native-control: the conversation's line, one full-width row with the newest reply's writer, age and words, the count and the chevron; the design's buttons take no className and draw a control's box, so none can draw this row */}
      <button
        aria-controls={open ? areaId : undefined}
        aria-expanded={open}
        className={`flex h-9 w-full min-w-0 items-center gap-2 px-4 text-left text-sm outline-none hover:bg-page-hair/40 focus-visible:ring-2 focus-visible:ring-inset max-md:px-3 pointer-coarse:h-11 ${focusVisibleRing} ${pageInkText}`}
        data-foot-line=""
        data-foot-line-unread={fresh ? "" : undefined}
        onClick={() => choose(!open)}
        ref={line}
        type="button"
      >
        {open ? (
          <span className={`min-w-0 flex-1 truncate text-xs font-medium ${pageMutedText}`}>
            {repliesWords(count)}
          </span>
        ) : (
          <span className="min-w-0 flex-1 truncate" data-foot-line-text="">
            <span className="font-medium">{mine ? "You" : names.label(newest.author)}</span>{" "}
            <span className={pageQuietText}>{compactAgeWords(newest.created_at)}</span>
            {": "}
            <PlainText markdown={newest.body} max={240} taskComments={EMPTY_CUT} tree={newest.tree}>
              {(text) => <span className={fresh ? "font-medium" : ""}>{text ?? ""}</span>}
            </PlainText>
          </span>
        )}
        {fresh ? <UnreadDot /> : null}
        <span
          className={`flex shrink-0 items-center gap-1 text-xs tabular-nums ${pageQuietText}`}
          data-foot-line-count=""
        >
          {open ? null : (
            <>
              <span aria-hidden="true">{count}</span>
              <span className="sr-only">, {repliesWords(count)}</span>
            </>
          )}
          <Chevron up={!open} />
        </span>
      </button>
    </div>
  );
}
