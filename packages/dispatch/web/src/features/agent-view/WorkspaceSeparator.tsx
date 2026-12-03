import { type ReactNode, useRef } from "react";

import { borderDefault, focusVisibleRing } from "../../theme/shell-classes";
import { useKeymap } from "../shell/keymap";
import { WORKSPACE_WIDTH_STEP } from "./workspace-width";

export function WorkspaceSeparator({
  className,
  controls,
  id,
  label,
  onResize,
  onReset,
  reversed = false,
  value,
  min,
  max,
  valueText,
}: {
  className: string;
  controls: string;
  id: string;
  label: string;
  onResize: (width: number) => void;
  onReset: () => void;
  reversed?: boolean;
  value: number;
  min: number;
  max: number;
  valueText?: string;
}): ReactNode {
  const ref = useRef<HTMLHRElement>(null);
  const drag = useRef<{ pointer: number; value: number; x: number } | null>(null);
  const direction = reversed ? -1 : 1;
  useKeymap("agent-live", [
    {
      effect: "moves nothing",
      id,
      keys: ["ArrowLeft", "ArrowRight"],
      label,
      run: (event) =>
        onResize(
          value +
            direction * (event.key === "ArrowLeft" ? -WORKSPACE_WIDTH_STEP : WORKSPACE_WIDTH_STEP)
        ),
      when: () => document.activeElement === ref.current,
    },
  ]);
  return (
    <hr
      aria-controls={controls}
      aria-label={label}
      aria-orientation="vertical"
      aria-valuemax={Math.ceil(max)}
      aria-valuemin={Math.floor(min)}
      aria-valuenow={Math.round(value)}
      aria-valuetext={valueText}
      className={`m-0 touch-none cursor-col-resize border-0 border-l focus-visible:outline-none focus-visible:ring-2 ${borderDefault} ${focusVisibleRing} ${className}`}
      data-testid={id}
      onDoubleClick={onReset}
      onLostPointerCapture={() => {
        drag.current = null;
      }}
      onPointerDown={(event) => {
        if (event.button !== 0 || drag.current !== null) return;
        event.preventDefault();
        event.currentTarget.focus({ preventScroll: true });
        event.currentTarget.setPointerCapture(event.pointerId);
        drag.current = { pointer: event.pointerId, value, x: event.clientX };
      }}
      onPointerMove={(event) => {
        const start = drag.current;
        if (start?.pointer === event.pointerId)
          onResize(start.value + direction * (event.clientX - start.x));
      }}
      ref={ref}
      tabIndex={0}
    />
  );
}
