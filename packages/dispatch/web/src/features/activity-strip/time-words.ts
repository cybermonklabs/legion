const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

export function durationWords(ms: number): string {
  if (ms < MINUTE) return "<1 min";
  if (ms < HOUR) return `${Math.floor(ms / MINUTE)} min`;
  if (ms < 2 * DAY) return `${Math.floor(ms / HOUR)} h`;
  return `${Math.floor(ms / DAY)} d`;
}

export function hoursWords(ms: number): string {
  const hours = ms / HOUR;
  if (hours >= 10) return `${Math.round(hours)} h`;
  return hours >= 0.1 ? `${hours.toFixed(1)} h` : "<0.1 h";
}

const clock = new Intl.DateTimeFormat(undefined, {
  hour: "2-digit",
  hourCycle: "h23",
  minute: "2-digit",
});

const dayClock = new Intl.DateTimeFormat(undefined, {
  day: "numeric",
  hour: "2-digit",
  hourCycle: "h23",
  minute: "2-digit",
  month: "short",
});

export function clockWords(at: number | string): string {
  return clock.format(new Date(at));
}

export function dayClockWords(at: number | string): string {
  return dayClock.format(new Date(at));
}

export function exactWords(at: number | string): string {
  return new Date(at).toLocaleString();
}
