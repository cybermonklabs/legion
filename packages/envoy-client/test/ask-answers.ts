import { DISPATCH_AS_OF_ABSENT_HEADER, DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { pageOf } from "./page-answer";
import { routeAnswer } from "./route-answers";

export type AskMembers = Readonly<Record<string, unknown>> & { readonly waiting_on?: string };

type Query = Pick<URL, "searchParams">;

export function askListAnswer(rows: readonly AskMembers[], query: Query, asOf: string): object {
  return routeAnswer("GET /api/v2/asks", {
    ...pageOf(rows, query),
    count: rows.length,
    waiting_on_human: rows.filter((row) => row.waiting_on === "human").length,
    waiting_on_agent: rows.filter((row) => row.waiting_on === "agent").length,
    as_of: asOf,
  });
}

export function askListResponse(
  rows: readonly AskMembers[],
  query: Query,
  asOf: string,
  absent: readonly string[] = []
): Response {
  const response = Response.json(askListAnswer(rows, query, asOf));
  response.headers.set(DISPATCH_AS_OF_HEADER, asOf);
  if (absent.length > 0) response.headers.set(DISPATCH_AS_OF_ABSENT_HEADER, absent.join(","));
  return response;
}

export function openAskRows(from: number, count: number, asOf: string): AskMembers[] {
  const opened = Date.parse(asOf) - 48 * 3_600_000;
  return Array.from({ length: count }, (_, index) => ({
    id: `ask-${from + index}`,
    issue: { key: "LEGION-42", title: "Read every open ask", assignee: null },
    kind: "question",
    question: `Question ${from + index}?`,
    urgency: "med",
    created_at: new Date(opened + (from + index) * 1_000).toISOString(),
    waiting_on: "human",
  }));
}

export function askListThatKeepsMoving(asOf: string): (query: Query) => Response {
  let read = 0;
  return (query) => {
    read += 1;
    return askListResponse(openAskRows(read, 236, asOf), query, asOf);
  };
}

export function askListThatStopsAfterAPage(asOf: string): (query: Query) => Promise<Response> {
  return async (query) => {
    if (query.searchParams.get("offset") !== "0") await new Promise<never>(() => {});
    return askListResponse(openAskRows(1, 236, asOf), query, asOf);
  };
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

export function issueAsksAnswer(rows: readonly unknown[], query: Query): object {
  return routeAnswer("GET /api/v2/issues/{key}/asks", pageOf(rows, query));
}
