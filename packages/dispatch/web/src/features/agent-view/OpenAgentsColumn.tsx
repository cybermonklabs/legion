import { DragOverlay, useDndContext, useDndMonitor } from "@dnd-kit/core";
import { SortableContext, useSortable, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { useQuery } from "@tanstack/react-query";
import {
  type MouseEvent,
  type MouseEventHandler,
  type ReactNode,
  type Ref,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";

import { userAgentStateQuery } from "../../api/queries";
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
import { isPlainClick, opensInThisTab } from "../refs/picture-lightbox";
import { DIALOG_SCOPE, type KeyBinding, useKeymap } from "../shell/keymap";
import { useDialog } from "../shell/useDialog";
import { type AgentWorkspace, otherPane, PANE_LABELS } from "./agent-workspace";
import { useLiveViewState } from "./live-views";
import { WorkspaceSeparator } from "./WorkspaceSeparator";
import {
  isCompactWorkspaceViewport,
  OPEN_AGENT_ATTRIBUTE,
  OPEN_AGENTS_SHEET_ATTRIBUTE,
} from "./workspace-focus";
import {
  DEFAULT_COLUMN_WIDTH,
  MAX_COLUMN_WIDTH,
  MIN_COLUMN_WIDTH,
  maxSplitColumnWidth,
  PANE_GAP,
  railInsetRoom,
  splitColumnMaxWidth,
} from "./workspace-width";

const OPEN_AGENTS_ID = "open-agents-list";
const BUTTON = `flex size-8 shrink-0 items-center justify-center rounded focus-visible:outline-none focus-visible:ring-2 ${railHoverBg} ${focusVisibleRing}`;

const sortableRowId = (sessionId: string) => `agent-row:${sessionId}`;

export function WorkspaceEmptyLine({
  ref,
  variant,
}: {
  ref?: Ref<HTMLParagraphElement>;
  variant: "pane" | "column";
}): ReactNode {
  const inColumn = variant === "column";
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
        className={
          inColumn
            ? `underline ${railAccentText} ${railAccentHoverText}`
            : `underline ${linkText} ${linkHoverText}`
        }
        to="/agents"
      >
        Agents
      </Link>{" "}
      or the sidebar.
    </p>
  );
}

/** The row in hand while a reader drags one, portalled to `body` so no box of the list clips it.
 *  It stands above the Open agents sheet it may be dragged in (`z-50`, the highest layer any
 *  panel of the page takes), in the layer a reference's hover card takes (`z-[60]`), which no
 *  drag brings up. */
function OpenAgentDragOverlay(): ReactNode {
  const { active } = useDndContext();
  const sessionId = active?.data.current?.sessionId;
  return createPortal(
    <DragOverlay dropAnimation={null} zIndex={60}>
      {typeof sessionId === "string" ? (
        <div
          className={`pointer-events-none max-w-60 rounded border p-2 text-sm shadow-lg ${railBorder} ${railBg} ${railText}`}
          data-testid="open-agent-drag-overlay"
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
  onNavigate: MouseEventHandler<HTMLAnchorElement> | undefined;
  rowNodes: Map<string, HTMLLIElement>;
  sessionId: string;
  unread: number;
  workspace: AgentWorkspace;
}): ReactNode {
  const name = useAgentText(sessionId).sessionText(sessionId, undefined);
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
      {...{ [OPEN_AGENT_ATTRIBUTE]: sessionId }}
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
  empty,
  emptyLine,
  getSheetTrigger,
  onClose,
  onCollapsedChange,
  onReorder,
  onSheetClose,
  onWidthChange,
  rowNodes,
  rowsShown,
  toggle,
  width,
  workspace,
}: {
  compact: boolean;
  empty: boolean;
  emptyLine: Ref<HTMLParagraphElement>;
  getSheetTrigger: () => HTMLElement | null;
  onClose: (sessionId: string) => void;
  onCollapsedChange: (collapsed: boolean) => void;
  onReorder: (sessionId: string, to: number) => void;
  onSheetClose: () => void;
  onWidthChange: (width: number) => void;
  rowNodes: Map<string, HTMLLIElement>;
  rowsShown: boolean;
  toggle: RefObject<HTMLButtonElement | null>;
  width: number;
  workspace: AgentWorkspace;
}): ReactNode {
  const column = useRef<HTMLElement>(null);
  const { area, opened, shown } = workspace;
  const sheetShown = compact && rowsShown;
  const navigatingFromSheet = useRef(false);
  const virtualRow = useRef<string | null>(null);
  const [announcement, setAnnouncement] = useState("");
  const split = workspace.right !== null;
  const [splitMax, setSplitMax] = useState(MAX_COLUMN_WIDTH);
  const columnMax = split ? Math.max(MIN_COLUMN_WIDTH, splitMax) : MAX_COLUMN_WIDTH;
  const measureLimit = useCallback(() => {
    const panes = area.current;
    if (!split || panes === null) return MAX_COLUMN_WIDTH;
    const box = rowsShown ? column.current : null;
    const paneWidth = panes.getBoundingClientRect().width;
    // Tailwind spacing steps are quarter-rem.
    const room =
      box === null
        ? railInsetRoom(parseFloat(getComputedStyle(document.documentElement).fontSize) / 4)
        : box.getBoundingClientRect().width + PANE_GAP;
    return maxSplitColumnWidth(paneWidth, room);
  }, [area, rowsShown, split]);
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
  const openSheetRow = (sessionId: string) => {
    navigatingFromSheet.current = true;
    workspace.openFromSheet(sessionId);
    onSheetClose();
  };
  const followSheetRow = (event: MouseEvent<HTMLAnchorElement>, sessionId: string) => {
    if (event.defaultPrevented) return;
    if (isPlainClick(event.nativeEvent) && opensInThisTab(event.currentTarget)) {
      event.preventDefault();
      openSheetRow(sessionId);
    } else {
      onSheetClose();
    }
  };
  const dialog = useDialog<HTMLElement>({
    initialFocusRef: toggle,
    onClose: onSheetClose,
    open: sheetShown,
    restoreFocusTo: () =>
      !navigatingFromSheet.current && isCompactWorkspaceViewport() ? getSheetTrigger() : null,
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
  const reorder = (sessionId: string, to: number) => {
    if (to < 0 || to >= opened.length || to === opened.indexOf(sessionId)) return;
    onReorder(sessionId, to);
    setAnnouncement(`Moved to position ${to + 1} of ${opened.length}.`);
  };
  const reorderStep = (direction: number) => {
    const session = selectedRow();
    if (session !== undefined) reorder(session, opened.indexOf(session) + direction);
  };
  const openSelected = (side: boolean) => {
    const session = selectedRow();
    if (session === undefined) return;
    if (sheetShown) {
      openSheetRow(session);
    } else {
      workspace.openAt(session, side ? otherPane(workspace.active) : workspace.active, side);
    }
  };

  useLayoutEffect(() => {
    if (sheetShown) navigatingFromSheet.current = false;
    if (!shown || rowsShown) virtualRow.current = null;
    if (!shown) setAnnouncement("");
  }, [rowsShown, sheetShown, shown]);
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
  let body: ReactNode = null;
  if (!rowsShown && !compact) {
    const expandBlocked = split && splitMax < MIN_COLUMN_WIDTH;
    body = (
      <aside
        aria-label="Collapsed open agents"
        className={`fixed inset-y-0 right-0 z-10 hidden w-14 justify-center border-l p-2 xl:flex ${railBorder} ${railBg} ${railText}`}
        data-testid="open-agents-rail"
      >
        <button
          aria-description={expandBlocked ? "The column does not fit beside two views." : undefined}
          aria-label="Expand open agents"
          className={`${BUTTON} min-h-11 min-w-11`}
          disabled={expandBlocked}
          onClick={() => {
            if (measureLimit() >= MIN_COLUMN_WIDTH) onCollapsedChange(false);
          }}
          ref={toggle}
          type="button"
        >
          <span aria-hidden="true">‹</span>
        </button>
      </aside>
    );
  } else if (rowsShown) {
    const contents = (
      <>
        <div className="flex shrink-0 flex-wrap items-center justify-between gap-1 px-2 pb-2">
          <h2 className="text-sm font-semibold">Open agents</h2>
          <button
            aria-label={compact ? "Close open agents" : "Collapse open agents"}
            className={BUTTON}
            onClick={compact ? onSheetClose : () => onCollapsedChange(true)}
            ref={toggle}
            type="button"
          >
            <span aria-hidden="true">{compact ? "×" : "›"}</span>
          </button>
        </div>
        {empty ? <WorkspaceEmptyLine ref={emptyLine} variant="column" /> : null}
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
                onClose={onClose}
                onNavigate={compact ? (event) => followSheetRow(event, sessionId) : undefined}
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
    body = compact ? (
      <>
        {/* A modal sheet stands with its backdrop above every panel and float of the page
            (`z-50`, the highest layer any takes), so none of them - the selection bar, the status
            corner, the chord indicator - is drawn over the backdrop or can be pressed while the
            sheet is open. */}
        <div
          aria-hidden="true"
          className={`fixed inset-0 z-50 xl:hidden ${backdrop50}`}
          onClick={onSheetClose}
        />
        <aside
          aria-label="Open agents"
          aria-modal="true"
          className={`fixed inset-y-0 right-0 z-50 flex w-80 max-w-[calc(100vw-2rem)] flex-col border-l p-2 shadow-2xl xl:hidden ${railBorder} ${railBg} ${railText}`}
          data-testid="open-agents-sheet"
          ref={dialog.containerRef}
          role="dialog"
          {...{ [OPEN_AGENTS_SHEET_ATTRIBUTE]: "" }}
        >
          {contents}
        </aside>
      </>
    ) : (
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
    );
  }
  return (
    <>
      <span aria-live="polite" className="sr-only">
        {announcement}
      </span>
      {body}
    </>
  );
}
