const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

const WEEKDAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];

function instant(at: number | string): Date {
  return new Date(typeof at === "string" ? Date.parse(at) : at);
}

function two(value: number): string {
  return String(value).padStart(2, "0");
}

export function agoWords(ms: number): string {
  if (ms < HOUR) return `${Math.max(1, Math.round(ms / MINUTE))} min`;
  if (ms < 3 * DAY) return `${Math.round(ms / HOUR)} h`;
  return `${Math.round(ms / DAY)} d`;
}

export function hoursFigure(ms: number): string {
  const hours = ms / HOUR;
  if (hours >= 10) return Math.round(hours).toLocaleString("en");
  if (hours >= 0.1) return hours.toFixed(1);
  return hours > 0 ? "<0.1" : "0";
}

export function spanWords(ms: number): string {
  if (ms >= HOUR) return `${hoursFigure(ms)} h`;
  if (ms < MINUTE) return "<1 min";
  return `${Math.round(ms / MINUTE)} min`;
}

export function utcClock(at: number | string): string {
  const day = instant(at);
  return `${two(day.getUTCHours())}:${two(day.getUTCMinutes())}`;
}

export function utcDay(at: number | string): string {
  const day = instant(at);
  return `${day.getUTCDate()} ${MONTHS[day.getUTCMonth()]}`;
}

export function utcDayClock(at: number | string): string {
  return `${utcDay(at)} ${utcClock(at)}`;
}

export function utcWeekday(at: number | string): string {
  return `${WEEKDAYS[instant(at).getUTCDay()]} ${utcDay(at)}`;
}

export function whenWords(at: number | string, now: number): string {
  return utcDay(at) === utcDay(now) ? utcClock(at) : utcDayClock(at);
}

export function figureWords(count: number): string {
  return count.toLocaleString("en");
}

export function pluralWords(count: number, word: string): string {
  return `${figureWords(count)} ${word}${count === 1 ? "" : "s"}`;
}

export function dollarWords(usd: number): string | null {
  if (usd >= 1) return `$${Math.floor(usd).toLocaleString("en")}`;
  const cents = Math.floor(usd * 100);
  return cents > 0 ? `$0.${String(cents).padStart(2, "0")}` : null;
}

export function roleName(role: string | null | undefined): string {
  return role === null || role === undefined || role.trim() === ""
    ? "agent"
    : role.replaceAll("_", " ").trim();
}
