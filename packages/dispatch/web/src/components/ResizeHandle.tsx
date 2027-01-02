import { type CSSProperties, type ReactNode, type Ref, useRef } from "react";

import { borderDefault, focusVisibleRing } from "../theme/shell-classes";

const ARROW_STEP = 24;

interface Resized {
  readonly reversed?: boolean;
  readonly value: number;
}

export function widthAfterArrow(key: string, { reversed = false, value }: Resized): number {
  return value + ((key === "ArrowLeft") === reversed ? ARROW_STEP : -ARROW_STEP);
}

export interface ResizeHandleProps extends Resized {
  readonly className: string;
  readonly controls: string;
  readonly label: string;
  readonly max: number | undefined;
  readonly min: number;
  readonly onReset: () => void;
  readonly onResize: (width: number) => void;
  readonly valueText?: string;
}

export function ResizeHandle({
  arrowKeys = true,
  className,
  controls,
  focusOnPress = false,
  label,
  max,
  min,
  onReset,
  onResize,
  ref,
  reversed = false,
  style,
  testId,
  value,
  valueText,
}: ResizeHandleProps & {
  readonly arrowKeys?: boolean;
  readonly focusOnPress?: boolean;
  readonly ref?: Ref<HTMLHRElement>;
  readonly style?: CSSProperties;
  readonly testId?: string;
}): ReactNode {
  const drag = useRef<{ pointer: number; value: number; x: number } | null>(null);
  return (
    <hr
      aria-controls={controls}
      aria-label={label}
      aria-orientation="vertical"
      aria-valuemax={max}
      aria-valuemin={min}
      aria-valuenow={value}
      aria-valuetext={valueText}
      className={`touch-pan-y cursor-col-resize border-0 border-l focus-visible:outline-none focus-visible:ring-2 ${borderDefault} ${focusVisibleRing} ${className}`}
      data-testid={testId}
      onDoubleClick={onReset}
      onKeyDown={(event) => {
        if (!arrowKeys || (event.key !== "ArrowLeft" && event.key !== "ArrowRight")) return;
        event.preventDefault();
        onResize(widthAfterArrow(event.key, { reversed, value }));
      }}
      onLostPointerCapture={(event) => {
        if (drag.current?.pointer === event.pointerId) drag.current = null;
      }}
      onPointerCancel={(event) => {
        if (drag.current?.pointer === event.pointerId) onResize(drag.current.value);
      }}
      onPointerDown={(event) => {
        if (event.button !== 0 || drag.current !== null) return;
        event.preventDefault();
        if (focusOnPress) event.currentTarget.focus({ preventScroll: true });
        event.currentTarget.setPointerCapture(event.pointerId);
        drag.current = { pointer: event.pointerId, value, x: event.clientX };
      }}
      onPointerMove={(event) => {
        const start = drag.current;
        if (start?.pointer !== event.pointerId) return;
        onResize(start.value + (reversed ? start.x - event.clientX : event.clientX - start.x));
      }}
      ref={ref}
      style={style}
      tabIndex={0}
    />
  );
}
