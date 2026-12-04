import {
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

import { focusLost } from "../../components/focus-place";
import {
  focusVisibleRing,
  secondaryButtonCompact,
  workspaceDropTarget,
} from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { type AgentPane, type AgentWorkspace, otherPane, PANE_LABELS } from "./agent-workspace";
import { useMountedLiveViews } from "./live-views";
import { OpenAgentsColumn, WorkspaceEmptyLine } from "./OpenAgentsColumn";
import { WorkspaceSeparator } from "./WorkspaceSeparator";
import {
  PANE_ATTRIBUTE,
  paneElement,
  useWorkspaceFocusFallback,
  workspaceFocusVisible,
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

const paneCollision: CollisionDetection = (args) => {
  const hits = pointerWithin(args);
  // In one-pane mode the vacant right-hand target overlays part of the left pane.
  const right = hits.find((hit) => hit.id === EMPTY_RIGHT);
  if (right !== undefined) return [right];
  if (hits.length) return hits;
  return args.pointerCoordinates === null ? closestCorners(args) : [];
};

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
  const { isOver, setNodeRef } = useDroppable({
    disabled: !visible || compact,
    id: `agent-pane:${sessionId}`,
    data: { pane },
  });
  return (
    <section
      aria-hidden={visible ? undefined : true}
      aria-label={pane === undefined ? undefined : PANE_LABELS[pane]}
      className={
        visible
          ? `flex min-h-0 min-w-0 flex-col rounded focus-visible:outline-none focus-visible:ring-2 ${focusVisibleRing} ${isOver ? `ring-2 ${workspaceDropTarget.ring}` : ""}`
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
      style={visible ? { gridColumn: pane === "left" ? 1 : 2, gridRow: 1 } : undefined}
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
  );
}

function EmptyRightDropZone({ workspace }: { workspace: AgentWorkspace }): ReactNode {
  const { active } = useDndContext();
  const sessionId = active?.data.current?.sessionId;
  const visible =
    workspace.shown &&
    typeof sessionId === "string" &&
    workspace.right === null &&
    workspace.besideUnavailable(sessionId) === undefined;
  const { isOver, setNodeRef } = useDroppable({
    disabled: !visible,
    id: EMPTY_RIGHT,
    data: { pane: "right" },
  });
  if (!visible) return null;
  return (
    <div
      aria-hidden="true"
      className={`pointer-events-none absolute inset-y-0 right-0 z-10 flex w-1/2 items-center justify-center rounded-lg border-2 border-dashed ${workspaceDropTarget.border} ${isOver ? workspaceDropTarget.over : workspaceDropTarget.resting}`}
      data-testid="agent-right-drop-zone"
      ref={setNodeRef}
    >
      Drop to open in the right pane
    </div>
  );
}

type ColumnProps = Pick<
  ComponentProps<typeof OpenAgentsColumn>,
  "compact" | "onCollapsedChange" | "onSheetClose" | "onWidthChange" | "width"
>;

/** Every session keeps the same React parent and key when it changes panes. */
export function MountedLiveViews({
  collapsed,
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
  const emptyLine = useRef<HTMLParagraphElement>(null);
  const rowCloseFocus = useRef<{ sessionId: string; target: string | undefined } | null>(null);
  const mounted = useMountedLiveViews();
  const names = useAgentText();
  const title =
    activeSession === null
      ? "Agent workspace · Dispatch"
      : names.sessionText(activeSession, undefined);
  useDocumentTitle(title, shown);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );

  useLayoutEffect(workspace.focusOnEntry);
  useLayoutEffect(workspace.focusOnClose);
  useLayoutEffect(() => {
    const request = rowCloseFocus.current;
    if (request === null) return;
    if (!rowsShown) {
      rowCloseFocus.current = null;
      return;
    }
    // Removing the last row can commit before navigation clears the pane.
    if (opened.includes(request.sessionId) || (request.target === undefined && !emptyInColumn))
      return;
    rowCloseFocus.current = null;
    if (!focusLost()) return;
    const target = request.target === undefined ? emptyLine.current : rowNodes.get(request.target);
    target?.focus();
  }, [emptyInColumn, opened, rowNodes, rowsShown]);
  useLayoutEffect(workspace.focusOnNarrowing);
  useWorkspaceFocusFallback(root, shown, (lastPane, fromRow) => {
    if (compact && sheetOpen) return null;
    if (rowCloseFocus.current !== null || workspace.awaitingPaneFocus()) return undefined;
    // CSS can hide the row before React mounts the compact header in the shell.
    if (
      fromRow &&
      sheetTriggerRef !== undefined &&
      window.matchMedia(COMPACT_VIEWPORT_QUERY).matches
    ) {
      return sheetTriggerRef.current ?? undefined;
    }
    const pane = lastPane === null ? null : paneElement(area.current, lastPane);
    if (pane !== null && workspaceFocusVisible(pane)) return pane;
    if (rowsShown) {
      for (const sessionId of opened) {
        const row = rowNodes.get(sessionId);
        if (row !== undefined && workspaceFocusVisible(row)) return row;
      }
    }
    return area.current;
  });
  const close = (sessionId: string) => {
    // A pointer click need not focus the button. Check the whole row before it is removed.
    if (rowNodes.get(sessionId)?.contains(document.activeElement)) {
      const index = opened.indexOf(sessionId);
      rowCloseFocus.current = { sessionId, target: opened[index + 1] ?? opened[index - 1] };
    }
    workspace.close(sessionId);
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
      <div
        className={shown ? "flex min-h-0 min-w-0 flex-1" : "contents"}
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
          onClose={close}
          rowNodes={rowNodes}
          rowsShown={rowsShown}
          workspace={workspace}
        />
      </div>
    </DndContext>
  );
}
