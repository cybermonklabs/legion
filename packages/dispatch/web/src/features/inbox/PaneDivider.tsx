import { type ReactNode, type RefObject, useRef } from "react";

import { borderDefault, focusVisibleRing } from "../../theme/shell-classes";
import { useUserPreference } from "../shell/userPreference";

export const DEFAULT_PANE_WIDTH = 0.6;

const MIN_PANE_WIDTH = 0.3;
const MAX_PANE_WIDTH = 0.8;

const PANE_WIDTH_STEP = 0.02;

export function clampPaneWidth(width: number): number {
  if (!Number.isFinite(width)) return DEFAULT_PANE_WIDTH;
  return Math.min(Math.max(width, MIN_PANE_WIDTH), MAX_PANE_WIDTH);
}

export function usePaneWidth(): [number, (next: number) => void] {
  return useUserPreference<number>(
    "inbox.pane-width",
    (stored) => (stored === null ? DEFAULT_PANE_WIDTH : clampPaneWidth(Number.parseFloat(stored))),
    (value) => String(value)
  );
}

export interface PaneDividerProps {
  columns: RefObject<HTMLElement | null>;
  onWidthChange: (width: number) => void;
  width: number;
}

export function PaneDivider({ columns, onWidthChange, width }: PaneDividerProps): ReactNode {
  const drag = useRef<{ pointerId: number; startWidth: number; startX: number } | undefined>(
    undefined
  );
  const setWidth = (next: number) => onWidthChange(clampPaneWidth(next));
  return (
    <hr
      aria-controls="inbox-pane"
      aria-label="Resize reading pane"
      aria-orientation="vertical"
      aria-valuemax={Math.round(MAX_PANE_WIDTH * 100)}
      aria-valuemin={Math.round(MIN_PANE_WIDTH * 100)}
      aria-valuenow={Math.round(width * 100)}
      className={`mx-3 h-full w-0.5 shrink-0 cursor-col-resize border-0 border-l focus-visible:outline-none focus-visible:ring-2 ${borderDefault} ${focusVisibleRing}`}
      data-testid="inbox-pane-divider"
      onDoubleClick={() => setWidth(DEFAULT_PANE_WIDTH)}
      onKeyDown={(event) => {
        if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") {
          return;
        }
        event.preventDefault();
        setWidth(width + (event.key === "ArrowLeft" ? PANE_WIDTH_STEP : -PANE_WIDTH_STEP));
      }}
      onPointerCancel={(event) => {
        if (drag.current?.pointerId === event.pointerId) {
          drag.current = undefined;
        }
      }}
      onPointerDown={(event) => {
        if (event.button !== 0) {
          return;
        }
        event.preventDefault();
        event.currentTarget.setPointerCapture(event.pointerId);
        drag.current = { pointerId: event.pointerId, startWidth: width, startX: event.clientX };
      }}
      onPointerMove={(event) => {
        const pointer = drag.current;
        const row = columns.current;
        if (pointer?.pointerId !== event.pointerId || row === null) {
          return;
        }
        const span = row.clientWidth;
        if (span <= 0) {
          return;
        }
        setWidth(pointer.startWidth + (pointer.startX - event.clientX) / span);
      }}
      onPointerUp={(event) => {
        if (drag.current?.pointerId !== event.pointerId) {
          return;
        }
        drag.current = undefined;
        event.currentTarget.releasePointerCapture(event.pointerId);
      }}
      tabIndex={0}
    />
  );
}
