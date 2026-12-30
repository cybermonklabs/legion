/** @stack real Rank moves are written to Dispatch and read after reloading. */
import { baseUrl, createIssue, createProject } from "./api";
import { expect, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

async function dragIssue(page: Page, from: string, to: string, project: string) {
  const source = page.locator(`[data-issue-row="${from}"]`);
  const target = page.locator(`[data-issue-row="${to}"]`);
  await target.scrollIntoViewIfNeeded();
  const start = await source.getByRole("cell", { name: project, exact: true }).boundingBox();
  const end = await target.boundingBox();
  if (start === null || end === null) throw new Error(`Cannot see the drag rows ${from} and ${to}.`);
  const x = start.x + start.width / 2;
  const y = start.y + start.height / 2;
  const destination = end.y + end.height / 2;
  expect(
    await target.evaluate((row, point) => row.contains(document.elementFromPoint(point.x, point.y)), {
      x,
      y: destination,
    }),
    `the pointer at the drop position must hit ${to}`
  ).toBe(true);
  await page.mouse.move(x, y);
  await page.mouse.down();
  try {
    await page.mouse.move(x, y + (destination > y ? 10 : -10));
    await expect(source).toHaveCSS("cursor", "grabbing");
    await page.mouse.move(x, destination, { steps: 4 });
  } finally {
    await page.mouse.up();
  }
}

// SLOW(>=2s): seeds two projects and three issues, enables the preview, and reloads the list.
test("moves an issue between projects by keyboard and drag, and rolls back a refused move", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const moving = await createIssue({ project: "AA", title: "Move this issue" });
  const above = await createIssue({ project: "BB", title: "Earlier Beta issue" });
  const below = await createIssue({ project: "BB", title: "Later Beta issue" });

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/settings");
  await page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "Issues across projects" })
    .check();
  const rejected = Promise.withResolvers<void>();
  const reread = Promise.withResolvers<void>();
  let holdRereads = false;
  let heldRereads = 0;
  await page.route(
    (url) => url.pathname === "/api/v2/issues",
    async (route) => {
      if (holdRereads && route.request().method() === "GET") {
        heldRereads += 1;
        await reread.promise;
      }
      await route.fallback();
    }
  );
  let refuseMove = false;
  await page.route(`**/api/v1/issues/${moving.key}`, async (route) => {
    if (!refuseMove || route.request().method() !== "PATCH") return route.fallback();
    await rejected.promise;
    holdRereads = true;
    await route.fulfill({ status: 409, json: { code: "ISSUE_CHANGED", error: "Issue changed" } });
  });
  await page.goto("/issues");
  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator("[data-issue-row]");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toHaveAttribute("data-issue-row", moving.key);
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", above.key);
  await expect(rows.nth(2)).toHaveAttribute("data-issue-row", below.key);

  await rows.nth(0).focus();
  await page.keyboard.press("Shift+J");
  await expect(rows.nth(0)).toHaveAttribute("data-issue-row", above.key);
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", moving.key);
  await expect(rows.nth(1)).toBeFocused();

  await expect
    .poll(async () => {
      const response = await page.request.get(
        "/api/v2/issues?sort=rank&open=true&limit=100&offset=0"
      );
      expect(response.status()).toBe(200);
      const answer = await response.json();
      return answer.items.map((issue: { key: string }) => issue.key);
    })
    .toEqual([above.key, moving.key, below.key]);
  await page.reload();
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", moving.key);
  await expect(rows.nth(2)).toHaveAttribute("data-issue-row", below.key);

  const from = await rows.nth(1).getByRole("cell", { name: "AA", exact: true }).boundingBox();
  const to = await rows.nth(2).boundingBox();
  if (from === null || to === null) throw new Error("The drag rows are not visible.");
  const x = from.x + from.width / 2;
  const y = from.y + from.height / 2;
  const scroller = page.getByTestId("issues-across-scroll");
  const blankY = to.y + to.height + 20;
  const inBlankSpace = await scroller.evaluate(
    (box, point) => {
      const hit = document.elementFromPoint(point.x, point.y);
      return hit !== null && box.contains(hit) && hit.closest("[data-issue-row]") === null;
    },
    { x, y: blankY }
  );
  expect(inBlankSpace).toBe(true);
  const traffic = watchApiRequests(page);
  const movingRow = table.locator(`[data-issue-row="${moving.key}"]`);
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x, y + 10);
  await page.mouse.move(x, blankY, { steps: 15 });
  await expect(movingRow).toHaveCSS("cursor", "grabbing");
  await page.mouse.up();
  await expectQueriesSettled(page, traffic, () => expect(movingRow).toHaveCSS("cursor", "grab"));
  expect(traffic.requests.filter(({ method }) => method === "PATCH")).toEqual([]);
  await expect(rows.nth(0)).toHaveAttribute("data-issue-row", above.key);
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", moving.key);
  await expect(rows.nth(2)).toHaveAttribute("data-issue-row", below.key);

  const drop = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname === `/api/v1/issues/${moving.key}`
  );
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x, y + 10);
  await page.mouse.move(x, to.y + to.height / 2, { steps: 15 });
  await page.mouse.up();
  expect((await drop).status()).toBe(200);
  await expect(rows.nth(2)).toHaveAttribute("data-issue-row", moving.key);

  refuseMove = true;
  try {
    await rows.nth(2).focus();
    await page.keyboard.press("Shift+K");
    await expect(rows.nth(1)).toHaveAttribute("data-issue-row", moving.key);
    await expect(rows.nth(1)).toBeFocused();
    rejected.resolve();
    await expect(page.getByRole("alert")).toHaveText(
      "The list changed while you were moving this issue. Try again."
    );
    await expect.poll(() => heldRereads).toBe(1);
    await expect(rows.nth(0)).toHaveAttribute("data-issue-row", above.key);
    await expect(rows.nth(1)).toHaveAttribute("data-issue-row", below.key);
    await expect(rows.nth(2)).toHaveAttribute("data-issue-row", moving.key);
    await expect(rows.nth(2)).toBeFocused();
  } finally {
    rejected.resolve();
    reread.resolve();
  }
});

// SLOW(>=2s): three real moves and an independent signed-in read of the whole order after each.
test("hidden-order: keyboard and drag use the visible roots and preserve every other board position", async ({
  page,
  browser,
}, info) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const a1 = await createIssue({ project: "AA", title: "Publish the handbook" });
  const b1 = await createIssue({ project: "BB", title: "Review onboarding" });
  const first = await createIssue({ project: "AA", title: "Investigate memory use" });
  const hidden = await createIssue({ project: "BB", title: "Collect heap samples", parent: first.key });
  const next = await createIssue({ project: "BB", title: "Improve billing" });
  const child = await createIssue({ project: "AA", title: "Reconcile invoices", parent: next.key });
  const moving = await createIssue({ project: "AA", title: "Start inventory" });
  const b2 = await createIssue({ project: "BB", title: "Set the release date" });
  const before = [a1.key, b1.key, first.key, hidden.key, next.key, child.key, moving.key, b2.key];
  const roots = [a1.key, b1.key, first.key, next.key, moving.key, b2.key];
  const movedRoots = [a1.key, b1.key, first.key, moving.key, next.key, b2.key];
  const untouched = [a1.key, b1.key, first.key, hidden.key, next.key, child.key, b2.key];
  const independent = await asUser(browser, "bob", { baseURL: baseUrl });
  const observations: unknown[] = [];
  const traffic = watchApiRequests(page);
  const rows = page.getByRole("table", { name: "Issues across projects" }).locator("[data-issue-row]");
  const movingRow = rows.and(page.locator(`[data-issue-row="${moving.key}"]`));
  const movePath = `/api/v1/issues/${moving.key}`;
  const all = "/api/v2/issues?open=true&sort=rank&limit=100";
  async function readWholeOrder() {
    const response = await independent.request.get(all);
    expect(response.status()).toBe(200);
    const answer = await response.json();
    expect(answer).toMatchObject({ total: before.length, next_cursor: null });
    return answer.items as { key: string; last_seq: number }[];
  }
  async function expectDrawn(keys: string[]) {
    await expect(rows).toHaveCount(keys.length);
    await expect.poll(() =>
      rows.evaluateAll((shown) => shown.map((row) => row.getAttribute("data-issue-row")))
    ).toEqual(keys);
  }
  async function checkMove(after: string, beforeKey: string, action: () => Promise<void>) {
    const sequence = (await readWholeOrder()).find(({ key }) => key === moving.key)?.last_seq;
    expect(sequence).toEqual(expect.any(Number));
    const written = page.waitForResponse(
      (response) => response.request().method() === "PATCH" &&
        new URL(response.url()).pathname.startsWith("/api/v1/issues/"),
      { timeout: 10_000 }
    );
    const [reply] = await Promise.all([written, action()]);
    const path = new URL(reply.url()).pathname;
    const body = reply.request().postDataJSON();
    observations.push({ path, body, status: reply.status() });
    expect(path).toBe(movePath);
    expect(reply.status()).toBe(200);
    expect(body).toEqual({ expected_sequence: sequence, rank: { after, before: beforeKey } });
    const order = (await readWholeOrder()).map(({ key }) => key);
    observations.push({ order });
    expect(order.filter((key) => key !== moving.key)).toEqual(untouched);
    expect(order.indexOf(moving.key)).toBeGreaterThan(order.indexOf(after));
    expect(order.indexOf(moving.key)).toBeLessThan(order.indexOf(beforeKey));
    return order;
  }

  try {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto("/settings");
    await page.getByRole("checkbox", { name: "Issues across projects", exact: true }).check();
    expect((await readWholeOrder()).map(({ key }) => key)).toEqual(before);
    await page.goto("/issues?roots=1");
    await expectDrawn(roots);

    const afterKeyboard = await checkMove(first.key, next.key, async () => {
      await movingRow.focus();
      await expect(movingRow).toBeFocused();
      await page.keyboard.press("Shift+K");
    });
    await expectDrawn(movedRoots);
    await page.goto("/issues");
    await expectDrawn(afterKeyboard);
    expect(await checkMove(child.key, b2.key, () => dragIssue(page, moving.key, child.key, "AA")))
      .toEqual(before);
    await expectDrawn(before);

    await page.goto("/issues?roots=1");
    await expectDrawn(roots);
    await checkMove(first.key, next.key, () => dragIssue(page, moving.key, next.key, "AA"));
    await expectDrawn(movedRoots);
    expect(traffic.requests.filter(({ method, path }) => method === "PATCH" && path === movePath))
      .toHaveLength(3);
    await page.reload();
    await expectDrawn(movedRoots);
  } finally {
    await info.attach("hidden-order requests and independent reads", {
      body: JSON.stringify({ before, roots, observations, requests: traffic.requests }, null, 2),
      contentType: "application/json",
    });
    await independent.close();
  }
});
