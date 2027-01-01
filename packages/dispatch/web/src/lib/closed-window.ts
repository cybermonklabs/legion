const DAY_MS = 86_400_000;

export interface ClosedWindow {
  readonly from: number | null;
  readonly to: number | null;
}

export function holdsNoMoment(window: ClosedWindow | undefined): boolean {
  return (
    window !== undefined && window.from !== null && window.to !== null && window.from >= window.to
  );
}

const DATE = /^\d{4}-\d{2}-\d{2}$/;
const UTC_TIME = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/;

const dayOf = (at: number): string => new Date(at).toISOString().slice(0, 10);

function readDay(text: string): number | undefined {
  const at = Date.parse(`${text}T00:00:00Z`);
  return !Number.isNaN(at) && dayOf(at) === text ? at : undefined;
}

function readEnd(text: string): number | null | undefined {
  if (text === "") return null;
  if (DATE.test(text)) return readDay(text);
  if (!UTC_TIME.test(text)) return undefined;
  const at = Date.parse(text);
  return Number.isNaN(at) ? undefined : at;
}

const FIRST_TIME_THE_LIST_ROUTE_READS = Date.parse("0000-01-01T00:00:00Z");

export function readWindow(value: string | undefined, nowMs: number): ClosedWindow | undefined {
  if (value === undefined) return undefined;
  const days = /^(\d+)d$/.exec(value);
  if (days !== null) {
    const count = Number(days[1]);
    const from = nowMs - count * DAY_MS;
    return count > 0 && from >= FIRST_TIME_THE_LIST_ROUTE_READS ? { from, to: null } : undefined;
  }
  return readRange(value);
}

function readRange(value: string): ClosedWindow | undefined {
  const split = value.indexOf("..");
  if (split === -1) return undefined;
  const from = readEnd(value.slice(0, split));
  const to = readEnd(value.slice(split + 2));
  if (from === undefined || to === undefined || (from === null && to === null)) return undefined;
  return { from, to };
}

export function inWindow(
  closedAt: string | null | undefined,
  window: ClosedWindow | undefined
): boolean {
  if (window === undefined) return true;
  const at = Date.parse(closedAt ?? "");
  if (Number.isNaN(at)) return false;
  return (window.from === null || at >= window.from) && (window.to === null || at < window.to);
}

export function rangeValue(from: string, to: string): string | undefined {
  const last = readDay(to);
  const value = `${from}..${last === undefined ? "" : dayOf(last + DAY_MS)}`;
  const range = readRange(value);
  return range === undefined || holdsNoMoment(range) ? undefined : value;
}

export function rangeDays(
  value: string
): { readonly from: string; readonly to: string } | undefined {
  const range = readRange(value);
  if (range === undefined) return undefined;
  return {
    from: range.from === null ? "" : dayOf(range.from),
    to: range.to === null ? "" : dayOf(range.to - 1),
  };
}

export function windowEnds(window: ClosedWindow | undefined): {
  readonly from: string | undefined;
  readonly to: string | undefined;
} {
  const iso = (at: number | null | undefined) =>
    at === null || at === undefined ? undefined : new Date(at).toISOString();
  return { from: iso(window?.from), to: iso(window?.to) };
}
