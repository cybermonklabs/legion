import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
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

function useFootOpen(
  root: HTMLElement | null,
  area: RefObject<HTMLElement | null>
): [FootState, (open: boolean) => void] {
  const [state, setState] = useState<FootState>({ cap: 0, open: false });
  const chosen = useRef(false);
  useLayoutEffect(() => {
    chosen.current = false;
    const foot = root?.closest<HTMLElement>("[data-held-foot]");
    const column = root?.closest("[data-held-foot-slot]")?.parentElement;
    const scroller = column?.querySelector<HTMLElement>(":scope > [data-inbox-pane-scroller]");
    const drawn = scroller?.firstElementChild;
    if (foot == null || column == null || scroller == null || !(drawn instanceof HTMLElement)) {
      return;
    }
    const read = () => {
      const style = getComputedStyle(scroller);
      const padding =
        (Number.parseFloat(style.paddingTop) || 0) + (Number.parseFloat(style.paddingBottom) || 0);
      const pane = column.clientHeight;
      return {
        cap: openRepliesCap(pane),
        open: conversationOpens({
          foot: foot.offsetHeight - (area.current?.offsetHeight ?? 0),
          item: drawn.offsetHeight + padding,
          pane,
        }),
      };
    };
    let drawnAt: number | null = null;
    let parts: MutationObserver | null = null;
    const itemDrew = () => {
      if (drawn.querySelector(DRAWING) !== null) return false;
      drawnAt ??= performance.now();
      return true;
    };
    const decideForItem = () => {
      if (drawnAt !== null && performance.now() - drawnAt > OPENING_MS) {
        parts?.disconnect();
        return;
      }
      if (!itemDrew() || chosen.current || engagedIn(foot)) return;
      setState(read());
    };
    setState(itemDrew() ? read() : { cap: openRepliesCap(column.clientHeight), open: false });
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
      chosen.current = false;
      setState(next);
    });
    paneSizes.observe(column);
    const itemSizes = new ResizeObserver(decideForItem);
    itemSizes.observe(drawn);
    if (drawnAt === null) {
      parts = new MutationObserver(decideForItem);
      parts.observe(drawn, { attributeFilter: ["aria-busy"], childList: true, subtree: true });
    }
    return () => {
      paneSizes.disconnect();
      itemSizes.disconnect();
      parts?.disconnect();
    };
  }, [area, root]);
  const choose = (open: boolean) => {
    chosen.current = true;
    setState((was) => ({ ...was, open }));
  };
  return [state, choose];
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
  unread,
}: {
  children: ReactNode;
  count: number;
  newest: FootReply;
  unread: boolean;
}): ReactNode {
  useRelativeTimeTick();
  const [root, setRoot] = useState<HTMLDivElement | null>(null);
  const area = useRef<HTMLDivElement>(null);
  const [{ cap, open }, choose] = useFootOpen(root, area);
  const areaId = useId();
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const names = useAgentText(newest.author);
  const mine = isViewer(newest.author, viewer);
  const [seen, setSeen] = useState(newest.id);
  useEffect(() => {
    if (open || mine) setSeen(newest.id);
  }, [mine, newest.id, open]);
  const fresh = !open && !mine && (unread || newest.id !== seen);
  useLayoutEffect(() => {
    const replies = area.current;
    if (!open || replies === null) return;
    if (replies.scrollHeight > replies.clientHeight) replies.scrollTop = replies.scrollHeight;
  }, [open]);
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
