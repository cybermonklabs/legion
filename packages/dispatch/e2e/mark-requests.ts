import type { MarkItemV2, MarksPatchV2Input, MarkV2 } from "@legion/contracts/dispatch-api-v2";
import type { Page, Request, Route } from "@playwright/test";

export const MARKS = "/api/v2/me/marks";

export const MARKS_ROUTE = `**${MARKS}*`;

export const MARKS_URL = /\/api\/v2\/me\/marks(?:\?|$)/;

type MarkKind = MarkV2["kind"];

export function marksWritten(request: Request): MarksPatchV2Input | undefined {
  if (request.method() !== "PATCH" || new URL(request.url()).pathname !== MARKS) return undefined;
  return request.postDataJSON();
}

function markIn(request: Request, kind: MarkKind, id?: string): MarkItemV2 | undefined {
  return marksWritten(request)?.items?.find(
    (item) => item.kind === kind && (id === undefined || item.id === id)
  );
}

export function writesMark(kind: MarkKind, id?: string): (request: Request) => boolean {
  return (request) => markIn(request, kind, id) !== undefined;
}

/** The ids of the marks of one kind that the page writes, in the order of its requests. */
export function watchMarks(page: Page, kind: MarkKind): readonly string[] {
  const ids: string[] = [];
  page.on("request", (request) => {
    for (const item of marksWritten(request)?.items ?? []) {
      if (item.kind === kind) ids.push(item.id);
    }
  });
  return ids;
}

export function writtenIds(request: Request): string[] {
  return (marksWritten(request)?.items ?? []).map(({ id }) => id);
}

/** The fields that a write of one mark sends, without the kind and the id that name the mark. */
export function markFields(request: Request): Record<string, unknown> {
  const [item] = marksWritten(request)?.items ?? [];
  if (item === undefined) throw new Error(`${request.method()} ${request.url()} writes no mark`);
  const { id: _id, kind: _kind, ...fields } = item;
  return fields;
}

export function dismisses(request: Request): boolean {
  const written = marksWritten(request);
  return (
    written?.set?.dismissed_through !== undefined ||
    written?.items?.some((item) => "dismissed" in item) === true
  );
}

/** What a dismissal or its undo sends of each thread, under the id of the thread's Inbox row. */
export function dismissedRows(request: Request): Record<string, Record<string, unknown>> {
  return Object.fromEntries(
    (marksWritten(request)?.items ?? []).map(({ id, kind, ...sent }) => [
      `${kind === "message" ? "agent" : "reply"}:${id}`,
      sent,
    ])
  );
}

export function markOfRow(row: string): { id: string; kind: "message" | "thread" } {
  const at = row.indexOf(":");
  return { id: row.slice(at + 1), kind: row.startsWith("agent:") ? "message" : "thread" };
}

export function marksAllRead(request: Request): boolean {
  return marksWritten(request)?.set?.read_through !== undefined;
}

export function readsMarks(kind: MarkKind): (url: URL) => boolean {
  return (url) => url.pathname === MARKS && url.searchParams.get("kind") === kind;
}

export async function routeMarkWrites(
  page: Page,
  takes: (request: Request) => boolean,
  handler: (route: Route) => unknown
): Promise<void> {
  await page.route(MARKS_ROUTE, (route) =>
    takes(route.request()) ? handler(route) : route.fallback()
  );
}
