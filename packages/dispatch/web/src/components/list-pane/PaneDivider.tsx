import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { MARGIN_WIDTH_STEP } from "../../features/margin/margin-width";
import { borderDefault, focusVisibleRing } from "../../theme/shell-classes";
import {
  clampListWidth,
  DEFAULT_LIST_WIDTH,
  LIST_MIN_WIDTH,
  PANE_MIN_WIDTH,
} from "./useInboxLayout";

export interface PaneDividerProps {
  onWidthChange: (width: number) => void;
  width: number;
}

export function PaneDivider({ onWidthChange, width }: PaneDividerProps): ReactNode {
  const line = useRef<HTMLHRElement>(null);
  const drag = useRef<{ pointerId: number; startWidth: number; startX: number } | undefined>(
    undefined
  );
  const [widest, setWidest] = useState<number | undefined>(undefined);
  useLayoutEffect(() => {
    const own = line.current;
    const grid = own?.parentElement;
    if (own === null || grid === null || grid === undefined) return;
    const measure = () => {
      if (grid.clientWidth <= 0) return;
      const style = getComputedStyle(own);
      const track =
        own.offsetWidth +
        Number.parseFloat(style.marginLeft) +
        Number.parseFloat(style.marginRight);
      setWidest(Math.max(LIST_MIN_WIDTH, Math.floor(grid.clientWidth - track - PANE_MIN_WIDTH)));
    };
    measure();
    const resize = (event: TouchEvent) => {
      if (drag.current !== undefined && event.cancelable) event.preventDefault();
    };
    own.addEventListener("touchmove", resize, { passive: false });
    const observer = new ResizeObserver(measure);
    observer.observe(grid);
    return () => {
      own.removeEventListener("touchmove", resize);
      observer.disconnect();
    };
  }, []);
  const drawn = clampListWidth(width, widest);
  const setWidth = (next: number) => onWidthChange(clampListWidth(next, widest));
  return (
    <hr
      aria-controls="inbox-pane"
      aria-label="Resize the list"
      aria-orientation="vertical"
      aria-valuemax={widest}
      aria-valuemin={LIST_MIN_WIDTH}
      aria-valuenow={drawn}
      aria-valuetext={`List ${drawn} px wide`}
      className={`col-start-2 row-start-3 mx-2 h-full w-0.5 shrink-0 cursor-col-resize border-0 border-l focus-visible:outline-none focus-visible:ring-2 xl:mx-3 ${borderDefault} ${focusVisibleRing}`}
      data-testid="inbox-pane-divider"
      onDoubleClick={() => setWidth(DEFAULT_LIST_WIDTH)}
      onKeyDown={(event) => {
        if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") {
          return;
        }
        event.preventDefault();
        setWidth(drawn + (event.key === "ArrowLeft" ? -MARGIN_WIDTH_STEP : MARGIN_WIDTH_STEP));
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
        drag.current = { pointerId: event.pointerId, startWidth: drawn, startX: event.clientX };
      }}
      onPointerMove={(event) => {
        const pointer = drag.current;
        if (pointer?.pointerId !== event.pointerId) {
          return;
        }
        setWidth(pointer.startWidth + event.clientX - pointer.startX);
      }}
      onPointerUp={(event) => {
        if (drag.current?.pointerId !== event.pointerId) {
          return;
        }
        drag.current = undefined;
        event.currentTarget.releasePointerCapture(event.pointerId);
      }}
      ref={line}
      tabIndex={0}
    />
  );
}
