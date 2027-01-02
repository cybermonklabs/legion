import { DISPATCH_AS_OF_ABSENT_HEADER, DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { askPage } from "./page-answer";
import { routeAnswer } from "./route-answers";

export type AskMembers = Readonly<Record<string, unknown>> & { readonly waiting_on?: string };

type Query = Pick<URL, "searchParams">;

const READ_AT = "2026-12-04T08:00:00Z";

export function asksOf(url: URL, filter: string): string | null {
  return url.pathname === "/api/v2/asks" ? url.searchParams.get(filter) : null;
}

export function askListAnswer(rows: readonly AskMembers[], query: Query, asOf: string): object {
  return routeAnswer("GET /api/v2/asks", askPage(rows, asOf, query));
}

export function askListResponse(
  rows: readonly AskMembers[],
  query: Query,
  asOf: string = READ_AT,
  absent: readonly string[] = []
): Response {
  const response = Response.json(askListAnswer(rows, query, asOf));
  response.headers.set(DISPATCH_AS_OF_HEADER, asOf);
  if (absent.length > 0) response.headers.set(DISPATCH_AS_OF_ABSENT_HEADER, absent.join(","));
  return response;
}

interface AskReadAnswer {
  readonly thread: { readonly replies: readonly Record<string, unknown>[] };
}

export function askReadAnswer({
  ask,
  ...thread
}: Readonly<Record<string, unknown>> & { readonly ask: object }): AskReadAnswer {
  return routeAnswer<AskReadAnswer>("GET /api/v2/asks/{id}", { ...ask, thread });
}
