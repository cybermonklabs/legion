/** @stack real Rank moves are written to Dispatch and read after reloading. */
import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { expect, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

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

// SLOW(>=2s): a second signed-in session checks the full order after a filtered move.
test("a roots-only move sends the two shown neighbours and leaves hidden rows in order", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const first = await createIssue({ project: "AA", title: "First root" });
  const hidden = await createIssue({ project: "BB", title: "First child", parent: first.key });
  const next = await createIssue({ project: "BB", title: "Next root" });
  const child = await createIssue({ project: "AA", title: "Second child", parent: next.key });
  const moving = await createIssue({ project: "AA", title: "Last root" });
  const headers = await userHeaders("bob");
  const read = async () => {
    const response = await fetch(`${baseUrl}/api/v2/issues?sort=rank&limit=100`, { headers });
    expect(response.status).toBe(200);
    return (await response.json()).items.map(({ key }: { key: string }) => key);
  };
  expect(await read()).toEqual([first.key, hidden.key, next.key, child.key, moving.key]);
  await page.goto("/settings");
  await page.getByRole("checkbox", { name: "Issues across projects", exact: true }).check();
  await page.goto("/issues?roots=1");
  const rows = page.locator("[data-issue-row]");
  await expect(rows).toHaveCount(3);
  const moved = page.waitForResponse((response) =>
    response.request().method() === "PATCH" &&
    new URL(response.url()).pathname === `/api/v1/issues/${moving.key}`
  );
  await rows.nth(2).focus();
  await page.keyboard.press("Shift+K");
  const reply = await moved;
  expect(reply.status()).toBe(200);
  expect(reply.request().postDataJSON().rank).toEqual({ after: first.key, before: next.key });
  const order = await read();
  expect(order.filter((key: string) => key !== moving.key)).toEqual([
    first.key, hidden.key, next.key, child.key,
  ]);
  expect(order.indexOf(moving.key)).toBeGreaterThan(order.indexOf(first.key));
  expect(order.indexOf(moving.key)).toBeLessThan(order.indexOf(next.key));
});
