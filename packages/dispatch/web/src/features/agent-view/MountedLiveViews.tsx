import {
  type Active,
  type CollisionDetection,
  closestCorners,
  DndContext,
  type DragEndEvent,
  MouseSensor,
  pointerWithin,
  TouchSensor,
  useDndContext,
  useDroppable,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import {
  type ComponentProps,
  lazy,
  type ReactNode,
  type RefObject,
  Suspense,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { ARM_ON_PRESS } from "../../components/focus-place";
import {
  focusVisibleOutline,
  secondaryButtonCompact,
  workspaceDropTarget,
} from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { type AgentPane, type AgentWorkspace, otherPane, PANE_LABELS } from "./agent-workspace";
import { useMountedLiveViews } from "./live-views";
import { OpenAgentsColumn, WorkspaceEmptyLine } from "./OpenAgentsColumn";
import { WorkspaceSeparator } from "./WorkspaceSeparator";
import {
  FOCUS_PENDING,
  focusLostFrom,
  isCompactWorkspaceViewport,
  PANE_ATTRIBUTE,
  paneElement,
  useWorkspaceFocusFallback,
  workspaceFocusAvailable,
} from "./workspace-focus";
import { DEFAULT_PANE_SHARE, MIN_PANE_WIDTH, PANE_GAP, paneWidths } from "./workspace-width";

const AgentConversationPage = lazy(() =>
  import("./AgentConversationPage").then((module) => ({ default: module.AgentConversationPage }))
);

/** The shell mounts the session views beside, rather than inside, the routes. */
export function LiveViewRoute(): null {
  return null;
}

const EMPTY_RIGHT = "agent-pane-empty-right";
const PANE_BUTTON = `${secondaryButtonCompact} px-2`;
/** What every mark of a place a dragged row can be dropped on shares: a dashed rule over what is
 *  there, centring the short line that says where the row opens, and taking no pointer. Each
 *  mark adds its own wash. */
const DROP_MARK = `pointer-events-none z-10 flex items-center justify-center rounded-lg border-2 border-dashed ${workspaceDropTarget.border}`;

const paneCollision: CollisionDetection = (args) => {
  const hits = pointerWithin(args);
  // In one-pane mode the vacant right-hand target overlays part of the left pane.
  const right = hits.find((hit) => hit.id === EMPTY_RIGHT);
  if (right !== undefined) return [right];
  if (hits.length) return hits;
  return args.pointerCoordinates === null ? closestCorners(args) : [];
};

/** Whether the empty right drop zone is shown: the workspace is shown with no right pane, and the
 *  row a drag holds is one whose session may open beside the left one. */
function emptyRightShown(workspace: AgentWorkspace, active: Active | null): boolean {
  const sessionId = active?.data.current?.sessionId;
  return (
    workspace.shown &&
    typeof sessionId === "string" &&
    workspace.right === null &&
    workspace.besideUnavailable(sessionId) === undefined
  );
}

function PaneControls({
  onClose,
  pane,
  sessionId,
  workspace,
}: {
  onClose: (sessionId: string) => void;
  pane: AgentPane;
  sessionId: string;
  workspace: AgentWorkspace;
}): ReactNode {
  const other = otherPane(pane);
  const next = workspace.nextAgent;
  const unavailable = workspace.besideUnavailable(next);
  return (
    <div className="ml-auto flex shrink-0 items-center gap-1">
      {workspace.right === null ? (
        <button
          aria-description={unavailable}
          aria-label="Open next agent to the side"
          className={PANE_BUTTON}
          disabled={unavailable !== undefined}
          onClick={() => {
            if (next !== undefined) workspace.openAt(next, other);
          }}
          title={unavailable}
          type="button"
        >
          <span aria-hidden="true">⊞</span>
        </button>
      ) : (
        <button
          aria-label={`Move to ${PANE_LABELS[other].toLowerCase()}`}
          className={PANE_BUTTON}
          onClick={() => workspace.openAt(sessionId, other, true)}
          type="button"
        >
          <span aria-hidden="true">{other === "right" ? "→" : "←"}</span>
        </button>
      )}
      <button
        aria-label={`Close ${PANE_LABELS[pane].toLowerCase()}`}
        className={PANE_BUTTON}
        onClick={() => onClose(sessionId)}
        type="button"
      >
        <span aria-hidden="true">×</span>
      </button>
    </div>
  );
}

function LivePane({
  compact,
  onClose,
  sessionId,
  workspace,
}: {
  compact: boolean;
  onClose: (sessionId: string) => void;
  sessionId: string;
  workspace: AgentWorkspace;
}): ReactNode {
  const pane = workspace.paneOf(sessionId);
  const visible = pane !== undefined;
  const { active, isOver, setNodeRef } = useDroppable({
    disabled: !visible || compact,
    id: `agent-pane:${sessionId}`,
    data: { pane },
  });
  // The grid cell the pane stands in, which its drop mark shares.
  const cell = pane === undefined ? undefined : { gridColumn: pane === "left" ? 1 : 2, gridRow: 1 };
  return (
    <>
      <section
        aria-hidden={visible ? undefined : true}
        aria-label={pane === undefined ? undefined : PANE_LABELS[pane]}
        // The area clips whatever is drawn past its edges, which the pane meets, and the pane's own
        // children cover an inset ring (a `box-shadow`), so its focus is an outline inside its box,
        // painted above the content in ordinary and in forced colours alike.
        className={
          visible
            ? `flex min-h-0 min-w-0 flex-col rounded focus-visible:outline-2 focus-visible:-outline-offset-2 ${focusVisibleOutline}`
            : "invisible fixed inset-0"
        }
        data-active-pane={visible && workspace.active === pane ? "true" : undefined}
        data-front={visible ? "true" : "false"}
        data-session-id={sessionId}
        data-testid="agent-live-view"
        id={pane === undefined ? undefined : `agent-pane-${pane}`}
        inert={!visible}
        onFocusCapture={
          visible && workspace.invalid === null ? () => workspace.select(sessionId) : undefined
        }
        ref={setNodeRef}
        style={cell}
        tabIndex={visible ? -1 : undefined}
        {...{ [PANE_ATTRIBUTE]: pane }}
      >
        <ErrorBoundary region="this live view" resetKey={sessionId}>
          <Suspense fallback={null}>
            <AgentConversationPage
              front={visible}
              paneControls={
                pane !== undefined &&
                workspace.invalid === null &&
                (!compact || workspace.right !== null) ? (
                  <PaneControls
                    onClose={onClose}
                    pane={pane}
                    sessionId={sessionId}
                    workspace={workspace}
                  />
                ) : undefined
              }
              sessionId={sessionId}
            />
          </Suspense>
        </ErrorBoundary>
      </section>
      {/* A drag over the pane draws its drop mark as an item of the pane's own grid cell, after
          the pane: inside the pane's box, which the area's clip cannot cut, and over the pane's
          content, which would cover a mark the pane drew as its own background or shadow. While
          the empty right zone is shown, a pointer over the right half is the zone's alone
          (`paneCollision`), so the left pane's mark covers the left half and meets the zone's
          mark in the middle. */}
      {pane !== undefined && isOver ? (
        <div
          aria-hidden="true"
          className={`${DROP_MARK} min-h-0 min-w-0 overflow-hidden ${pane === "left" && emptyRightShown(workspace, active) ? "w-1/2 justify-self-start" : ""} ${workspaceDropTarget.over}`}
          data-testid="agent-pane-drop-mark"
          style={cell}
        >
          {`Drop to open in the ${PANE_LABELS[pane].toLowerCase()}`}
        </div>
      ) : null}
    </>
  );
}

function EmptyRightDropZone({ workspace }: { workspace: AgentWorkspace }): ReactNode {
  const { active } = useDndContext();
  const visible = emptyRightShown(workspace, active);
  const { isOver, setNodeRef } = useDroppable({
    disabled: !visible,
    id: EMPTY_RIGHT,
    data: { pane: "right" },
  });
  if (!visible) return null;
  return (
    <div
      aria-hidden="true"
      className={`${DROP_MARK} absolute inset-y-0 right-0 w-1/2 ${isOver ? workspaceDropTarget.over : workspaceDropTarget.resting}`}
      data-testid="agent-right-drop-zone"
      ref={setNodeRef}
    >
      Drop to open in the right pane
    </div>
  );
}

function availableFocus(node: HTMLElement | null): HTMLElement | null {
  return node !== null && workspaceFocusAvailable(node) ? node : null;
}

type ColumnProps = Pick<
  ComponentProps<typeof OpenAgentsColumn>,
  "compact" | "onCollapsedChange" | "onSheetClose" | "onWidthChange" | "width"
>;

/** Every session keeps the same React parent and key when it changes panes. */
export function MountedLiveViews({
  collapsed,
  onCollapsedChange,
  sheetOpen,
  sheetTriggerRef,
  workspace,
  ...column
}: ColumnProps & {
  collapsed: boolean;
  sheetOpen: boolean;
  sheetTriggerRef?: RefObject<HTMLButtonElement | null>;
  workspace: AgentWorkspace;
}): ReactNode {
  const { area, activeSession, areaWidth, invalid, left, opened, right, share, shown } = workspace;
  const { compact } = column;
  const rowsShown = shown && (compact ? sheetOpen : !collapsed);
  const empty = left === null && opened.length === 0;
  const emptyInColumn = rowsShown && empty;
  const root = useRef<HTMLDivElement>(null);
  const [rowNodes] = useState(() => new Map<string, HTMLLIElement>());
  const columnToggle = useRef<HTMLButtonElement>(null);
  const emptyLine = useRef<HTMLParagraphElement>(null);
  const rowCloseFocus = useRef<{ sessionId: string; target: string | null } | null>(null);
  const columnToggleFocus = useRef<boolean | null>(null);
  const reorderFocus = useRef<{ node: HTMLElement; sessionId: string; to: number } | null>(null);
  const mounted = useMountedLiveViews();
  const names = useAgentText(activeSession);
  const title =
    activeSession === null
      ? "Agent workspace · Dispatch"
      : names.sessionText(activeSession, undefined);
  useDocumentTitle(title, shown);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );

  const visibleSheetTrigger = () => availableFocus(sheetTriggerRef?.current ?? null);

  // Finish named requests after DOM refs are set, before the shared fallback may use them.
  useLayoutEffect(() => {
    workspace.focusOnEntry();
    workspace.focusOnClose();

    const rowClose = rowCloseFocus.current;
    if (rowClose !== null) {
      if (!rowsShown) rowCloseFocus.current = null;
      // Removing the last row can commit before navigation clears the pane.
      else if (
        !opened.includes(rowClose.sessionId) &&
        (rowClose.target !== null || emptyInColumn)
      ) {
        rowCloseFocus.current = null;
        if (focusLostFrom()) {
          const target =
            rowClose.target === null ? emptyLine.current : (rowNodes.get(rowClose.target) ?? null);
          availableFocus(target)?.focus();
        }
      }
    }

    const toggle = columnToggleFocus.current;
    if (toggle !== null) {
      if (!shown || compact) columnToggleFocus.current = null;
      else if (toggle !== rowsShown) {
        columnToggleFocus.current = null;
        if (focusLostFrom()) availableFocus(columnToggle.current)?.focus();
      }
    }

    const move = reorderFocus.current;
    if (move !== null) {
      if (!rowsShown || !opened.includes(move.sessionId)) reorderFocus.current = null;
      else if (opened[move.to] === move.sessionId) {
        reorderFocus.current = null;
        if (focusLostFrom()) availableFocus(move.node)?.focus();
      }
    }
  });
  // The fallback moves the focus only for a loss this tab's reader or viewport caused, and runs the
  // pane area's narrowing hand-off with the same test (`focusOnNarrowing`): a sidebar shown in
  // another tab that takes the focused right pane away is no act of this tab's reader's.
  useWorkspaceFocusFallback(root, sheetTriggerRef, workspace, (lastPane, { surface, row }) => {
    const fromCompact = surface === "sheet" || surface === "header";
    const fromDesktopRow = !fromCompact && row !== null && sheetTriggerRef !== undefined;
    // CSS can hide the source before React has switched layouts and mounted a target.
    const compactCss = (fromCompact || fromDesktopRow) && isCompactWorkspaceViewport();
    const widening = fromCompact && !compactCss;
    const narrowing = fromDesktopRow && compactCss;
    const header = narrowing ? visibleSheetTrigger() : null;
    const layoutHandoff = (widening && compact) || (narrowing && header === null);
    const {
      paneClose,
      paneEntry,
      paneFollow,
      narrowing: paneNarrowing,
    } = workspace.pendingPaneFocus;
    if (
      rowCloseFocus.current !== null ||
      paneClose !== null ||
      paneEntry !== null ||
      paneFollow !== null ||
      paneNarrowing !== null ||
      layoutHandoff ||
      columnToggleFocus.current !== null ||
      reorderFocus.current !== null
    ) {
      return FOCUS_PENDING;
    }

    const visibleRow = (preferred: string | null): HTMLElement | null => {
      if (!rowsShown) return null;
      if (preferred !== null) {
        const same = availableFocus(rowNodes.get(preferred) ?? null);
        if (same !== null) return same;
      }
      for (const sessionId of opened) {
        if (sessionId === preferred) continue;
        const candidate = availableFocus(rowNodes.get(sessionId) ?? null);
        if (candidate !== null) return candidate;
      }
      return null;
    };
    if (widening) return visibleRow(row) ?? area.current;
    if (compact && sheetOpen) return visibleRow(row) ?? availableFocus(columnToggle.current);
    if (surface === "sheet") return null; // The sheet close or row navigation owns focus.
    if (narrowing) return header;
    const pane = lastPane === null ? null : paneElement(area.current, lastPane);
    return availableFocus(pane) ?? visibleRow(null) ?? area.current;
  });
  const close = (sessionId: string) => {
    // A pointer click need not focus the button. Check the whole row before it is removed.
    if (rowNodes.get(sessionId)?.contains(document.activeElement)) {
      const index = opened.indexOf(sessionId);
      rowCloseFocus.current = { sessionId, target: opened[index + 1] ?? opened[index - 1] ?? null };
    }
    workspace.close(sessionId);
  };
  const toggleColumn = (collapsed: boolean) => {
    if (document.activeElement === columnToggle.current) columnToggleFocus.current = rowsShown;
    onCollapsedChange(collapsed);
  };
  const reorder = (sessionId: string, to: number) => {
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && rowNodes.get(sessionId)?.contains(focused)) {
      reorderFocus.current = { node: focused, sessionId, to };
    }
    workspace.reorder(sessionId, to);
  };
  useKeymapScope(shown ? "agent-live" : null);
  useKeymap(
    "agent-live",
    shown && !compact
      ? [
          {
            effect: "moves the reader",
            id: "agent-close-pane",
            keys: "w",
            label: "Close active pane",
            run: () => {
              if (activeSession !== null) close(activeSession);
            },
            when: () => invalid === null && activeSession !== null,
          },
          {
            effect: "moves the reader",
            id: "agent-focus-left",
            keys: "h",
            label: `Focus ${PANE_LABELS.left.toLowerCase()}`,
            run: () => workspace.focusPane("left"),
            when: () => left !== null,
          },
          {
            effect: "moves the reader",
            id: "agent-focus-right",
            keys: "l",
            label: `Focus ${PANE_LABELS.right.toLowerCase()}`,
            run: () => workspace.focusPane("right"),
            when: () => right !== null,
          },
          {
            effect: "moves the reader",
            id: "agent-move-left",
            keys: "Shift+H",
            label: `Move active agent to the ${PANE_LABELS.left.toLowerCase()}`,
            run: () => {
              if (right !== null) workspace.openAt(right, otherPane("right"), true);
            },
            when: () => workspace.active === "right" && right !== null,
          },
          {
            effect: "moves the reader",
            id: "agent-move-right",
            keys: "Shift+L",
            label: `Move active agent to the ${PANE_LABELS.right.toLowerCase()}`,
            run: () => {
              if (left !== null) workspace.openAt(left, otherPane("left"), true);
            },
            when: () => workspace.active === "left" && right !== null,
          },
        ]
      : []
  );
  const onDragEnd = ({ active, over }: DragEndEvent) => {
    const sessionId = active.data.current?.sessionId;
    if (over === null || typeof sessionId !== "string") return;
    const pane = over.data.current?.pane;
    if (pane === "left" || pane === "right") workspace.openAt(sessionId, pane, true);
  };
  const widths = right === null || areaWidth === null ? undefined : paneWidths(areaWidth, share);
  const panesSpan = widths === undefined ? 0 : widths.left + widths.right;

  return (
    <DndContext collisionDetection={paneCollision} onDragEnd={onDragEnd} sensors={sensors}>
      {/* The capture handlers only arm the reader's press or key inside the workspace
          (`armOnPress`), which the focus fallback above reads as the reader's own act. */}
      <div
        className={shown ? "flex min-h-0 min-w-0 flex-1" : "contents"}
        {...ARM_ON_PRESS}
        ref={root}
        style={shown ? { gap: PANE_GAP } : undefined}
      >
        <div
          className={
            shown
              ? "relative grid min-h-0 min-w-0 flex-1 grid-cols-[minmax(0,1fr)] overflow-clip outline-none"
              : "contents"
          }
          data-testid={shown ? "agent-pane-area" : undefined}
          ref={area}
          style={
            widths === undefined
              ? undefined
              : { columnGap: PANE_GAP, gridTemplateColumns: `${widths.left}px ${widths.right}px` }
          }
          tabIndex={shown ? -1 : undefined}
        >
          {invalid === null ? (
            mounted.map((sessionId) => (
              <LivePane
                compact={compact}
                key={sessionId}
                onClose={close}
                sessionId={sessionId}
                workspace={workspace}
              />
            ))
          ) : (
            <LivePane
              compact={compact}
              key={`invalid:${invalid}`}
              onClose={close}
              sessionId={invalid}
              workspace={workspace}
            />
          )}
          {shown && empty && !rowsShown && invalid === null ? (
            <WorkspaceEmptyLine variant="pane" />
          ) : null}
          {widths === undefined ? null : (
            <div
              className="absolute inset-y-0 z-10 w-2 -translate-x-1/2"
              style={{ left: widths.left + PANE_GAP / 2 }}
            >
              <WorkspaceSeparator
                className="h-full w-full"
                controls="agent-pane-left"
                id="agent-pane-divider"
                label="Resize agent panes"
                min={MIN_PANE_WIDTH}
                max={panesSpan - MIN_PANE_WIDTH}
                onReset={() => workspace.resizePanes(panesSpan * DEFAULT_PANE_SHARE)}
                onResize={workspace.resizePanes}
                value={widths.left}
                valueText={`${Math.round((100 * widths.left) / panesSpan)}% ${PANE_LABELS.left.toLowerCase()}`}
              />
            </div>
          )}
          <EmptyRightDropZone workspace={workspace} />
        </div>
        <OpenAgentsColumn
          {...column}
          empty={emptyInColumn}
          emptyLine={emptyLine}
          getSheetTrigger={visibleSheetTrigger}
          onClose={close}
          onCollapsedChange={toggleColumn}
          onReorder={reorder}
          rowNodes={rowNodes}
          rowsShown={rowsShown}
          toggle={columnToggle}
          workspace={workspace}
        />
      </div>
    </DndContext>
  );
}
