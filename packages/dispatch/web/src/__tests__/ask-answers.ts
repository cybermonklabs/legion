import type { AskRead, IssueAskRow, IssueAskThreadRow } from "../api/types";

export function askPage(
  request: Request,
  rows: readonly (IssueAskRow | IssueAskThreadRow)[]
): Response {
  const query = new URL(request.url).searchParams;
  const most = query.getAll("include").includes("thread") ? 20 : 200;
  const limit = Number(query.get("limit") ?? Math.min(most, 50));
  const offset = Number(query.get("offset") ?? 0);
  if (limit > most) {
    return Response.json(
      { code: "PAGE_INPUT", error: `The limit must be at most ${most}` },
      { status: 400 }
    );
  }
  return Response.json({
    items: rows.slice(offset, offset + limit),
    limit,
    offset,
    total: rows.length,
  });
}

export function askWithThread({ ask, ...thread }: AskRead): Response {
  return Response.json({ ...ask, thread });
}

export function askThreadsPage({
  remaining,
  threads,
}: {
  readonly remaining: number;
  readonly threads: readonly unknown[] | null;
}): Response {
  const items = threads ?? [];
  return Response.json({ items, limit: 20, offset: 0, total: items.length + remaining });
}
