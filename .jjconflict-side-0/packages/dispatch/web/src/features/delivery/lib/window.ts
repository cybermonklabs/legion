import type { DeliveryLiveWindow } from "../../../api/types";

export const WINDOW_PRESETS = ["7d", "14d", "28d", "84d"] as const;
export type WindowPreset = (typeof WINDOW_PRESETS)[number];

export const DEFAULT_WINDOW_PRESET: WindowPreset = "28d";

export const MAX_WINDOW_DAYS = 84;

export type WindowChoice =
  | { kind: "preset"; preset: WindowPreset }
  | { kind: "custom"; from: string; to: string };

const DAY_MS = 24 * 60 * 60 * 1000;

const PRESET_DAYS = { "7d": 7, "14d": 14, "28d": 28, "84d": 84 } as const satisfies Record<
  WindowPreset,
  number
>;

export const PRESET_LABELS: Record<WindowPreset, string> = {
  "7d": "Last 7 days",
  "14d": "Last 14 days",
  "28d": "Last 28 days",
  "84d": "Last 84 days",
};

export function isPreset(value: string | null): value is WindowPreset {
  return WINDOW_PRESETS.some((preset) => preset === value);
}

function isCustomWindow(from: string, to: string): boolean {
  const fromMs = Date.parse(from);
  const toMs = Date.parse(to);
  return (
    Number.isFinite(fromMs) &&
    Number.isFinite(toMs) &&
    toMs > fromMs &&
    toMs - fromMs <= MAX_WINDOW_DAYS * DAY_MS
  );
}

export function hasMalformedWindowParams(params: URLSearchParams): boolean {
  const from = params.get("from");
  const to = params.get("to");
  if (from !== null || to !== null) {
    return from === null || to === null || !isCustomWindow(from, to);
  }
  const preset = params.get("window");
  return preset !== null && !isPreset(preset);
}

export function readWindow(params: URLSearchParams): WindowChoice {
  const from = params.get("from");
  const to = params.get("to");
  if (from !== null && to !== null && isCustomWindow(from, to)) {
    return { kind: "custom", from, to };
  }
  const preset = params.get("window");
  return { kind: "preset", preset: isPreset(preset) ? preset : DEFAULT_WINDOW_PRESET };
}

export function readBrush(
  start: string | null,
  end: string | null
): { start: string; end: string } | null {
  if (start === null || end === null) return null;
  const startMs = Date.parse(start);
  const endMs = Date.parse(end);
  return Number.isFinite(startMs) && Number.isFinite(endMs) && endMs >= startMs
    ? { start, end }
    : null;
}

export function liveWindow(choice: WindowChoice): DeliveryLiveWindow {
  return choice.kind === "custom"
    ? { from: choice.from, to: choice.to }
    : { preset: PRESET_DAYS[choice.preset] };
}

export function customRange(
  fromDate: string,
  toDate: string
): { from: string; to: string } | { refused: string } {
  const fromMs = Date.parse(`${fromDate}T00:00:00Z`);
  const lastMs = Date.parse(`${toDate}T00:00:00Z`);
  if (Number.isNaN(fromMs) || Number.isNaN(lastMs)) {
    return { refused: "Choose both a start and an end date." };
  }
  if (lastMs < fromMs) return { refused: "The window's end must not come before its start." };
  const days = Math.round((lastMs - fromMs) / DAY_MS) + 1;
  if (days > MAX_WINDOW_DAYS) {
    return {
      refused: `The window can span at most ${MAX_WINDOW_DAYS} days; this range spans ${days}.`,
    };
  }
  return { from: new Date(fromMs).toISOString(), to: new Date(lastMs + DAY_MS).toISOString() };
}

export function utcDate(iso: string): string {
  return new Date(iso).toISOString().slice(0, 10);
}

export function lastUtcDate(toIso: string): string {
  return new Date(Date.parse(toIso) - DAY_MS).toISOString().slice(0, 10);
}
