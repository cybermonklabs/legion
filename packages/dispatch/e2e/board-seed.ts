import { createProject } from "./api";
import { holdRequests } from "./held-press";
import { sql } from "./psql";
import { expect, type Locator, type Page } from "./test";

export async function openBoardPages(
  page: Page,
  cards: number
): Promise<{
  todo: Locator;
  more: Locator;
  holdPageAt(offset: number): ReturnType<typeof holdRequests>;
}> {
  await createProject({ key: "PAGE", name: "Board pages" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'PAGE-' || n, 'PAGE', n, 'Card ' || n, 'todo', '{"kind":"user","id":"alice"}',
           lpad(n::text, 7, '0')
      from generate_series(1, ${cards}) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.goto("/projects/PAGE/issues");
  const todo = page
    .getByRole("region", { name: "Project board", exact: true })
    .getByRole("region", { name: "Todo", exact: true });
  await expect(todo.locator('[data-board-card="PAGE-1"]'), "the Board draws cards").toBeVisible();
  const more = todo.getByRole("button", { name: /Load(?:ing)? more Todo cards/ });
  const holdPageAt = async (offset: number) => {
    const answer = await page.request.get("/api/v2/issues", {
      params: { limit: offset, project: "PAGE", sort: "status", status: "todo" },
    });
    const { next }: { next: string | null } = await answer.json();
    const place = next && new URL(next, page.url()).searchParams.get("page_token");
    if (!place) throw new Error(`No page of Todo cards follows card ${offset}.`);
    return holdRequests(
      page,
      "GET",
      /\/api\/v2\/issues\?/,
      (request) => new URL(request.url()).searchParams.get("page_token") === place
    );
  };
  return { holdPageAt, more, todo };
}
