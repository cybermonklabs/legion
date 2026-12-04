import { DragOverlay, useDndContext, useDndMonitor } from "@dnd-kit/core";
import { SortableContext, useSortable, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type Ref, useCallback, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";

import { userAgentStateQuery } from "../../api/queries";
import { focusLost } from "../../components/focus-place";
import {
  backdrop50,
  focusVisibleRing,
  linkHoverText,
  linkText,
  railAccentHoverText,
  railAccentText,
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
import { DIALOG_SCOPE, type KeyBinding, useKeymap } from "../shell/keymap";
import { useDialog } from "../shell/useDialog";
import { type AgentWorkspace, otherPane, PANE_LABELS } from "./agent-workspace";
import { useLiveViewState } from "./live-views";
import { WorkspaceSeparator } from "./WorkspaceSeparator";
import {
  DEFAULT_COLUMN_WIDTH,
  MAX_COLUMN_WIDTH,
  MIN_COLUMN_WIDTH,
  maxSplitColumnWidth,
  splitColumnMaxWidth,
} from "./workspace-width";

const OPEN_AGENTS_ID = "open-agents-list";
const BUTTON = `flex size-8 shrink-0 items-center justify-center rounded focus-visible:outline-none focus-visible:ring-2 ${railHoverBg} ${focusVisibleRing}`;

const sortableRowId = (sessionId: string) => `agent-row:${sessionId}`;

export function WorkspaceEmptyLine({ ref }: { ref?: Ref<HTMLParagraphElement> }): ReactNode {
  const inColumn = ref !== undefined;
  return (
    <p
      className={
        inColumn
          ? `rounded px-1 text-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset ${focusVisibleRing}`
          : "text-sm"
      }
      ref={ref}
      tabIndex={inColumn ? -1 : undefined}
    >
      Open an agent from{" "}
      <Link
        className={`underline ${inColumn ? railAccentText : linkText} ${inColumn ? railAccentHoverText : linkHoverText}`}
        to="/agents"
      >
        Agents
      </Link>{" "}
      or the sidebar.
    </p>
  );
}

function OpenAgentDragOverlay(): ReactNode {
  const { active } = useDndContext();
  const sessionId = active?.data.current?.sessionId;
  return createPortal(
    <DragOverlay dropAnimation={null} zIndex={40}>
      {typeof sessionId === "string" ? (
        <div
          className={`pointer-events-none max-w-60 rounded border p-2 text-sm shadow-lg ${railBorder} ${railBg} ${railText}`}
        >
          <AgentName kind="static" sessionId={sessionId} storedTitle={undefined} />
        </div>
      ) : null}
    </DragOverlay>,
    document.body
  );
}

/** Groups: agent and unread count, controls, then view state and pane on a second line. */
function OpenAgentRow({
  compact,
  onClose,
  onNavigate,
  rowNodes,
  sessionId,
  unread,
  workspace,
}: {
  compact: boolean;
  onClose: (sessionId: string) => void;
  onNavigate: (() => void) | undefined;
  rowNodes: Map<string, HTMLLIElement>;
  sessionId: string;
  unread: number;
  workspace: AgentWorkspace;
}): ReactNode {
  const name = useAgentText().sessionText(sessionId, undefined);
  const state = useLiveViewState(sessionId);
  const pane = workspace.paneOf(sessionId);
  const active = workspace.activeSession === sessionId;
  const { listeners, setNodeRef, setActivatorNodeRef, transform, transition, isDragging } =
    useSortable({ id: sortableRowId(sessionId), data: { sessionId } });
  const rowRef = useCallback(
    (node: HTMLLIElement | null) => {
      setNodeRef(node);
      if (node === null) rowNodes.delete(sessionId);
      else rowNodes.set(sessionId, node);
    },
    [rowNodes, sessionId, setNodeRef]
  );
  const unavailable = workspace.besideUnavailable(sessionId);
  return (
    <li
      aria-current={active ? "true" : undefined}
      className={`flex min-w-0 flex-col rounded px-1.5 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset ${focusVisibleRing} ${active ? railActiveBg : ""} ${isDragging ? "opacity-50" : ""}`}
      data-open-agent={sessionId}
      data-pane-assignment={pane}
      data-testid="open-agent-row"
      data-view-state={state}
      ref={rowRef}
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
              onClick={() => workspace.openAt(sessionId, otherPane(workspace.active), true)}
              title={unavailable}
              type="button"
            >
              <span aria-hidden="true">⊞</span>
            </button>
          )}
          <button
            aria-label={`Close ${name}`}
            className={BUTTON}
            onClick={() => onClose(sessionId)}
            type="button"
          >
            <span aria-hidden="true">×</span>
          </button>
        </div>
      </div>
      <div className={`pb-1 pl-1 text-xs ${railSecondaryText}`}>
        <span>{state}</span>
        {pane === undefined ? null : <span> · {PANE_LABELS[pane]}</span>}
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
  const emptyLine = useRef<HTMLParagraphElement>(null);
  const closeFocus = useRef<{ sessionId: string; target: string | undefined } | null>(null);
  const { area, left, opened, shown } = workspace;
  const empty = left === null && opened.length === 0;
  const sheetShown = shown && compact && sheetOpen;
  const rowsShown = shown && (compact ? sheetOpen : !collapsed);
  const [rowNodes] = useState(() => new Map<string, HTMLLIElement>());
  const virtualRow = useRef<string | null>(null);
  const [announcement, setAnnouncement] = useState("");
  const restoreFocus = useRef<{ node: HTMLElement; sessionId: string; to: number } | null>(null);
  const split = workspace.right !== null;
  const [splitMax, setSplitMax] = useState(MAX_COLUMN_WIDTH);
  const columnMax = split ? Math.max(MIN_COLUMN_WIDTH, splitMax) : MAX_COLUMN_WIDTH;
  const measureLimit = useCallback(() => {
    const panes = area.current;
    if (!split || panes === null) return MAX_COLUMN_WIDTH;
    const box = collapsed ? null : column.current;
    const paneWidth = panes.getBoundingClientRect().width;
    // Tailwind spacing steps are quarter-rem. Only the collapsed rail needs the inset delta.
    const spacing =
      box === null ? parseFloat(getComputedStyle(document.documentElement).fontSize) / 4 : 0;
    return maxSplitColumnWidth(paneWidth, box?.getBoundingClientRect().width ?? null, spacing);
  }, [area, collapsed, split]);
  useLayoutEffect(() => {
    const panes = area.current;
    if (!split || !shown || compact || panes === null) return;
    const box = column.current;
    const measure = () => setSplitMax(measureLimit());
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(panes);
    if (box !== null) observer.observe(box);
    return () => observer.disconnect();
  }, [area, compact, measureLimit, shown, split]);
  const resize = (next: number) => {
    // Read both boxes at the write, not the previous observer delivery during a drag.
    const max = measureLimit();
    if (max >= MIN_COLUMN_WIDTH) onWidthChange(Math.min(next, max));
  };
  const dialog = useDialog<HTMLElement>({
    initialFocusRef: close,
    onClose: onSheetClose,
    open: sheetShown,
  });

  const selectedRow = (): string | undefined => {
    if (!rowsShown) {
      const selected = virtualRow.current;
      return selected !== null && opened.includes(selected) ? selected : undefined;
    }
    const focused = document.activeElement;
    for (const [sessionId, row] of rowNodes) {
      if (row.contains(focused)) return sessionId;
    }
    return undefined;
  };
  const step = (direction: number) => {
    const selected = selectedRow();
    const index =
      selected === undefined ? (direction > 0 ? -1 : opened.length) : opened.indexOf(selected);
    const target = opened[Math.max(0, Math.min(opened.length - 1, index + direction))];
    if (target === undefined) return;
    if (rowsShown) rowNodes.get(target)?.focus();
    else virtualRow.current = target;
  };
  const closeRow = (sessionId: string) => {
    if (rowNodes.get(sessionId)?.contains(document.activeElement)) {
      const index = opened.indexOf(sessionId);
      closeFocus.current = { sessionId, target: opened[index + 1] ?? opened[index - 1] };
    }
    workspace.close(sessionId);
  };
  const reorder = (sessionId: string, to: number) => {
    if (to < 0 || to >= opened.length || to === opened.indexOf(sessionId)) return;
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && rowNodes.get(sessionId)?.contains(focused)) {
      restoreFocus.current = { node: focused, sessionId, to };
    }
    workspace.reorder(sessionId, to);
    setAnnouncement(`Moved to position ${to + 1} of ${opened.length}.`);
  };
  const reorderStep = (direction: number) => {
    const session = selectedRow();
    if (session !== undefined) reorder(session, opened.indexOf(session) + direction);
  };
  const openSelected = (side: boolean) => {
    const session = selectedRow();
    if (session === undefined) return;
    const pane = side ? otherPane(workspace.active) : workspace.active;
    workspace.openAt(session, pane, side);
    if (sheetShown) onSheetClose();
  };

  useLayoutEffect(() => {
    if (!shown || rowsShown) virtualRow.current = null;
    if (!shown) setAnnouncement("");
  }, [rowsShown, shown]);
  useLayoutEffect(() => {
    const request = closeFocus.current;
    if (request === null) return;
    if (!rowsShown) {
      closeFocus.current = null;
      return;
    }
    // Removing the last row can commit before navigation clears the pane.
    if (opened.includes(request.sessionId) || (request.target === undefined && !empty)) return;
    closeFocus.current = null;
    if (!focusLost()) return;
    const target = request.target === undefined ? emptyLine.current : rowNodes.get(request.target);
    target?.focus();
  }, [empty, opened, rowNodes, rowsShown]);
  useLayoutEffect(() => {
    const move = restoreFocus.current;
    if (move === null || opened[move.to] !== move.sessionId) return;
    restoreFocus.current = null;
    if (move.node.isConnected && document.activeElement === document.body) move.node.focus();
  }, [opened]);
  useDndMonitor({
    onDragEnd: ({ active, over }) => {
      const sessionId = active.data.current?.sessionId;
      const target = over?.data.current?.sessionId;
      if (typeof sessionId === "string" && typeof target === "string") {
        reorder(sessionId, opened.indexOf(target));
      }
    },
  });

  const rowKeys: KeyBinding[] = [
    {
      effect: "moves the reader",
      id: "agent-next-row",
      keys: "j",
      label: "Next open agent",
      palette: false,
      run: () => step(1),
      when: () => opened.length > 0,
    },
    {
      effect: "moves the reader",
      id: "agent-previous-row",
      keys: "k",
      label: "Previous open agent",
      palette: false,
      run: () => step(-1),
      when: () => opened.length > 0,
    },
    {
      effect: "moves the reader",
      id: "agent-open-row",
      keys: "o",
      label: "Open selected agent",
      run: () => openSelected(false),
      when: () => selectedRow() !== undefined,
    },
    {
      effect: "moves the reader",
      id: "agent-enter-row",
      keys: "Enter",
      label: "Open selected agent",
      palette: false,
      run: () => openSelected(false),
      when: () =>
        selectedRow() !== undefined &&
        !document.activeElement?.closest("a,button,[role=button],[role=separator]"),
    },
    {
      effect: "moves the reader",
      id: "agent-row-down",
      keys: "Shift+J",
      label: "Move selected agent down",
      run: () => reorderStep(1),
      when: () => selectedRow() !== undefined,
    },
    {
      effect: "moves the reader",
      id: "agent-row-up",
      keys: "Shift+K",
      label: "Move selected agent up",
      run: () => reorderStep(-1),
      when: () => selectedRow() !== undefined,
    },
  ];
  if (!compact) {
    rowKeys.push({
      effect: "moves the reader",
      id: "agent-open-side",
      keys: "s",
      label: "Open selected agent to the side",
      run: () => openSelected(true),
      when: () => {
        const session = selectedRow();
        return session !== undefined && workspace.besideUnavailable(session) === undefined;
      },
    });
  }
  useKeymap("agent-live", shown ? rowKeys : []);
  useKeymap(
    DIALOG_SCOPE,
    sheetShown
      ? rowKeys.map((key) => ({
          ...key,
          when: () =>
            dialog.containerRef.current?.contains(document.activeElement) === true &&
            key.when?.() !== false,
        }))
      : []
  );

  const agentState = useQuery({
    ...userAgentStateQuery(),
    enabled: rowsShown,
  }).data;
  if (!shown) return null;
  const status = (
    <span aria-live="polite" className="sr-only">
      {announcement}
    </span>
  );
  if (compact && !sheetShown) return status;
  if (!compact && collapsed) {
    const expandBlocked = split && splitMax < MIN_COLUMN_WIDTH;
    return (
      <>
        {status}
        <aside
          aria-label="Collapsed open agents"
          className={`fixed inset-y-0 right-0 z-10 hidden w-14 justify-center border-l p-2 xl:flex ${railBorder} ${railBg} ${railText}`}
          data-testid="open-agents-rail"
        >
          <button
            aria-description={
              expandBlocked ? "The column does not fit beside two views." : undefined
            }
            aria-label="Expand open agents"
            className={`${BUTTON} min-h-11 min-w-11`}
            disabled={expandBlocked}
            onClick={() => {
              if (measureLimit() >= MIN_COLUMN_WIDTH) onCollapsedChange(false);
            }}
            type="button"
          >
            <span aria-hidden="true">‹</span>
          </button>
        </aside>
      </>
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
      {empty ? <WorkspaceEmptyLine ref={emptyLine} /> : null}
      <SortableContext items={opened.map(sortableRowId)} strategy={verticalListSortingStrategy}>
        <ul
          aria-label="Open agents"
          className="min-h-0 flex-1 space-y-1 overflow-y-auto px-1"
          id={OPEN_AGENTS_ID}
        >
          {opened.map((sessionId) => (
            <OpenAgentRow
              compact={compact}
              key={sessionId}
              onClose={closeRow}
              onNavigate={compact ? onSheetClose : undefined}
              rowNodes={rowNodes}
              sessionId={sessionId}
              unread={agentState?.[sessionId]?.unread_replies ?? 0}
              workspace={workspace}
            />
          ))}
        </ul>
      </SortableContext>
      <OpenAgentDragOverlay />
    </>
  );
  if (compact) {
    return (
      <>
        {status}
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
    <>
      {status}
      <aside
        aria-label="Open agents"
        className={`relative hidden min-h-0 shrink-0 flex-col rounded-lg border p-1 xl:flex ${railBorder} ${railBg} ${railText}`}
        data-testid="open-agents-column"
        ref={column}
        style={{ width, maxWidth: split ? splitColumnMaxWidth : undefined }}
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
    </>
  );
}
