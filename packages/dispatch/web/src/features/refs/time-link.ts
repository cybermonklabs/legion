import type { IssueRoute } from "./page-routes";
import { parseDispatchReference } from "./routes";

const DISPATCH_TIME = "dispatch-time:";

export const TIME_LINK_ATTRIBUTE = "data-dispatch-time";

export const TIME_AGO_ATTRIBUTE = "data-time-ago";

const AGO = "?ago";

const INSTANT = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:\d{2})$/u;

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
