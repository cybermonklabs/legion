import { DisclosureButton } from "@legion/design/ui";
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
import { onRemoveReaderReads } from "../../api/query-client";
import type { Actor, DisplayTree } from "../../api/types";
import { useRelativeTimeTick } from "../../components/list/age";
import { compactAgeWords } from "../../components/list/relative-time";
import { unreadDotBg } from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { isViewer } from "../refs/actor";
import { DeletedBody } from "../refs/PostMarks";
import { PlainText } from "../refs/plain-text";
import type { PostDeletion } from "../refs/post-marks";
import { EMPTY_CUT } from "../refs/task-comments";
import { conversationOpens, openRepliesCap, repliesWords } from "./foot-conversation";
import { useFootReplySent } from "./held-foot-context";
import { useRepliesPlace } from "./replies-place";
import type { ThreadOrder } from "./thread-order";

export interface FootReply {
  readonly author: Actor;
  readonly body: string;
  readonly created_at: string;
  readonly deleted?: PostDeletion | null;
  readonly id: string;
  readonly tree?: DisplayTree | undefined;
}

export const LONGEST_DRAWING_MS = 5000;

const DRAWING = '[aria-busy="true"]';

const LINE_HEIGHT = "h-9 pointer-coarse:h-11";

export function FootLineRoom(): ReactNode {
  return <div aria-hidden="true" className={LINE_HEIGHT} data-foot-line-room="" />;
}

const readersChoices = new WeakMap<QueryClient, Map<string, boolean>>();

onRemoveReaderReads((client) => readersChoices.delete(client));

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
  readonly decided: boolean;
  readonly open: boolean;
}

function typingIn(foot: HTMLElement): boolean {
  const focused = document.activeElement;
  return focused instanceof HTMLTextAreaElement && foot.contains(focused);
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
  const chosen = useCallback(() => choices.get(threadId), [choices, threadId]);
  const [state, setState] = useState<FootState>({ cap: 0, decided: false, open: false });
  useLayoutEffect(() => {
    if (root === null) return;
    const foot = root.closest<HTMLElement>("[data-held-foot]");
    const column = root.closest("[data-held-foot-slot]")?.parentElement;
    const scroller = column?.querySelector<HTMLElement>(":scope > [data-inbox-pane-scroller]");
    const drawn = scroller?.firstElementChild;
    if (foot == null || column == null || scroller == null || !(drawn instanceof HTMLElement)) {
      setState({ cap: 0, decided: true, open: chosen() ?? false });
      return;
    }
    const read = (): FootState => {
      const style = getComputedStyle(scroller);
      const padding =
        (Number.parseFloat(style.paddingTop) || 0) + (Number.parseFloat(style.paddingBottom) || 0);
      const pane = column.clientHeight;
      return {
        cap: openRepliesCap(pane),
        decided: true,
        open:
          chosen() ??
          conversationOpens({
            foot: foot.offsetHeight - (area.current?.offsetHeight ?? 0),
            item: drawn.offsetHeight + padding,
            pane,
          }),
      };
    };
    let decided = false;
    let waiting: MutationObserver | undefined;
    let bound: ReturnType<typeof setTimeout> | undefined;
    const decide = () => {
      decided = true;
      waiting?.disconnect();
      clearTimeout(bound);
      setState(read());
    };
    if (chosen() !== undefined || drawn.querySelector(DRAWING) === null) {
      decide();
    } else {
      setState({ cap: openRepliesCap(column.clientHeight), decided: false, open: false });
      waiting = new MutationObserver(() => {
        if (drawn.querySelector(DRAWING) === null) decide();
      });
      waiting.observe(drawn, { attributeFilter: ["aria-busy"], childList: true, subtree: true });
      bound = setTimeout(decide, LONGEST_DRAWING_MS);
    }
    let width = column.clientWidth;
    let height = column.clientHeight;
    const paneSizes = new ResizeObserver(() => {
      if (column.clientWidth === width && column.clientHeight === height) return;
      width = column.clientWidth;
      height = column.clientHeight;
      const next = read();
      if (!decided || typingIn(foot)) {
        setState((was) => ({ ...was, cap: next.cap }));
        return;
      }
      if (!next.open) handFocusToTheLine(parts);
      setState(next);
    });
    paneSizes.observe(column);
    return () => {
      paneSizes.disconnect();
      waiting?.disconnect();
      clearTimeout(bound);
    };
  }, [area, chosen, parts, root]);
  const choose = useCallback(
    (open: boolean) => {
      if (!open) handFocusToTheLine(parts);
      choices.set(threadId, open);
      setState((was) => ({ ...was, decided: true, open }));
    },
    [choices, parts, threadId]
  );
  useLayoutEffect(() => {
    if (sent) choose(true);
  }, [choose, sent]);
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
  order,
  threadId,
  unread,
}: {
  children: ReactNode;
  count: number;
  newest: FootReply;
  order: ThreadOrder;
  threadId: string;
  unread: boolean;
}): ReactNode {
  useRelativeTimeTick();
  const [root, setRoot] = useState<HTMLDivElement | null>(null);
  const area = useRef<HTMLDivElement>(null);
  const line = useRef<HTMLButtonElement>(null);
  const [parts] = useState<FootParts>({ area, line });
  const sent = useFootReplySent();
  const [{ cap, decided, open }, choose] = useFootOpen(root, parts, { sent, threadId });
  const areaId = useId();
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const names = useAgentText(newest.author);
  const mine = isViewer(newest.author, viewer);
  const [seen, setSeen] = useState(newest.id);
  useEffect(() => {
    if (open || mine) setSeen(newest.id);
  }, [mine, newest.id, open]);
  const fresh = !open && !mine && (unread || newest.id !== seen);
  useRepliesPlace(area, { count, mine, open, order, sent, unread });
  useEffect(() => {
    if (root === null || !open) return;
    const heard = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.isComposing) return;
      event.preventDefault();
      event.stopPropagation();
      choose(false);
    };
    root.addEventListener("keydown", heard);
    return () => root.removeEventListener("keydown", heard);
  }, [choose, open, root]);
  return (
    <div data-foot-conversation={decided ? (open ? "open" : "line") : "waiting"} ref={setRoot}>
      {open ? (
        <div
          className="overflow-y-auto px-4 pt-3 pb-2 max-md:px-3"
          data-foot-replies=""
          id={areaId}
          ref={area}
          style={cap > 0 ? { maxHeight: `${cap}px` } : undefined}
        >
          <div className="space-y-4">{children}</div>
        </div>
      ) : null}
      {decided ? (
        <div className={`text-sm ${pageInkText}`}>
          <DisclosureButton
            aria-controls={open ? areaId : undefined}
            data-foot-line=""
            data-foot-line-unread={fresh ? "" : undefined}
            onClick={() => choose(!open)}
            open={open}
            ref={line}
            row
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
                {newest.deleted == null ? (
                  <PlainText
                    markdown={newest.body}
                    max={240}
                    taskComments={EMPTY_CUT}
                    tree={newest.tree}
                  >
                    {(text) => <span className={fresh ? "font-medium" : ""}>{text ?? ""}</span>}
                  </PlainText>
                ) : (
                  <DeletedBody deleted={newest.deleted} />
                )}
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
          </DisclosureButton>
        </div>
      ) : (
        <FootLineRoom />
      )}
    </div>
  );
}
