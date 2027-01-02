/** @stack real The server holds the board order that a move under Roots only writes, read back
 *  from another session. */
import { createIssue, createProject, listIssues, patchIssue } from "./api";
import { answerTo } from "./keyed-writes";
import { openIssuesTab, pickIssueFlag } from "./table-controls";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";

const PROJECT = "AA";

interface RootsBoard {
  r1: string;
  c1: string;
  r2: string;
  c2: string;
  r3: string;
}

interface SentRequest {
  from: string;
  method: string;
  path: string;
  body: string | null;
}

function harnessCall<T>(
  sent: SentRequest[],
  from: string,
  request: { method: string; path: string; body?: object },
  call: () => Promise<T>
): Promise<T> {
  const body = request.body === undefined ? null : JSON.stringify(request.body);
  sent.push({ body, from, method: request.method, path: request.path });
  return call();
}

async function boardOrder(sent: SentRequest[], login: string): Promise<string[]> {
  const path = `/api/v2/issues?limit=250&project=${PROJECT}&sort=status`;
  const issues = await harnessCall(sent, `harness as ${login}`, { method: "GET", path }, () =>
    listIssues(PROJECT, { login })
  );
  return issues.map((issue) => issue.key);
}

async function seedRootsBoard(sent: SentRequest[]): Promise<RootsBoard> {
  const project = { key: PROJECT, name: "A" };
  await harnessCall(
    sent,
    "harness",
    { body: project, method: "POST", path: "/api/v1/projects" },
    () => createProject(project)
  );
  const create = (title: string, parent?: string) => {
    const input = { project: PROJECT, title, ...(parent === undefined ? {} : { parent }) };
    return harnessCall(
      sent,
      "harness",
      { body: input, method: "POST", path: "/api/v1/issues" },
      () => createIssue(input)
    );
  };
  const r1 = await create("Root one");
  const c1 = await create("Child one", r1.key);
  const r2 = await create("Root two");
  const c2 = await create("Child two", r2.key);
  const r3 = await create("Root three");
  for (const { key } of [r1, r2, r3, c1, c2]) {
    const input = { status: "todo" } as const;
    const path = `/api/v1/issues/${key}`;
    await harnessCall(sent, "harness", { body: input, method: "PATCH", path }, () =>
      patchIssue(key, input)
    );
  }
  const board = { c1: c1.key, c2: c2.key, r1: r1.key, r2: r2.key, r3: r3.key };
  expect(await boardOrder(sent, "alice")).toEqual([
    board.r1,
    board.c1,
    board.r2,
    board.c2,
    board.r3,
  ]);
  return board;
}

async function boardPage(context: BrowserContext, sent: SentRequest[]): Promise<Page> {
  const page = await context.newPage();
  const from = `page ${context.pages().length}`;
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith("/api/")) return;
    sent.push({
      body: request.postData(),
      from,
      method: request.method(),
      path: `${url.pathname}${url.search}`,
    });
  });
  await page.setViewportSize({ width: 1920, height: 900 });
  return page;
}

async function openBoard(page: Page, board: RootsBoard): Promise<void> {
  await openIssuesTab(page, PROJECT, "Board");
  await expectTodo(page, [
    `${board.r1} Root one`,
    `${board.c1} Child one`,
    `${board.r2} Root two`,
    `${board.c2} Child two`,
    `${board.r3} Root three`,
  ]);
}

async function expectTodo(page: Page, cards: readonly string[]): Promise<void> {
  const todo = page.getByRole("region", { name: "Todo" });
  await expect
    .poll(() =>
      todo
        .getByRole("article")
        .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("aria-label")))
    )
    .toEqual(cards);
  await expect(todo.getByTestId("board-column-header")).toHaveText(
    new RegExp(`^Todo\\s*${cards.length}$`)
  );
}

async function expectRootsOnly(page: Page, board: RootsBoard): Promise<void> {
  await expect(page).toHaveURL(new RegExp(`/projects/${PROJECT}/issues\\?(?:.*&)?roots=1(?:&|$)`));
  await expectTodo(page, [
    `${board.r1} Root one`,
    `${board.r2} Root two`,
    `${board.r3} Root three`,
  ]);
}

// SLOW(>=2s): the board loads five times: the first visit, the reload, the entry before it and
test("Roots only draws only the issues with no parent, and the address keeps it through a reload, back and forward, and a new page", async ({
  browser,
}, testInfo) => {
  const sent: SentRequest[] = [];
  const context = await asUser(browser, "alice");
  try {
    const board = await seedRootsBoard(sent);
    const page = await boardPage(context, sent);
    await page.goto("/");
    await openBoard(page, board);

    await pickIssueFlag(page, "Roots");
    await expectRootsOnly(page, board);

    await page.reload();
    await expectRootsOnly(page, board);

    await page.goBack();
    await expect(page).not.toHaveURL(new RegExp(`/projects/${PROJECT}/`));
    await page.goForward();
    await expectRootsOnly(page, board);

    const second = await boardPage(context, sent);
    await second.goto(page.url());
    await expectRootsOnly(second, board);
  } finally {
    await testInfo.attach("requests", { body: JSON.stringify(sent, null, 2) });
    await context.close();
  }
});

// SLOW(>=2s): the move waits for the server's answer and the board's read after it, then reads
test("a Shift+K move under Roots only lands between the shown roots and keeps the hidden children's order", async ({
  browser,
}, testInfo) => {
  const sent: SentRequest[] = [];
  const context = await asUser(browser, "alice");
  try {
    const board = await seedRootsBoard(sent);
    const page = await boardPage(context, sent);
    await openBoard(page, board);
    await pickIssueFlag(page, "Roots");
    await expectRootsOnly(page, board);

    let moveAnswered = false;
    const readAfterMove = Promise.withResolvers<void>();
    page.on("response", (response) => {
      const url = new URL(response.url());
      const method = response.request().method();
      if (method === "PATCH" && url.pathname === `/api/v1/issues/${board.r3}`) {
        moveAnswered = true;
      } else if (
        moveAnswered &&
        method === "GET" &&
        url.pathname === "/api/v2/issues" &&
        url.searchParams.get("project") === PROJECT &&
        url.searchParams.get("roots") === "true" &&
        url.searchParams.get("status") === "todo"
      ) {
        readAfterMove.resolve();
      }
    });
    const move = answerTo(page, "PATCH", `/api/v1/issues/${board.r3}`);
    const r3Card = page
      .getByRole("region", { name: "Todo" })
      .getByRole("article", { name: `${board.r3} Root three` });
    await r3Card.focus();
    await expect(r3Card).toBeFocused();
    const pressedAt = sent.length;
    await page.keyboard.press("Shift+K");
    expect((await move).status()).toBe(200);
    const moved = [`${board.r1} Root one`, `${board.r3} Root three`, `${board.r2} Root two`];
    await expectTodo(page, moved);
    await readAfterMove.promise;
    await expectTodo(page, moved);

    const writes = sent
      .slice(pressedAt)
      .filter(
        ({ from, method, path }) =>
          from.startsWith("page") && method !== "GET" && /^\/api\/v[12]\/issues\//.test(path)
      );
    expect
      .soft(
        writes.map(({ method, path }) => `${method} ${path}`),
        "the move's writes"
      )
      .toEqual([`PATCH /api/v1/issues/${board.r3}`]);
    expect
      .soft(JSON.parse(writes[0]?.body ?? "null"), "the move's neighbours")
      .toEqual({ rank: { after: board.r1, before: board.r2 } });

    const order = await boardOrder(sent, "bob");
    const between = order.slice(order.indexOf(board.r1), order.indexOf(board.r2) + 1);
    expect(between, `r3 after r1 and before r2 in ${order.join(" ")}`).toContain(board.r3);
    expect(order.filter((key) => key !== board.r3)).toEqual([
      board.r1,
      board.c1,
      board.r2,
      board.c2,
    ]);
  } finally {
    await testInfo.attach("requests", { body: JSON.stringify(sent, null, 2) });
    await context.close();
  }
});
