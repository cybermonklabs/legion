/** @stack real the server sends live updates after tree writes. */
import { createIssue, patchIssue } from "./api";
import { seedMap } from "./issue-map-seed";
import { expect, type Page, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";

function childrenPanel(page: Page) {
  return page.locator("#issue-children-panel");
}

function childRows(page: Page) {
  return childrenPanel(page).locator(":scope > ul > li");
}

function watchMap(page: Page): string[] {
  const requests: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (/\/issues\/[^/]+\/map$|^\/assets\/IssueMap-[\w-]+\.js$/.test(path)) requests.push(path);
  });
  return requests;
}

// SLOW(>=2s): nine issues written through the API and read back, and two pages drawn.
test("Children lists the same direct children without loading a map @phone", async ({ page }) => {
  const { a, b, c, r, x } = await seedMap();
  const traffic = await watchLoad(page);
  const mapRequests = watchMap(page);
  await page.goto(`/issues/${r.key}/activity`);
  await expectNothingLater(page, traffic, () =>
    expect(page.getByRole("list", { name: "Issue activity" })).toBeVisible()
  );
  traffic.reset();
  await page.getByRole("tab", { name: "Children", exact: true }).click();
  await expectNothingLater(page, traffic, async () => {
    await expect(childRows(page)).toHaveCount(3);
    for (const child of [a, b, c]) {
      await expect(
        childRows(page).getByRole("link", { name: `${child.key} · ${child.title}`, exact: true })
      ).toHaveAttribute("href", `/issues/${child.key}`);
    }
    await expect(childRows(page).filter({ hasText: b.key })).toContainText("1/4 done");
  });
  await expect(childrenPanel(page).getByTestId("issue-map")).toHaveCount(0);
  expect(mapRequests).toEqual([]);
  expect(
    traffic.requests
      .filter(
        ({ method, path }) =>
          method === "GET" && /^\/api\/v[12]\/issues\?(?:.*&)?project=/.test(path)
      )
      .map(({ path }) => path),
    "project-wide issue reads after opening the Children tab"
  ).toEqual([]);

  await page.goto(`/issues/${x.key}/children`);
  await expectNothingLater(page, traffic, () =>
    expect(childrenPanel(page).getByText("No child issues")).toBeVisible()
  );
  await expect(childRows(page)).toHaveCount(0);
  expect(mapRequests).toEqual([]);
});

// SLOW(>=2s): seed the tree, then wait for the live child event before reopening the tab.
test("a first child appears in the list after arriving while Children is hidden", async ({
  page,
}) => {
  const { x } = await seedMap();
  const traffic = await watchLoad(page);
  const mapRequests = watchMap(page);
  await page.goto(`/issues/${x.key}/children`);
  await expect(childrenPanel(page).getByText("No child issues")).toBeVisible();
  await page.getByRole("tab", { name: "Activity", exact: true }).click();
  await expect(page.getByRole("list", { name: "Issue activity" })).toBeVisible();
  const child = await createIssue({
    force: true,
    parent: x.key,
    project: "MAP",
    title: "First child",
  });
  await expectNothingLater(page, traffic, () => expect(childRows(page)).toContainText(child.key));
  expect(mapRequests).toEqual([]);
  await page.getByRole("tab", { name: "Children", exact: true }).click();
  await expectNothingLater(page, traffic, () =>
    expect(
      childRows(page).getByRole("link", { name: `${child.key} · ${child.title}` })
    ).toBeVisible()
  );
  await expect(childrenPanel(page).getByTestId("issue-map")).toHaveCount(0);
  expect(mapRequests).toEqual([]);
});

// SLOW(>=2s): seed the tree, then wait for the live reparenting event.
test("reparenting a subtree updates the old parent's child list without a reload", async ({
  page,
}) => {
  const { b, b2, r, x } = await seedMap();
  await page.goto(`/issues/${r.key}/children`);
  const branch = childRows(page).filter({ hasText: `${b.key} · ${b.title}` });
  await expect(branch).toContainText("1/4 done");
  await page.evaluate(() => {
    Object.assign(window, { childrenPageSentinel: "same document" });
  });
  await patchIssue(b2.key, { parent: x.key });
  await expect(branch).toContainText("1/2 done");
  expect(await page.evaluate(() => Reflect.get(window, "childrenPageSentinel"))).toBe(
    "same document"
  );
});
