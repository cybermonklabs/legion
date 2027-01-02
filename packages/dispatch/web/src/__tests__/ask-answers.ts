import type { IssueAskThreadRow } from "@legion/contracts";
import { http, type RequestHandler } from "msw";

import type { AskThreadPage } from "../api/read-shapes";
import { buildConversations } from "../features/conversation/conversation-model";

export function askPage(request: Request, rows: readonly unknown[]): Response {
  const query = new URL(request.url).searchParams;
  const limit = Number(query.get("limit") ?? 50);
  const offset = Number(query.get("offset") ?? 0);
  return limit > 200
    ? Response.json({ code: "PAGE_INPUT", error: "The limit must be at most 200" }, { status: 400 })
    : Response.json({
        items: rows.slice(offset, offset + limit),
        limit,
        offset,
        total: rows.length,
      });
}

export function askListHandlers(
  issueKey: string,
  rows: () => readonly unknown[] = () => []
): RequestHandler[] {
  return [
    http.get(`/api/v1/issues/${issueKey}/asks`, () => Response.json(rows())),
    http.get(`/api/v2/issues/${issueKey}/asks`, ({ request }) => askPage(request, rows())),
  ];
}

export function askThreadPage(asks: readonly IssueAskThreadRow[]): AskThreadPage {
  return {
    before: null,
    remaining: 0,
    threads: buildConversations({ asks, comments: [], handoffs: [] }).flatMap((conversation) =>
      conversation.kind === "ask"
        ? [{ ...conversation.ask, last_activity_at: conversation.at }]
        : []
    ),
  };
}

export function askThreadsAnswer({
  remaining,
  threads,
}: {
  readonly remaining: number;
  readonly threads: readonly unknown[] | null;
}): Response {
  const items = threads ?? [];
  return Response.json({ items, limit: 20, offset: 0, total: items.length + remaining });
}
