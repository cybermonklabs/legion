import type { IssueRoute } from "./page-routes";
import { parseDispatchReference } from "./routes";

const DISPATCH_TIME = "dispatch-time:";

export const TIME_LINK_ATTRIBUTE = "data-dispatch-time";

const INSTANT = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:\d{2})$/u;

export function timeAddress(value: string): string {
  return `${DISPATCH_TIME}${value}`;
}

export function isTimeAddress(href: unknown): href is string {
  return typeof href === "string" && href.trim().toLowerCase().startsWith(DISPATCH_TIME);
}

export function instantOf(href: string): string | undefined {
  const written = href.trim().slice(DISPATCH_TIME.length);
  return INSTANT.test(written) && !Number.isNaN(Date.parse(written)) ? written : undefined;
}

export function timeLinkIssue(words: string): Extract<IssueRoute, { kind: "issue" }> | undefined {
  const route = parseDispatchReference(`dispatch://${encodeURIComponent(words.trim())}`);
  return route?.kind === "issue" ? route : undefined;
}
