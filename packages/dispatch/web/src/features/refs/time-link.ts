import type { IssueRoute } from "./page-routes";
import { parseDispatchReference } from "./routes";

const DISPATCH_TIME = "dispatch-time:";

export const TIME_LINK_ATTRIBUTE = "data-dispatch-time";
export const TIME_LINK_SELECTOR = `time[${TIME_LINK_ATTRIBUTE}]`;

export const TIME_AGO_ATTRIBUTE = "data-time-ago";

const AGO = "?ago";

const INSTANT = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:\d{2})$/u;
const CALENDAR_DAY = /^(?!0000)\d{4}-\d{2}-\d{2}$/u;

let readerTime: Intl.DateTimeFormat | undefined;

export function isCalendarDay(day: string): boolean {
  if (!CALENDAR_DAY.test(day)) return false;
  const date = new Date(day);
  return !Number.isNaN(date.getTime()) && date.toISOString().startsWith(`${day}T`);
}

export function timeInReaderZone(instant: string): string {
  readerTime ??= new Intl.DateTimeFormat(undefined, {
    day: "numeric",
    hour: "numeric",
    minute: "numeric",
    month: "numeric",
    second: "numeric",
    timeZoneName: "short",
    year: "numeric",
  });
  return readerTime.format(new Date(instant));
}

export function isCanonicalDateMention(instant: string, words: string | null): boolean {
  return words === instant && isCalendarDay(instant.slice(0, 10));
}

export function drawDateMentions(root: ParentNode): void {
  for (const time of root.querySelectorAll<HTMLTimeElement>(TIME_LINK_SELECTOR)) {
    const instant = time.dateTime;
    if (!isCanonicalDateMention(instant, time.textContent)) continue;
    const label = timeInReaderZone(instant);
    time.setAttribute(TIME_LINK_ATTRIBUTE, instant);
    time.textContent = label;
    time.title = label;
  }
}

export function timeAddress(value: string): string {
  return `${DISPATCH_TIME}${value}`;
}

export function isTimeAddress(href: unknown): href is string {
  return typeof href === "string" && href.trim().toLowerCase().startsWith(DISPATCH_TIME);
}

export function instantOf(href: string): string | undefined {
  const address = href.trim().slice(DISPATCH_TIME.length);
  const written = address.endsWith(AGO) ? address.slice(0, -AGO.length) : address;
  return INSTANT.test(written) && !Number.isNaN(Date.parse(written)) ? written : undefined;
}

export function saysAgo(href: string): boolean {
  return href.trim().endsWith(AGO);
}

export function zonedTimeTitle(at: Date): string {
  return at.toLocaleString(undefined, {
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    month: "long",
    timeZoneName: "short",
    year: "numeric",
  });
}

export function timeLinkIssue(words: string): Extract<IssueRoute, { kind: "issue" }> | undefined {
  const route = parseDispatchReference(`dispatch://${encodeURIComponent(words.trim())}`);
  return route?.kind === "issue" ? route : undefined;
}
