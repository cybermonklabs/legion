import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { ResizeHandle } from "../ResizeHandle";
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
    const observer = new ResizeObserver(measure);
    observer.observe(grid);
    return () => observer.disconnect();
  }, []);
  const drawn = clampListWidth(width, widest);
  const setWidth = (next: number) => onWidthChange(clampListWidth(next, widest));
  return (
    <ResizeHandle
      className="col-start-2 row-start-3 mx-2 h-full w-0.5 shrink-0 xl:mx-3"
      controls="inbox-pane"
      label="Resize the list"
      max={widest}
      min={LIST_MIN_WIDTH}
      onReset={() => setWidth(DEFAULT_LIST_WIDTH)}
      onResize={setWidth}
      ref={line}
      testId="inbox-pane-divider"
      value={drawn}
      valueText={`List ${drawn} px wide`}
    />
  );
}
