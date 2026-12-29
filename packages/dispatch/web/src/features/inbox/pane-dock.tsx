/** PROTOTYPE (approval reading, design D): the Inbox pane's pinned dock. The pane scrolls the
 *  item (request or question, then its documents); the dock under it holds the conversation and
 *  the box, in that order, for every kind. Throwaway: not for commit. */
import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";

import { whoAmIQuery } from "../../api/queries";
import type { Actor } from "../../api/types";
import { useRelativeTimeTick } from "../../components/list/age";
import { useTooltips } from "../../components/tooltips";
import { dsGhostControl } from "../../components/design-controls";
import { unreadDotBg } from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { INBOX_PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import type { DwellRef } from "../shell/useDwell";

export interface PaneDock {
  readonly conversation: HTMLElement | null;
  readonly box: HTMLElement | null;
  /** The item carries a document. */
  readonly document: boolean;
  /** One rule for every kind: the conversation stands open where the item leaves it at least
   *  35 % of the pane's height, else it rests as one line that opens upward over the item. */
  readonly mode: DockMode;
}

export type DockMode = "line" | "open";

/** The share of the pane's height the item must leave free for the conversation to stand open. */
export const OPEN_SHARE = 0.35;

/** The reader is busy in the box: a decision of the conversation's form waits. */
export function engagedIn(box: HTMLElement): boolean {
  return (
    box.contains(document.activeElement) ||
    [...box.querySelectorAll("textarea")].some((field) => field.value !== "")
  );
}

/** The card inside a docked pane: the dock's frame draws the card's border around both parts. */
export const DOCKED_CARD_FRAME = "relative w-full";
export const PaneDockContext = createContext<PaneDock | null>(null);

export function usePaneDock(): PaneDock | null {
  return useContext(PaneDockContext);
}

export function DockSlot({
  children,
  slot,
}: {
  children: ReactNode;
  slot: "box" | "conversation";
}): ReactNode {
  const host = usePaneDock()?.[slot] ?? null;
  return host === null ? null : createPortal(children, host);
}

// The list's place beside the pane, for the visit: a module value, not a stored preference.
let listHidden = false;
const listeners = new Set<() => void>();
function subscribeList(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}
export function setListHidden(next: boolean): void {
  if (next === listHidden) return;
  listHidden = next;
  for (const listener of listeners) listener();
}
export function useListHidden(): boolean {
  const hidden = useSyncExternalStore(
    subscribeList,
    () => listHidden,
    () => false
  );
  const narrow = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  return hidden && !narrow;
}

// The reader's place across the list's toggle: the first block in view, and how far into it the
// pane's top is, as a share of its height (the width changes, so its height does too).
const BLOCKS =
  "[data-ask-documents] .ProseMirror > *, [data-ask-documents] h1, [data-ask-documents] h2";
let heldBlock: { index: number; into: number; text: string } | null = null;

function paneScroller(): HTMLElement | null {
  return document.querySelector<HTMLElement>(
    "[data-pane-dock-frame] [data-testid=inbox-pane-scroller]"
  );
}

function firstBlockInView(scroller: HTMLElement) {
  const top = scroller.getBoundingClientRect().top;
  const blocks = [...scroller.querySelectorAll<HTMLElement>(BLOCKS)];
  const index = blocks.findIndex((block) => block.getBoundingClientRect().bottom > top + 1);
  return { block: blocks[index], blocks, index, top };
}

function holdFirstBlock(): void {
  const scroller = paneScroller();
  heldBlock = null;
  if (scroller === null || scroller.scrollTop < 1) return;
  const { block, index, top } = firstBlockInView(scroller);
  if (block === undefined) return;
  const box = block.getBoundingClientRect();
  heldBlock = {
    index,
    into: box.height === 0 ? 0 : (top - box.top) / box.height,
    text: (block.textContent ?? "").slice(0, 60),
  };
}

/** Puts the held block back at the pane's top where the place was lost, frame after frame for two
 *  seconds, since the pane draws the document again at its new width. Where the app's own reading
 *  place already holds that block at the top, it leaves the fine position to it. */
export function restoreHeldBlock(): () => void {
  const held = heldBlock;
  if (held === null) return () => undefined;
  let frames = 0;
  let handle = 0;
  const step = () => {
    frames += 1;
    const scroller = paneScroller();
    if (scroller !== null) {
      const { block, blocks, index } = firstBlockInView(scroller);
      const wanted = blocks[held.index];
      if (wanted !== undefined && (block === undefined || index !== held.index)) {
        const box = wanted.getBoundingClientRect();
        scroller.scrollTop +=
          box.top + held.into * box.height - scroller.getBoundingClientRect().top;
      }
    }
    if (frames < 120) handle = requestAnimationFrame(step);
    else heldBlock = null;
  };
  handle = requestAnimationFrame(step);
  return () => cancelAnimationFrame(handle);
}

function ListIcon({ hidden }: { hidden: boolean }): ReactNode {
  return (
    <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
      <rect
        height="11"
        rx="1.5"
        stroke="currentColor"
        strokeWidth="1.25"
        width="13"
        x="1.5"
        y="2.5"
      />
      <path d="M6 2.5v11" stroke="currentColor" strokeWidth="1.25" />
      <path
        d={hidden ? "M9.25 6.25 11 8l-1.75 1.75" : "M11 6.25 9.25 8 11 9.75"}
        stroke="currentColor"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="1.25"
      />
    </svg>
  );
}

// Whether the head's toggle is in view: the head scrolls away with the item, and the same toggle
// then floats in the frame's corner, so the reader reaches it without losing the place.
let headToggleShown = true;
const headListeners = new Set<() => void>();
function setHeadToggleShown(next: boolean): void {
  if (next === headToggleShown) return;
  headToggleShown = next;
  for (const listener of headListeners) listener();
}
function useHeadToggleShown(): boolean {
  return useSyncExternalStore(
    (listener) => {
      headListeners.add(listener);
      return () => headListeners.delete(listener);
    },
    () => headToggleShown,
    () => true
  );
}

/** The head's one control that gives the pane the list's width, and gives it back. Drawn only
 *  in the Inbox pane from the split width, where a list stands beside the item. `floating` is its
 *  copy in the frame's corner, drawn while the head's own one is scrolled out of view. */
export function ListToggle({ floating = false }: { floating?: boolean }): ReactNode {
  const dock = usePaneDock();
  const narrow = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const hidden = useListHidden();
  const tooltips = useTooltips();
  const headShown = useHeadToggleShown();
  const [button, setButton] = useState<HTMLButtonElement | null>(null);
  useEffect(() => {
    if (floating || button === null) return;
    const root = button.closest<HTMLElement>("[data-testid=inbox-pane-scroller]");
    const seen = new IntersectionObserver(
      ([entry]) => setHeadToggleShown(entry?.isIntersecting ?? true),
      { root, threshold: 0.6 }
    );
    seen.observe(button);
    return () => {
      seen.disconnect();
      setHeadToggleShown(true);
    };
  }, [button, floating]);
  if (dock === null || narrow || (floating && headShown)) return null;
  const label = hidden ? "Show the list" : "Hide the list";
  return (
    <button
      aria-label={label}
      aria-pressed={hidden}
      className={`${dsGhostControl} ${tooltips ? "" : pageInkText} ${floating ? "border border-page-line bg-page-pane shadow-sm" : ""}`}
      data-dock-list-toggle={floating ? "floating" : "head"}
      onClick={() => {
        holdFirstBlock();
        setListHidden(!hidden);
        restoreHeldBlock();
      }}
      ref={setButton}
      title={label}
      type="button"
    >
      <ListIcon hidden={hidden} />
    </button>
  );
}

export interface DockReply {
  readonly id: string;
  readonly author: Actor;
  readonly created_at: string;
  readonly body: string;
}

function plainStart(markdown: string): string {
  return markdown
    .replace(/```[\s\S]*?```/g, " ")
    .replace(/`([^`]*)`/g, "$1")
    .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/^\s*(?:>|#+|[-*+]|\d+\.)\s*/gm, "")
    .replace(/[*_~]/g, "")
    .replace(/\s+/g, " ")
    .trim();
}

function shortAge(at: string): string {
  const elapsed = Date.now() - Date.parse(at);
  if (Number.isNaN(elapsed)) return "";
  if (elapsed < 60_000) return "now";
  if (elapsed < 3_600_000) return `${Math.floor(elapsed / 60_000)}m`;
  if (elapsed < 48 * 3_600_000) return `${Math.floor(elapsed / 3_600_000)}h`;
  return `${Math.floor(elapsed / 86_400_000)}d`;
}

function isViewer(actor: Actor, viewer: string | undefined): boolean {
  return viewer !== undefined && actor.kind === "user" && actor.id === viewer;
}

const LINE_HEIGHT = "h-9";

function UnreadDot(): ReactNode {
  return (
    <span
      aria-label="Unread"
      className={`size-2 shrink-0 rounded-full ${unreadDotBg}`}
      data-dock-unread=""
      role="img"
    />
  );
}

/** One conversation in the dock: a line that opens upward over the document where the item has
 *  one, else the replies standing open in the height the item leaves free. Oldest first, so the
 *  newest is next to the box. */
export function DockConversation<Reply extends DockReply>({
  markNewest,
  render,
  replies,
  unread,
}: {
  markNewest?: DwellRef | undefined;
  render: (reply: Reply, newest: boolean) => ReactNode;
  replies: readonly Reply[];
  unread?: ReadonlySet<string> | undefined;
}): ReactNode {
  const dock = usePaneDock();
  if (dock === null || replies.length === 0) return null;
  return (
    <DockSlot slot="conversation">
      {dock.mode === "line" ? (
        <DockLine markNewest={markNewest} render={render} replies={replies} unread={unread} />
      ) : (
        <DockList markNewest={markNewest} render={render} replies={replies} />
      )}
    </DockSlot>
  );
}

function ReplyList<Reply extends DockReply>({
  markNewest,
  render,
  replies,
}: {
  markNewest?: DwellRef | undefined;
  render: (reply: Reply, newest: boolean) => ReactNode;
  replies: readonly Reply[];
}): ReactNode {
  const newest = replies.at(-1);
  return (
    <ol className="space-y-4" data-dock-replies="">
      {replies.map((reply) => (
        <li
          data-dock-reply={reply.id}
          key={reply.id}
          ref={reply === newest ? markNewest : undefined}
        >
          {render(reply, reply === newest)}
        </li>
      ))}
    </ol>
  );
}

/** The scroll top that shows the newest reply: the end, or the reply's own start where it is
 *  taller than the area, so its byline is never cut off. */
function newestTop(list: HTMLElement): number {
  const end = list.scrollHeight - list.clientHeight;
  const last = list.querySelector<HTMLElement>("[data-dock-reply]:last-child");
  if (last === null) return end;
  const start =
    last.getBoundingClientRect().top - list.getBoundingClientRect().top + list.scrollTop - 12;
  return Math.max(0, Math.min(end, start));
}

function useStickToEnd(list: HTMLElement | null, count: number, active: boolean): void {
  const atEnd = useRef(true);
  const placed = useRef(-1);
  useEffect(() => {
    if (list === null) return;
    const onScroll = () => {
      atEnd.current =
        list.scrollHeight - list.scrollTop - list.clientHeight < 24 ||
        Math.abs(list.scrollTop - placed.current) < 2;
    };
    list.addEventListener("scroll", onScroll, { passive: true });
    return () => list.removeEventListener("scroll", onScroll);
  }, [list]);
  const place = (element: HTMLElement) => {
    const top = newestTop(element);
    placed.current = top;
    element.scrollTop = top;
  };
  useLayoutEffect(() => {
    if (list === null || !active) return;
    atEnd.current = true;
    place(list);
  }, [list, active]);
  useLayoutEffect(() => {
    if (list === null || !active || !atEnd.current) return;
    place(list);
  }, [count]);
  // A reply's words draw after their first frame (rich text, names): stay at the end meanwhile.
  useEffect(() => {
    if (list === null || !active) return;
    const content = list.firstElementChild;
    if (content === null) return;
    const sizes = new ResizeObserver(() => {
      if (atEnd.current) place(list);
    });
    sizes.observe(content);
    sizes.observe(list);
    return () => sizes.disconnect();
  }, [list, active]);
}

function DockList<Reply extends DockReply>({
  markNewest,
  render,
  replies,
}: {
  markNewest?: DwellRef | undefined;
  render: (reply: Reply, newest: boolean) => ReactNode;
  replies: readonly Reply[];
}): ReactNode {
  const [list, setList] = useState<HTMLDivElement | null>(null);
  useStickToEnd(list, replies.length, true);
  return (
    <section
      aria-label="Replies"
      className="flex min-h-32 flex-1 flex-col border-t border-page-hair"
      data-dock-conversation="open"
    >
      <div
        className="min-h-0 flex-1 overflow-y-auto px-4 py-3 max-md:px-3"
        data-dock-scroll=""
        ref={setList}
      >
        <ReplyList markNewest={markNewest} render={render} replies={replies} />
      </div>
    </section>
  );
}

function DockLine<Reply extends DockReply>({
  markNewest,
  render,
  replies,
  unread,
}: {
  markNewest?: DwellRef | undefined;
  render: (reply: Reply, newest: boolean) => ReactNode;
  replies: readonly Reply[];
  unread?: ReadonlySet<string> | undefined;
}): ReactNode {
  useRelativeTimeTick();
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const newest = replies.at(-1) as Reply;
  const names = useAgentText(newest.author);
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const [seen, setSeen] = useState(newest.id);
  const [list, setList] = useState<HTMLDivElement | null>(null);
  useStickToEnd(list, replies.length, open);
  useEffect(() => {
    if (open || isViewer(newest.author, viewer)) setSeen(newest.id);
  }, [open, newest, viewer]);
  useEffect(() => {
    if (!open) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.isComposing) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      setOpen(false);
    };
    window.addEventListener("keydown", onKey, { capture: true });
    return () => window.removeEventListener("keydown", onKey, { capture: true });
  }, [open]);
  const mine = isViewer(newest.author, viewer);
  const fresh = !open && (newest.id !== seen || unread?.has(newest.id) === true) && !mine;
  const count = `${replies.length} ${replies.length === 1 ? "reply" : "replies"}`;
  return (
    <div className="relative shrink-0" data-dock-conversation="line">
      {open ? (
        <section
          aria-label="Replies"
          className="absolute inset-x-0 bottom-full z-20 flex max-h-[calc(var(--dock-pane-h,800px)*0.5)] flex-col border-t border-page-line bg-page-pane shadow-[0_-8px_16px_-8px_rgb(0_0_0/0.18)]"
          data-dock-panel=""
          id={panelId}
        >
          <div
            className="min-h-0 flex-1 overflow-y-auto px-4 py-3 max-md:px-3"
            data-dock-scroll=""
            ref={setList}
          >
            <ReplyList markNewest={markNewest} render={render} replies={replies} />
          </div>
        </section>
      ) : null}
      <button
        aria-controls={open ? panelId : undefined}
        aria-expanded={open}
        className={`flex ${LINE_HEIGHT} w-full min-w-0 items-center gap-2 border-t border-page-hair px-4 text-left text-sm outline-none hover:bg-page-hair/40 focus-visible:ring-2 focus-visible:ring-inset max-md:px-3 ${pageInkText}`}
        data-dock-line=""
        data-dock-line-fresh={fresh ? "" : undefined}
        onClick={() => setOpen((was) => !was)}
        type="button"
      >
        {fresh ? <UnreadDot /> : null}
        {open ? (
          <span className={`min-w-0 flex-1 truncate text-xs font-medium ${pageMutedText}`}>
            {count}
          </span>
        ) : (
          <span className="min-w-0 flex-1 truncate" data-dock-line-text="">
            <span className="font-medium">{mine ? "You" : names.label(newest.author)}</span>{" "}
            <span className={pageQuietText}>{shortAge(newest.created_at)}</span>
            {": "}
            <span className={fresh ? "font-medium" : ""}>{plainStart(newest.body)}</span>
          </span>
        )}
        <span
          className={`flex shrink-0 items-center gap-1 text-xs ${pageQuietText}`}
          data-dock-line-count=""
        >
          {open ? null : replies.length}
          <svg aria-hidden="true" className="h-3.5 w-3.5" fill="none" viewBox="0 0 16 16">
            <path
              d={open ? "M4 6l4 4 4-4" : "M4 10l4-4 4 4"}
              stroke="currentColor"
              strokeLinecap="round"
              strokeLinejoin="round"
              strokeWidth="1.5"
            />
          </svg>
        </span>
      </button>
    </div>
  );
}
