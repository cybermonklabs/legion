// The time range the Delivery timeline shows and the steps its zoom and move buttons make. Pure:
// no React, no ECharts. `shownRange` reads the one answer of ECharts' own `getOption()` the
// timeline has; `stepRange` and `zoomHolds` are what a press of each button does and whether it has
// anything to do.

/** A range of time in epoch milliseconds, `start` no later than `end`. */
export interface TimeRange {
  start: number;
  end: number;
}

/** What a button of the timeline's bar does: Zoom in and Zoom out change the span about its
 *  midpoint, and Earlier and Later move the range along the time axis with its span kept. */
export type ZoomStep = "in" | "out" | "earlier" | "later";

/** The first entry of the option's `dataZoom` list, or undefined where the option is not an
 *  object (ECharts answers `undefined` from `getOption()` until its first `setOption`) or holds no
 *  such entry. */
function firstDataZoom(option: unknown): Record<string, unknown> | undefined {
  if (option === null || typeof option !== "object" || !("dataZoom" in option)) return undefined;
  const list: unknown = option.dataZoom;
  const first: unknown = Array.isArray(list) ? list[0] : undefined;
  return first !== null && typeof first === "object"
    ? (first as Record<string, unknown>)
    : undefined;
}

/** The range the chart shows, from the `unknown` ECharts 6.1.0's `instance.getOption()` answers.
 *  `bounds` where there is no first `dataZoom` entry (the answer is `undefined` before the first
 *  paint, or `null`); the entry's `startValue` and `endValue` where both are finite numbers, the
 *  exact times a window was set to; and else its `start` and `end` percentages, each read over
 *  `bounds` (an absent one is the whole range's own end). */
export function shownRange(option: unknown, bounds: TimeRange): TimeRange {
  const zoom = firstDataZoom(option);
  if (zoom === undefined) return bounds;
  const { startValue, endValue, start, end } = zoom;
  if (
    typeof startValue === "number" &&
    typeof endValue === "number" &&
    Number.isFinite(startValue) &&
    Number.isFinite(endValue)
  ) {
    return { start: startValue, end: endValue };
  }
  const percent = (value: unknown, otherwise: number): number =>
    typeof value === "number" && Number.isFinite(value) ? value : otherwise;
  const span = bounds.end - bounds.start;
  return {
    start: bounds.start + (span * percent(start, 0)) / 100,
    end: bounds.start + (span * percent(end, 100)) / 100,
  };
}

/** `start` and `end` as a range of whole milliseconds that stands inside `bounds` with its span
 *  kept, shifted in from whichever end it passes; a span that does not fit is `bounds` itself. */
function within(start: number, end: number, bounds: TimeRange): TimeRange {
  const span = end - start;
  if (span >= bounds.end - bounds.start) return { start: bounds.start, end: bounds.end };
  const placed = Math.min(Math.max(start, bounds.start), bounds.end - span);
  return { start: placed, end: placed + span };
}

/** The range a press of `step` shows next, from the range `shown` inside `bounds`, in whole
 *  milliseconds; `shown` itself, rounded, where the press has nothing to do.
 *
 *  Zoom in halves the span about its midpoint, down to no span at all (the slider's handles can
 *  meet): from `[s, e]` the new span is `floor((e - s) / 2)` and the new start `s + floor(((e - s)
 *  - span) / 2)`, so a day gives its middle twelve hours and `[t, t + 1 ms]` gives `[t, t]`. Zoom
 *  out doubles the span about its midpoint, and widens a span under 1 ms to 2 ms about it, shifted
 *  inside `bounds` and clamped to them. Earlier and Later shift both ends by half the span, by 1 ms
 *  where half the span is under 1 ms, and stop at `bounds` with the span kept. */
export function stepRange(shown: TimeRange, bounds: TimeRange, step: ZoomStep): TimeRange {
  const start = Math.round(shown.start);
  const end = Math.round(shown.end);
  const span = end - start;
  switch (step) {
    case "in": {
      const narrowed = Math.floor(span / 2);
      const from = start + Math.floor((span - narrowed) / 2);
      return { start: from, end: from + narrowed };
    }
    case "out": {
      const widened = span < 1 ? 2 : span * 2;
      const from = start - Math.floor((widened - span) / 2);
      return within(from, from + widened, bounds);
    }
    case "earlier":
    case "later": {
      const shift = Math.max(1, Math.round(span / 2)) * (step === "earlier" ? -1 : 1);
      return within(start + shift, end + shift, bounds);
    }
  }
}

/** Whether each button has nothing to do from the range `shown` inside `bounds`: a press whose
 *  `stepRange` is the range already shown is held. */
export function zoomHolds(shown: TimeRange, bounds: TimeRange): Record<ZoomStep, boolean> {
  const start = Math.round(shown.start);
  const end = Math.round(shown.end);
  const held = (step: ZoomStep): boolean => {
    const next = stepRange(shown, bounds, step);
    return next.start === start && next.end === end;
  };
  return { in: held("in"), out: held("out"), earlier: held("earlier"), later: held("later") };
}
