import { SortableContext, useSortable, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { userAgentStateQuery } from "../../api/queries";
import {
  backdrop50,
  focusVisibleRing,
  linkHoverText,
  linkText,
  railActiveBg,
  railBadgeBg,
  railBadgeText,
  railBg,
  railBorder,
  railHoverBg,
  railSecondaryText,
  railText,
} from "../../theme/shell-classes";
import { unreadRepliesLabel } from "../agents/unread";
import { AgentName, useAgentText } from "../refs/AgentName";
import { useDialog } from "../shell/useDialog";
import { type AgentWorkspace, SPLIT_UNAVAILABLE } from "./agent-workspace";
import { useLiveViewState } from "./live-views";
import { WorkspaceSeparator } from "./WorkspaceSeparator";
import {
  DEFAULT_COLUMN_WIDTH,
  MAX_COLUMN_WIDTH,
  MIN_COLUMN_WIDTH,
  MIN_TWO_PANE_WIDTH,
  maxSplitColumnWidth,
  PANE_GAP,
} from "./workspace-width";

const OPEN_AGENTS_ID = "open-agents-list";
const BUTTON = `flex size-8 shrink-0 items-center justify-center rounded focus-visible:outline-none focus-visible:ring-2 ${railHoverBg} ${focusVisibleRing}`;

const sortableRowId = (sessionId: string) => `agent-row:${sessionId}`;

function maxExpandedColumnWidth(panes: HTMLElement): number {
  const main = panes.closest("main");
  if (main === null) return MAX_COLUMN_WIDTH;
  const { paddingRight, paddingTop } = getComputedStyle(main);
  // The collapsed rail adds a right inset; the expanded layout uses the same inset as the top.
  return maxSplitColumnWidth(
    panes.getBoundingClientRect().width +
      parseFloat(paddingRight) -
      parseFloat(paddingTop) -
      PANE_GAP
  );
}

export function WorkspaceEmptyLine(): ReactNode {
  return (
    <p className="text-sm">
      Open an agent from{" "}
      <Link className={`underline ${linkText} ${linkHoverText}`} to="/agents">
        Agents
      </Link>{" "}
      or the sidebar.
    </p>
  );
}

/** Groups: agent and unread count, controls, then view state and pane on a second line. */
function OpenAgentRow({
  compact,
  onNavigate,
  sessionId,
  unread,
  workspace,
}: {
  compact: boolean;
  onNavigate: (() => void) | undefined;
  sessionId: string;
  unread: number;
  workspace: AgentWorkspace;
}): ReactNode {
  const name = useAgentText().sessionText(sessionId, undefined);
  const state = useLiveViewState(sessionId);
  const pane = workspace.paneOf(sessionId);
  const active = workspace.activeSession === sessionId;
  const beside = workspace.active === "left" ? "right" : "left";
  const { listeners, setNodeRef, setActivatorNodeRef, transform, transition, isDragging } =
    useSortable({ id: sortableRowId(sessionId), data: { sessionId } });
  const unavailable = !workspace.canSplit
    ? SPLIT_UNAVAILABLE
    : workspace.left === null
      ? "Open an agent in the first pane."
      : active && workspace.right === null
        ? "Open a second pane first."
        : undefined;
  return (
    <li
      aria-current={active ? "true" : undefined}
      className={`flex min-w-0 flex-col rounded px-1.5 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset ${focusVisibleRing} ${active ? railActiveBg : ""} ${isDragging ? "opacity-50" : ""}`}
      data-open-agent={sessionId}
      data-pane-assignment={pane}
      data-testid="open-agent-row"
      data-view-state={state}
      ref={setNodeRef}
      style={{
        transform:
          transform === null ? undefined : `translate3d(${transform.x}px, ${transform.y}px, 0)`,
        transition,
      }}
      tabIndex={-1}
      onMouseDown={(event) => {
        if (!(event.target instanceof Element) || !event.target.closest("a,button"))
          listeners?.onMouseDown?.(event);
      }}
      onTouchStart={(event) => {
        if (!(event.target instanceof Element) || !event.target.closest("a,button"))
          listeners?.onTouchStart?.(event);
      }}
    >
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-1">
        <div className="flex min-w-0 flex-1 basis-20 items-center gap-1 text-sm">
          <span className="min-w-0 flex-1 truncate" title={name}>
            <AgentName
              className="min-w-0 max-w-full"
              onNavigate={onNavigate}
              sessionId={sessionId}
              storedTitle={undefined}
            />
          </span>
          {unread > 0 ? (
            <span
              className={`shrink-0 rounded-full px-1.5 text-xs ${railBadgeBg} ${railBadgeText}`}
              title={unreadRepliesLabel(unread)}
            >
              {unread}
            </span>
          ) : null}
        </div>
        <div className="ml-auto flex shrink-0 items-center">
          <button
            aria-label={`Drag to reorder ${name}`}
            className={`${BUTTON} touch-none cursor-grab`}
            ref={setActivatorNodeRef}
            type="button"
            {...listeners}
          >
            <span aria-hidden="true">⠿</span>
          </button>
          {compact ? null : (
            <button
              aria-description={unavailable}
              aria-label={`Open ${name} to the side`}
              className={`${BUTTON} disabled:opacity-50`}
              disabled={unavailable !== undefined}
              onClick={() => workspace.openAt(sessionId, beside, true)}
              title={unavailable}
              type="button"
            >
              <span aria-hidden="true">⊞</span>
            </button>
          )}
          <button
            aria-label={`Close ${name}`}
            className={BUTTON}
            onClick={() => workspace.close(sessionId)}
            type="button"
          >
            <span aria-hidden="true">×</span>
          </button>
        </div>
      </div>
      <div className={`pb-1 pl-1 text-xs ${railSecondaryText}`}>
        <span>{state}</span>
        {pane === undefined ? null : <span> · {pane === "left" ? "Left pane" : "Right pane"}</span>}
      </div>
    </li>
  );
}

export function OpenAgentsColumn({
  compact,
  collapsed,
  onCollapsedChange,
  onSheetClose,
  onWidthChange,
  sheetOpen,
  width,
  workspace,
}: {
  compact: boolean;
  collapsed: boolean;
  onCollapsedChange: (collapsed: boolean) => void;
  onSheetClose: () => void;
  onWidthChange: (width: number) => void;
  sheetOpen: boolean;
  width: number;
  workspace: AgentWorkspace;
}): ReactNode {
  const close = useRef<HTMLButtonElement>(null);
  const column = useRef<HTMLElement>(null);
  const { area, shown } = workspace;
  const split = workspace.right !== null;
  const [splitMax, setSplitMax] = useState(MAX_COLUMN_WIDTH);
  const columnMax = split ? Math.max(MIN_COLUMN_WIDTH, splitMax) : MAX_COLUMN_WIDTH;
  useLayoutEffect(() => {
    const panes = area.current;
    if (!split || !shown || compact || panes === null) return;
    const box = collapsed ? null : column.current;
    const measure = () => {
      const max =
        box === null
          ? maxExpandedColumnWidth(panes)
          : maxSplitColumnWidth(
              panes.getBoundingClientRect().width + box.getBoundingClientRect().width
            );
      setSplitMax(max);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(panes);
    if (box !== null) observer.observe(box);
    return () => observer.disconnect();
  }, [area, collapsed, compact, shown, split]);
  const resize = (next: number) => {
    const box = column.current;
    const panes = area.current;
    if (!split || box === null || panes === null) {
      onWidthChange(next);
      return;
    }
    // Read both boxes at the write, not the previous observer delivery during a drag.
    const max = maxSplitColumnWidth(
      panes.getBoundingClientRect().width + box.getBoundingClientRect().width
    );
    if (max >= MIN_COLUMN_WIDTH) onWidthChange(Math.min(next, max));
  };
  const dialog = useDialog<HTMLElement>({
    initialFocusRef: close,
    onClose: onSheetClose,
    open: workspace.shown && compact && sheetOpen,
  });
  const agentState = useQuery({
    ...userAgentStateQuery(),
    enabled: workspace.shown && (compact ? sheetOpen : !collapsed),
  }).data;
  if (!workspace.shown || (compact && !sheetOpen)) return null;
  if (!compact && collapsed) {
    return (
      <aside
        aria-label="Collapsed open agents"
        className={`fixed inset-y-0 right-0 z-10 hidden w-14 justify-center border-l p-2 xl:flex ${railBorder} ${railBg} ${railText}`}
        data-testid="open-agents-rail"
      >
        <button
          aria-description={
            split && splitMax < MIN_COLUMN_WIDTH
              ? "The column does not fit beside two views."
              : undefined
          }
          aria-label="Expand open agents"
          className={`${BUTTON} min-h-11 min-w-11`}
          disabled={split && splitMax < MIN_COLUMN_WIDTH}
          onClick={() => {
            const panes = area.current;
            if (!split || (panes !== null && maxExpandedColumnWidth(panes) >= MIN_COLUMN_WIDTH)) {
              onCollapsedChange(false);
            }
          }}
          type="button"
        >
          <span aria-hidden="true">‹</span>
        </button>
      </aside>
    );
  }

  const contents = (
    <>
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-1 px-2 pb-2">
        <h2 className="text-sm font-semibold">Open agents</h2>
        <button
          aria-label={compact ? "Close open agents" : "Collapse open agents"}
          className={BUTTON}
          onClick={compact ? onSheetClose : () => onCollapsedChange(true)}
          ref={close}
          type="button"
        >
          <span aria-hidden="true">{compact ? "×" : "›"}</span>
        </button>
      </div>
      <SortableContext
        items={workspace.opened.map(sortableRowId)}
        strategy={verticalListSortingStrategy}
      >
        <ul
          aria-label="Open agents"
          className="min-h-0 flex-1 space-y-1 overflow-y-auto px-1"
          id={OPEN_AGENTS_ID}
        >
          {workspace.opened.map((sessionId) => (
            <OpenAgentRow
              compact={compact}
              key={sessionId}
              onNavigate={compact ? onSheetClose : undefined}
              sessionId={sessionId}
              unread={agentState?.[sessionId]?.unread_replies ?? 0}
              workspace={workspace}
            />
          ))}
        </ul>
      </SortableContext>
    </>
  );
  if (compact) {
    return (
      <>
        <div
          aria-hidden="true"
          className={`fixed inset-0 z-20 xl:hidden ${backdrop50}`}
          onClick={onSheetClose}
        />
        <aside
          aria-label="Open agents"
          aria-modal="true"
          className={`fixed inset-y-0 right-0 z-30 flex w-80 max-w-[calc(100vw-2rem)] flex-col border-l p-2 shadow-2xl xl:hidden ${railBorder} ${railBg} ${railText}`}
          data-testid="open-agents-sheet"
          ref={dialog.containerRef}
          role="dialog"
        >
          {contents}
        </aside>
      </>
    );
  }
  return (
    <aside
      aria-label="Open agents"
      className={`relative hidden min-h-0 shrink-0 flex-col rounded-lg border p-1 xl:flex ${railBorder} ${railBg} ${railText}`}
      data-testid="open-agents-column"
      ref={column}
      style={{
        width,
        // Also cap the box before the observer runs, including when expanding a collapsed rail.
        maxWidth: split
          ? `max(${MIN_COLUMN_WIDTH}px, calc(100% - ${MIN_TWO_PANE_WIDTH + PANE_GAP}px))`
          : undefined,
      }}
    >
      <WorkspaceSeparator
        className="absolute top-0 -left-1 z-10 h-full w-2"
        controls={OPEN_AGENTS_ID}
        id="open-agents-resizer"
        label="Resize open agents"
        max={columnMax}
        min={MIN_COLUMN_WIDTH}
        onReset={() => resize(DEFAULT_COLUMN_WIDTH)}
        onResize={resize}
        reversed
        value={Math.min(width, columnMax)}
      />
      {contents}
    </aside>
  );
}
