import {
  type CollisionDetection,
  closestCorners,
  DndContext,
  type DragEndEvent,
  DragOverlay,
  MouseSensor,
  pointerWithin,
  TouchSensor,
  useDroppable,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import {
  type ComponentProps,
  lazy,
  type ReactNode,
  Suspense,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import {
  focusVisibleRing,
  railBg,
  railBorder,
  railText,
  secondaryButtonCompact,
  workspaceDropTarget,
} from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { type KeyBinding, useKeymap, useKeymapScope } from "../shell/keymap";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import {
  type AgentPane,
  type AgentWorkspace,
  PANE_ATTRIBUTE,
  SPLIT_UNAVAILABLE,
} from "./agent-workspace";
import { useMountedLiveViews } from "./live-views";
import { OpenAgentsColumn, WorkspaceEmptyLine } from "./OpenAgentsColumn";
import { WorkspaceSeparator } from "./WorkspaceSeparator";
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

function WorkspaceTitle({ sessionId }: { sessionId: string | null }): null {
  const names = useAgentText();
  useDocumentTitle(
    sessionId === null ? "Agent workspace · Dispatch" : names.sessionText(sessionId, undefined)
  );
  return null;
}

function PaneControls({
  pane,
  sessionId,
  workspace,
}: {
  pane: AgentPane;
  sessionId: string;
  workspace: AgentWorkspace;
}): ReactNode {
  const other = pane === "left" ? "right" : "left";
  const unavailable = !workspace.canSplit
    ? SPLIT_UNAVAILABLE
    : workspace.nextAgent === undefined
      ? "Open another agent first."
      : undefined;
  return (
    <div className="ml-auto flex shrink-0 items-center gap-1">
      {workspace.right === null ? (
        <button
          aria-description={unavailable}
          aria-label="Open next agent to the side"
          className={PANE_BUTTON}
          disabled={unavailable !== undefined}
          onClick={() => {
            if (workspace.nextAgent !== undefined) workspace.openAt(workspace.nextAgent, "right");
          }}
          title={unavailable}
          type="button"
        >
          <span aria-hidden="true">⊞</span>
        </button>
      ) : (
        <button
          aria-label={`Move to ${other} pane`}
          className={PANE_BUTTON}
          onClick={() => workspace.openAt(sessionId, other, true)}
          type="button"
        >
          <span aria-hidden="true">{other === "right" ? "→" : "←"}</span>
        </button>
      )}
      <button
        aria-label={`Close ${pane} pane`}
        className={PANE_BUTTON}
        onClick={() => workspace.close(sessionId)}
        type="button"
      >
        <span aria-hidden="true">×</span>
      </button>
    </div>
  );
}

function LivePane({
  compact,
  sessionId,
  workspace,
}: {
  compact: boolean;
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
      aria-label={pane === undefined ? undefined : pane === "left" ? "Left pane" : "Right pane"}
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
                <PaneControls pane={pane} sessionId={sessionId} workspace={workspace} />
              ) : undefined
            }
            sessionId={sessionId}
          />
        </Suspense>
      </ErrorBoundary>
    </section>
  );
}

function EmptyRightDropZone(): ReactNode {
  const { isOver, setNodeRef } = useDroppable({ id: EMPTY_RIGHT, data: { pane: "right" } });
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

type ColumnProps = Omit<ComponentProps<typeof OpenAgentsColumn>, "workspace">;

/** Every session keeps the same React parent and key when it changes panes. */
export function MountedLiveViews({
  workspace,
  ...column
}: ColumnProps & { workspace: AgentWorkspace }): ReactNode {
  const { area, activeSession, areaWidth, canSplit, invalid, opened, left, right, share, shown } =
    workspace;
  const { compact, sheetOpen } = column;
  const mounted = useMountedLiveViews();
  const [dragged, setDragged] = useState<string | null>(null);
  const [stepped, setStepped] = useState<string | null>(null);
  const [announcement, setAnnouncement] = useState("");
  const root = useRef<HTMLDivElement>(null);
  const restoreFocus = useRef<{ node: HTMLElement; sessionId: string; to: number } | null>(null);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );

  const rowOf = (sessionId: string) =>
    root.current?.querySelector<HTMLElement>(`[data-open-agent="${CSS.escape(sessionId)}"]`);
  const selectedRow = () => {
    const row = document.activeElement?.closest<HTMLElement>("[data-open-agent]");
    return (
      row?.dataset.openAgent ?? (stepped !== null && opened.includes(stepped) ? stepped : undefined)
    );
  };
  const step = (direction: number) => {
    const selected = selectedRow();
    const index =
      selected === undefined ? (direction > 0 ? -1 : opened.length) : opened.indexOf(selected);
    const target = opened[Math.max(0, Math.min(opened.length - 1, index + direction))];
    if (target === undefined) return;
    setStepped(target);
    rowOf(target)?.focus();
  };
  useLayoutEffect(() => {
    if (!shown) {
      setDragged(null);
      setStepped(null);
      setAnnouncement("");
    }
  }, [shown]);
  useLayoutEffect(workspace.focusOnEntry);
  useLayoutEffect(workspace.focusOnClose);
  useLayoutEffect(() => {
    const move = restoreFocus.current;
    if (move === null || opened[move.to] !== move.sessionId) return;
    restoreFocus.current = null;
    if (move.node.isConnected && document.activeElement === document.body) move.node.focus();
  }, [opened]);
  const reorder = (sessionId: string, to: number) => {
    if (to < 0 || to >= opened.length || to === opened.indexOf(sessionId)) return;
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && rowOf(sessionId)?.contains(focused))
      restoreFocus.current = { node: focused, sessionId, to };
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
    const pane = side ? (workspace.active === "left" ? "right" : "left") : workspace.active;
    workspace.openAt(session, pane, side);
    if (compact && sheetOpen) column.onSheetClose();
  };

  useKeymapScope(shown ? "agent-live" : null);
  const rowKeys: KeyBinding[] = [
    {
      effect: "moves the reader",
      id: "agent-next-row",
      keys: "j",
      label: "Next open agent",
      run: () => step(1),
      when: () => opened.length > 0,
      palette: false,
    },
    {
      effect: "moves the reader",
      id: "agent-previous-row",
      keys: "k",
      label: "Previous open agent",
      run: () => step(-1),
      when: () => opened.length > 0,
      palette: false,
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
      run: () => openSelected(false),
      when: () =>
        selectedRow() !== undefined &&
        !document.activeElement?.closest("a,button,[role=button],[role=separator]"),
      palette: false,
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
  useKeymap(
    "agent-live",
    shown && !compact
      ? [
          ...rowKeys,
          {
            effect: "moves the reader",
            id: "agent-open-side",
            keys: "s",
            label: "Open selected agent to the side",
            run: () => openSelected(true),
            when: () => {
              if (!canSplit || left === null) return false;
              const session = selectedRow();
              return session !== undefined && (right !== null || session !== activeSession);
            },
          },
          {
            effect: "moves the reader",
            id: "agent-close-pane",
            keys: "w",
            label: "Close active pane",
            run: () => {
              if (activeSession !== null) workspace.close(activeSession);
            },
            when: () => activeSession !== null,
          },
          {
            effect: "moves the reader",
            id: "agent-focus-left",
            keys: "h",
            label: "Focus left pane",
            run: () => workspace.focusPane("left"),
            when: () => left !== null,
          },
          {
            effect: "moves the reader",
            id: "agent-focus-right",
            keys: "l",
            label: "Focus right pane",
            run: () => workspace.focusPane("right"),
            when: () => right !== null,
          },
          {
            effect: "moves the reader",
            id: "agent-move-left",
            keys: "Shift+H",
            label: "Move active agent to the left pane",
            run: () => {
              if (right !== null) workspace.openAt(right, "left", true);
            },
            when: () => workspace.active === "right" && right !== null,
          },
          {
            effect: "moves the reader",
            id: "agent-move-right",
            keys: "Shift+L",
            label: "Move active agent to the right pane",
            run: () => {
              if (left !== null) workspace.openAt(left, "right", true);
            },
            when: () => workspace.active === "left" && right !== null,
          },
        ]
      : shown
        ? rowKeys
        : []
  );
  useKeymap(
    "dialog",
    shown && compact && sheetOpen
      ? rowKeys.map((key) => ({
          ...key,
          when: () =>
            document.activeElement?.closest('[data-testid="open-agents-sheet"]') != null &&
            key.when?.() !== false,
        }))
      : []
  );

  const onDragEnd = ({ active, over }: DragEndEvent) => {
    setDragged(null);
    const sessionId = active.data.current?.sessionId;
    if (over === null || typeof sessionId !== "string") return;
    const pane = over.data.current?.pane;
    if (pane === "left" || pane === "right") {
      workspace.openAt(sessionId, pane, true);
    } else {
      const target = over.data.current?.sessionId;
      if (typeof target === "string") reorder(sessionId, opened.indexOf(target));
    }
  };
  const widths = right === null || areaWidth === null ? undefined : paneWidths(areaWidth, share);
  const panesSpan = widths === undefined ? 0 : widths.left + widths.right;

  return (
    <DndContext
      collisionDetection={paneCollision}
      onDragCancel={() => setDragged(null)}
      onDragEnd={onDragEnd}
      onDragStart={({ active }) => {
        const sessionId = active.data.current?.sessionId;
        if (typeof sessionId === "string") setDragged(sessionId);
      }}
      sensors={sensors}
    >
      {shown ? <WorkspaceTitle sessionId={activeSession} /> : null}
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
                sessionId={sessionId}
                workspace={workspace}
              />
            ))
          ) : (
            <LivePane
              compact={compact}
              key={`invalid:${invalid}`}
              sessionId={invalid}
              workspace={workspace}
            />
          )}
          {shown && left === null && invalid === null ? <WorkspaceEmptyLine /> : null}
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
                valueText={`${Math.round((100 * widths.left) / panesSpan)}% left pane`}
              />
            </div>
          )}
          {dragged !== null && dragged !== left && left !== null && right === null && canSplit ? (
            <EmptyRightDropZone />
          ) : null}
        </div>
        <OpenAgentsColumn {...column} workspace={workspace} />
        <span aria-live="polite" className="sr-only">
          {announcement}
        </span>
      </div>
      {shown
        ? createPortal(
            <DragOverlay dropAnimation={null} zIndex={40}>
              {dragged === null ? null : (
                <div
                  className={`pointer-events-none max-w-60 rounded border p-2 text-sm shadow-lg ${railBorder} ${railBg} ${railText}`}
                >
                  <AgentName kind="static" sessionId={dragged} storedTitle={undefined} />
                </div>
              )}
            </DragOverlay>,
            document.body
          )
        : null}
    </DndContext>
  );
}
