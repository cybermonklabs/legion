/** @stack real The server holds the board order that a move under Roots only writes, read back
 *  from another session. */
import { createIssue, createProject, listIssues, patchIssue } from "./api";
import { answerTo } from "./keyed-writes";
import { openIssuesTab, pickIssueFlag } from "./table-controls";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";

/** Project A of the check, under the key AA: a project key takes two characters at least. */
const PROJECT = "AA";

interface RootsBoard {
  r1: string;
  c1: string;
  r2: string;
  c2: string;
  r3: string;
}

/** One request of the row, from the harness's own API helpers or from one of its pages. */
interface SentRequest {
  from: string;
  method: string;
  path: string;
  body: string | null;
}

/** Records a call of the harness's API in `sent` as it goes out, as each page's requests are
 *  recorded: the helpers send through Node's `fetch`, which no page sees. */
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

/** A's issues in the board order, as `login` reads them through `GET /api/v1/issues?project=AA`.
 *  Every issue is in Todo, so the list's status order adds nothing. */
async function boardOrder(sent: SentRequest[], login: string): Promise<string[]> {
  const path = `/api/v1/issues?project=${PROJECT}`;
  const issues = await harnessCall(sent, `harness as ${login}`, { method: "GET", path }, () =>
    listIssues(PROJECT, { login })
  );
  return issues.map((issue) => issue.key);
}

/** A's five issues, all in Todo, in this board order: root r1, its child c1, root r2, its child
 *  c2, root r3. Creation order is the board order, and a status change keeps it; the roots go to
 *  Todo before their children, as the parent-status rule requires. */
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

/** A page of alice's, a person who may see A, at a width that draws the Todo column. */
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

/** Opens A's Issues page in the Board layout and reads every card of Todo, children included: the
 *  reads that follow can see a child card. */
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
// back, and a second page.
test("Roots only draws only the issues with no parent, and the address keeps it through a reload, back and forward, and a new page", async ({
  browser,
}, testInfo) => {
  const sent: SentRequest[] = [];
  const context = await asUser(browser, "alice");
  try {
    const board = await seedRootsBoard(sent);
    const page = await boardPage(context, sent);
    // An entry before the board, so Back leaves the board and Forward comes back to it.
    await page.goto("/");
    await openBoard(page, board);

    await pickIssueFlag(page, "Roots only");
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
// the order from another session.
// @pr: a move under Roots only writes the one board order, and must keep the hidden children's place in it.
test("a Shift+K move under Roots only lands between the shown roots and keeps the hidden children's order @pr", async ({
  browser,
}, testInfo) => {
  const sent: SentRequest[] = [];
  const context = await asUser(browser, "alice");
  try {
    const board = await seedRootsBoard(sent);
    const page = await boardPage(context, sent);
    await openBoard(page, board);
    await pickIssueFlag(page, "Roots only");
    await expectRootsOnly(page, board);

    // The board's next read of A's list after the move is answered: it waits for every move of
    // the board to settle (`projectIssuesQuery`), so by its answer each write the move made is in.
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
        url.pathname === "/api/v1/issues" &&
        url.searchParams.get("project") === PROJECT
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

    // The move is one write, of r3, whose neighbours are shown cards: no hidden issue is named,
    // and no shown card is placed again. Soft, so the order below is read whatever they find.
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

    // Another session's reading: bob's, not the browser's.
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
