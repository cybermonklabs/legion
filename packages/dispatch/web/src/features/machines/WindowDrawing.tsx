import { type ReactNode, useEffect, useMemo, useState } from "react";

import type { Agent } from "../../api/types";
import {
  inlineWarningText,
  surfaceMutedStrongBg,
  surfaceRecessedBg,
  textPrimaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { type AgentGroup, agentGroup } from "../agents/agent-groups";
import type { NeedsYouBySession } from "../agents/ask-tally";
import { AgentName, useAgentText } from "../refs/AgentName";
import type { MachinePane, MachineWindow } from "./machine-model";
import { parseTmuxLayout, type TmuxLayout, type TmuxLayoutPane } from "./tmux-layout";

const MIN_PANE_WIDTH_PX = 96;

const MIN_PANE_HEIGHT_PX = 42;

const CELL_ASPECT = 2;

const ASSUMED_WIDTH_PX = 1440;

type ListReason = "no-layout" | "panes-too-small" | "unreadable-layout";

const LIST_REASON_TEXT: Record<ListReason, string> = {
  "no-layout": "This window reported no layout, so its panes are listed by pane index instead.",
  "panes-too-small":
    "A pane of this window would be too small to read at this width, so its panes are listed in layout order instead.",
  "unreadable-layout":
    "This window's layout could not be read, so its panes are listed by pane index instead.",
};

const UNNAMED_PANES_TEXT =
  "This window holds a pane the layout it was drawn from does not name, so the session in that pane is named here rather than above. Each session reports the layout it last read, and a pane split off after that reading is in no cell of it.";

type WindowShape =
  | { readonly layout: TmuxLayout; readonly reason: undefined }
  | { readonly layout: TmuxLayout | undefined; readonly reason: ListReason };

function windowShape(
  reported: string | undefined,
  layout: TmuxLayout | undefined,
  width: number
): WindowShape {
  if (reported === undefined) return { layout: undefined, reason: "no-layout" };
  if (layout === undefined) return { layout: undefined, reason: "unreadable-layout" };
  if (panesTooSmall(layout, width)) return { layout, reason: "panes-too-small" };
  return { layout, reason: undefined };
}

const STATE_LABEL: Record<AgentGroup, string> = {
  active: "Active",
  idle: "Idle",
  "needs-you": "Needs you",
  quiet: "Quiet",
};

function useMeasuredWidth(node: HTMLElement | null): number | undefined {
  const [width, setWidth] = useState<number | undefined>(undefined);
  useEffect(() => {
    if (node === null) {
      return;
    }
    const measure = (): void => {
      const measured = node.getBoundingClientRect().width;
      setWidth(measured > 0 ? measured : undefined);
    };
    measure();
    if (typeof ResizeObserver === "undefined") {
      return;
    }
    const observer = new ResizeObserver(measure);
    observer.observe(node);
    return () => {
      observer.disconnect();
    };
  }, [node]);
  return width;
}

function drawingHeight(layout: TmuxLayout, width: number): number {
  return (width * CELL_ASPECT * layout.root.height) / layout.root.width;
}

function panesTooSmall(layout: TmuxLayout, width: number): boolean {
  const height = drawingHeight(layout, width);
  return layout.panes.some(
    (pane) =>
      (pane.width / layout.root.width) * width < MIN_PANE_WIDTH_PX ||
      (pane.height / layout.root.height) * height < MIN_PANE_HEIGHT_PX
  );
}

interface DrawnPane {
  readonly cell: TmuxLayoutPane;
  readonly pane: MachinePane | undefined;
  readonly paneIndex: number;
}

function drawnPanes(layout: TmuxLayout, panes: ReadonlyMap<string, MachinePane>): DrawnPane[] {
  let shift = 0;
  for (const [position, cell] of layout.panes.entries()) {
    const known = panes.get(cell.paneId);
    if (known !== undefined) {
      shift = known.paneIndex - position;
      break;
    }
  }
  return layout.panes.map((cell, position) => {
    const pane = panes.get(cell.paneId);
    return { cell, pane, paneIndex: pane?.paneIndex ?? position + shift };
  });
}

function panesOutsideLayout(layout: TmuxLayout, panes: readonly MachinePane[]): MachinePane[] {
  const named = new Set(layout.panes.map((cell) => cell.paneId));
  return panes.filter((pane) => !named.has(pane.paneId));
}

export interface PaneCounts {
  readonly asksForYou: NeedsYouBySession;
  readonly unreadReplies: ReadonlyMap<string, number>;
}

export function paneGroup(session: Agent, counts: PaneCounts, now: number): AgentGroup {
  const sessionId = session.session_id;
  return agentGroup(
    session,
    counts.asksForYou.get(sessionId) ?? 0,
    counts.unreadReplies.get(sessionId) ?? 0,
    now
  );
}

function PaneBody({
  compact,
  counts,
  now,
  pane,
  paneIndex,
}: {
  compact: boolean;
  counts: PaneCounts;
  now: number;
  pane: MachinePane | undefined;
  paneIndex: number;
}): ReactNode {
  const agentText = useAgentText(pane?.otherSessions);
  if (pane === undefined) {
    return (
      <>
        <span className="font-medium">Pane {paneIndex}</span>
        <span>No agent</span>
      </>
    );
  }
  const group = paneGroup(pane.session, counts, now);
  return (
    <>
      <AgentName sessionId={pane.session.session_id} storedTitle={pane.session.title} />
      <span data-state={group} data-testid="window-pane-state">
        {STATE_LABEL[group]}
      </span>
      {pane.zoomed ? <span data-testid="window-pane-zoomed">Zoomed</span> : null}
      {pane.otherSessions.length === 0 ? null : (
        <span
          data-testid="window-pane-others"
          title={`Other sessions naming this pane: ${pane.otherSessions
            .map((other) => agentText.sessionText(other.session_id, other.title))
            .join(", ")}`}
        >
          {pane.otherSessions.length === 1
            ? "1 other session names this pane"
            : `${pane.otherSessions.length} other sessions name this pane`}
          {pane.otherSessions.map((other) => (
            <span
              data-agent={other.session_id}
              data-testid="window-pane-other"
              key={other.session_id}
            />
          ))}
        </span>
      )}
      {compact ? <span>Pane {paneIndex}</span> : null}
    </>
  );
}

export interface WindowDrawingProps {
  readonly counts: PaneCounts;
  readonly now: number;
  readonly width?: number;
  readonly window: MachineWindow;
}

export function WindowDrawing({
  counts,
  now,
  width,
  window: shown,
}: WindowDrawingProps): ReactNode {
  const [box, setBox] = useState<HTMLElement | null>(null);
  const measured = useMeasuredWidth(box);
  const drawnWidth = width ?? measured ?? ASSUMED_WIDTH_PX;

  const layout = useMemo(() => {
    const parsed = shown.layout === undefined ? undefined : parseTmuxLayout(shown.layout);
    return parsed !== undefined && parsed.root.width > 0 && parsed.root.height > 0
      ? parsed
      : undefined;
  }, [shown.layout]);
  const panes = useMemo(
    () => new Map(shown.panes.map((pane) => [pane.paneId, pane])),
    [shown.panes]
  );
  const shape = windowShape(shown.layout, layout, drawnWidth);
  const outside = layout === undefined ? [] : panesOutsideLayout(layout, shown.panes);

  return (
    <section
      aria-label={`Window ${shown.windowIndex}: ${shown.windowName}`}
      data-drawn={shape.reason === undefined ? "layout" : "list"}
      data-testid="window-drawing"
      data-window={shown.windowId}
      data-window-index={shown.windowIndex}
      data-window-name={shown.windowName}
      ref={setBox}
    >
      {shape.reason !== undefined ? (
        <PaneList
          counts={counts}
          layout={shape.layout}
          now={now}
          panes={panes}
          reason={shape.reason}
          window={shown}
        />
      ) : (
        <PaneBoxes
          counts={counts}
          height={drawingHeight(shape.layout, drawnWidth)}
          layout={shape.layout}
          now={now}
          panes={panes}
        />
      )}
      {outside.length === 0 ? null : <UnnamedPanes counts={counts} now={now} panes={outside} />}
    </section>
  );
}

function PaneBoxes({
  counts,
  height,
  layout,
  now,
  panes,
}: {
  counts: PaneCounts;
  height: number;
  layout: TmuxLayout;
  now: number;
  panes: ReadonlyMap<string, MachinePane>;
}): ReactNode {
  const rows = drawnPanes(layout, panes);
  return (
    <ol
      className={`relative w-full overflow-hidden rounded-lg ${surfaceMutedStrongBg}`}
      data-columns={layout.root.width}
      data-rows={layout.root.height}
      data-testid="window-layout"
      style={{ height: `${height}px` }}
    >
      {rows.map(({ cell, pane, paneIndex }) => (
        <li
          className="absolute overflow-hidden"
          data-agent={pane?.session.session_id}
          data-pane={cell.paneId}
          data-pane-index={paneIndex}
          data-testid="window-pane"
          data-zoomed={pane?.zoomed === true ? "true" : "false"}
          key={cell.paneId}
          style={{
            height: `${(cell.height / layout.root.height) * 100}%`,
            left: `${(cell.x / layout.root.width) * 100}%`,
            top: `${(cell.y / layout.root.height) * 100}%`,
            width: `${(cell.width / layout.root.width) * 100}%`,
          }}
        >
          <div
            className={`flex h-full flex-col gap-1 overflow-hidden p-2 text-xs ${
              pane === undefined
                ? `${surfaceRecessedBg} ${textMutedOnSurface}`
                : `${surfaceMutedBg} ${textPrimaryOnSurfaceMuted}`
            }`}
          >
            <PaneBody compact={false} counts={counts} now={now} pane={pane} paneIndex={paneIndex} />
          </div>
        </li>
      ))}
    </ol>
  );
}

function PaneRow({
  counts,
  now,
  pane,
  paneId,
  paneIndex,
  testId,
}: {
  counts: PaneCounts;
  now: number;
  pane: MachinePane | undefined;
  paneId: string;
  paneIndex: number;
  testId: string;
}): ReactNode {
  return (
    <li
      className={`flex flex-wrap items-center gap-2 rounded-lg p-2 text-xs ${
        pane === undefined
          ? `${surfaceRecessedBg} ${textMutedOnSurface}`
          : `${surfaceMutedBg} ${textMutedOnSurfaceMuted}`
      }`}
      data-agent={pane?.session.session_id}
      data-pane={paneId}
      data-pane-index={paneIndex}
      data-testid={testId}
    >
      <PaneBody compact={true} counts={counts} now={now} pane={pane} paneIndex={paneIndex} />
    </li>
  );
}

function PaneList({
  counts,
  layout,
  now,
  panes,
  reason,
  window: shown,
}: {
  counts: PaneCounts;
  layout: TmuxLayout | undefined;
  now: number;
  panes: ReadonlyMap<string, MachinePane>;
  reason: ListReason;
  window: MachineWindow;
}): ReactNode {
  const rows =
    layout === undefined
      ? shown.panes.map((pane) => ({ pane, paneId: pane.paneId, paneIndex: pane.paneIndex }))
      : drawnPanes(layout, panes).map((row) => ({ ...row, paneId: row.cell.paneId }));
  return (
    <div data-reason={reason} data-testid="window-pane-list">
      <p className={`mb-2 text-xs ${inlineWarningText}`} data-testid="window-pane-list-reason">
        {LIST_REASON_TEXT[reason]}
      </p>
      <ol className="flex flex-col gap-1">
        {rows.map((row) => (
          <PaneRow
            counts={counts}
            key={row.paneId}
            now={now}
            pane={row.pane}
            paneId={row.paneId}
            paneIndex={row.paneIndex}
            testId="window-pane-row"
          />
        ))}
      </ol>
    </div>
  );
}

function UnnamedPanes({
  counts,
  now,
  panes,
}: {
  counts: PaneCounts;
  now: number;
  panes: readonly MachinePane[];
}): ReactNode {
  return (
    <div className="mt-2" data-testid="window-unnamed-panes">
      <p className={`mb-2 text-xs ${inlineWarningText}`} data-testid="window-unnamed-panes-reason">
        {UNNAMED_PANES_TEXT}
      </p>
      <ol className="flex flex-col gap-1">
        {panes.map((pane) => (
          <PaneRow
            counts={counts}
            key={pane.paneId}
            now={now}
            pane={pane}
            paneId={pane.paneId}
            paneIndex={pane.paneIndex}
            testId="window-unnamed-pane-row"
          />
        ))}
      </ol>
    </div>
  );
}
