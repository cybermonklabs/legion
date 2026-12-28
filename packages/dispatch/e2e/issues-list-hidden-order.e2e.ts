/** @stack real A filtered move names only visible neighbours and persists the whole board order. */
import { baseUrl, createIssue, createProject } from "./api";
import { openFilterPanel } from "./filters";
import { enableIssuesAcross, readIssueKeys } from "./issues-list-cursor";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const wholeBoard = new URLSearchParams("open=true&sort=rank");
const rootsOnly = new URLSearchParams("open=true&sort=rank&roots=true");

function issueRow(page: Page, key: string) {
  return page.locator(`[data-issue-row="${key}"]`);
}

async function dragIssue(page: Page, key: string, target: string, project: string): Promise<void> {
  const source = await issueRow(page, key)
    .getByRole("cell", { name: project, exact: true })
    .boundingBox();
  const destination = await issueRow(page, target).boundingBox();
  if (!source || !destination) throw new Error(`Could not see ${key} and ${target} for the drag`);
  const x = source.x + source.width / 2;
  const y = source.y + source.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  try {
    await page.mouse.move(x, y + 10);
    await expect(issueRow(page, key)).toHaveCSS("cursor", "grabbing");
    await page.mouse.move(x, destination.y + destination.height / 2, { steps: 16 });
  } finally {
    await page.mouse.up();
  }
}

test.use({ signedIn: "bob" });

// SLOW(>=2s): three real moves, each followed by an independent signed whole-order read.
test("hidden-order: keyboard and drag use the visible roots and preserve every other board position", async ({
  page,
  browser,
}, info) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const a1 = await createIssue({ project: "AA", title: "First anchor" });
  const b1 = await createIssue({ project: "BB", title: "Left anchor" });
  const r0 = await createIssue({ project: "AA", title: "First root" });
  const h1 = await createIssue({ project: "BB", title: "First hidden child", parent: r0.key });
  const ra = await createIssue({ project: "BB", title: "Middle root" });
  const x = await createIssue({ project: "AA", title: "Second hidden child", parent: ra.key });
  const rb = await createIssue({ project: "AA", title: "Moving root" });
  const b2 = await createIssue({ project: "BB", title: "Right anchor" });
  const before = [a1.key, b1.key, r0.key, h1.key, ra.key, x.key, rb.key, b2.key];
  const rootKeys = [a1.key, b1.key, r0.key, ra.key, rb.key, b2.key];
  const movedRoots = [a1.key, b1.key, r0.key, rb.key, ra.key, b2.key];
  const writes: { path: string; body: unknown; status?: number }[] = [];
  const observations: unknown[] = [];
  const byRequest = new Map<object, (typeof writes)[number]>();
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() !== "PATCH" || !path.startsWith("/api/v1/issues/")) return;
    const write = { path, body: request.postDataJSON() };
    writes.push(write);
    byRequest.set(request, write);
  });
  page.on("response", (response) => {
    const write = byRequest.get(response.request());
    if (write) write.status = response.status();
  });

  await enableIssuesAcross(page);
  const independent = await asUser(browser, "bob", { baseURL: baseUrl });
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator("[data-issue-row]");
  async function expectDrawn(keys: readonly string[]): Promise<void> {
    await expect(rows).toHaveCount(keys.length);
    await expect
      .poll(() =>
        rows.evaluateAll((shown) => shown.map((row) => row.getAttribute("data-issue-row")))
      )
      .toEqual(keys);
  }
  async function moveWithNeighbours(
    after: string,
    beforeKey: string,
    action: () => Promise<void>
  ): Promise<void> {
    const start = writes.length;
    await action();
    await expect.soft
      .poll(
        () => writes.slice(start).find(({ path }) => path === `/api/v1/issues/${rb.key}`)?.status
      )
      .toBe(200);
    const move = writes.slice(start);
    expect
      .soft(move)
      .toEqual([
        {
          path: `/api/v1/issues/${rb.key}`,
          body: { rank: { after, before: beforeKey } },
          status: 200,
        },
      ]);
  }
  async function readMovedOrder(method: string): Promise<string[]> {
    const actual = await readIssueKeys(independent.request, wholeBoard);
    observations.push({ method, actual });
    expect(actual).toHaveLength(before.length);
    expect(new Set(actual).size).toBe(before.length);
    expect(actual.indexOf(rb.key)).toBeGreaterThan(actual.indexOf(r0.key));
    expect(actual.indexOf(rb.key)).toBeLessThan(actual.indexOf(ra.key));
    expect(actual.filter((key) => key !== rb.key)).toEqual(before.filter((key) => key !== rb.key));
    return actual;
  }
  async function showRoots(): Promise<void> {
    await page.goto("/issues");
    const panel = await openFilterPanel(page);
    await panel.getByRole("button", { name: "Roots only", exact: true }).click();
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(/\/issues\?roots=1$/);
    await expectDrawn(rootKeys);
  }

  try {
    expect(await readIssueKeys(page.request, wholeBoard)).toEqual(before);
    expect(await readIssueKeys(independent.request, wholeBoard)).toEqual(before);
    expect(await readIssueKeys(page.request, rootsOnly)).toEqual(rootKeys);
    await showRoots();
    await moveWithNeighbours(r0.key, ra.key, async () => {
      await issueRow(page, rb.key).focus();
      await expect(issueRow(page, rb.key)).toBeFocused();
      await page.keyboard.press("Shift+K");
    });
    const afterKeyboard = await readMovedOrder("Shift+K");
    await expectDrawn(movedRoots);

    await page.goto("/issues");
    await expectDrawn(afterKeyboard);
    await moveWithNeighbours(x.key, b2.key, () => dragIssue(page, rb.key, x.key, "AA"));
    expect(await readIssueKeys(independent.request, wholeBoard)).toEqual(before);
    await expectDrawn(before);

    await showRoots();
    await moveWithNeighbours(r0.key, ra.key, () => dragIssue(page, rb.key, ra.key, "AA"));
    await readMovedOrder("drag");
    await expectDrawn(movedRoots);
    expect(writes).toHaveLength(3);
  } finally {
    await info.attach("hidden-order requests and independent reads", {
      body: JSON.stringify({ before, rootKeys, observations, writes }, null, 2),
      contentType: "application/json",
    });
    await independent.close();
  }
});
