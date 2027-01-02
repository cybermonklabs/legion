/** @stack real the server sends live updates after tree writes. */
import { createIssue, patchIssue } from "./api";
import { seedMap } from "./issue-map-seed";
import { childrenSection } from "./issue-page-i";
import { historyPanel } from "./issue-page-m";
import { expectOpenTab } from "./issue-views";
import { pressChord } from "./keyboard";
import { expect, type Page, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";

function childRows(page: Page) {
  return childrenSection(page).locator("[data-child-row]");
}

// SLOW(>=2s): nine issues written through the API and read back, and two pages drawn.
test("the children's section lists the direct children and reads no project-wide list @phone", async ({
  page,
}) => {
  const { a, b, c, r, x } = await seedMap();
  const traffic = await watchLoad(page);
  await page.goto(`/issues/${r.key}/artifacts`);
  await expectNothingLater(page, traffic, () => expectOpenTab(page, "Artifacts"));
  await expect(childrenSection(page)).toHaveCount(0);
  traffic.reset();
  await pressChord(page, "t", "h");
  await expect(page).toHaveURL(new RegExp(`/issues/${r.key}/children$`));
  await expectNothingLater(page, traffic, async () => {
    await expect(childRows(page)).toHaveCount(3);
    for (const child of [a, b, c]) {
      await expect(
        childRows(page).getByRole("link", { name: `${child.key} · ${child.title}`, exact: true })
      ).toHaveAttribute("href", `/issues/${child.key}`);
    }
    await expect(childRows(page).filter({ hasText: b.key })).toContainText("1 of 4 done");
  });
  expect(
    traffic.requests
      .filter(
        ({ method, path }) => method === "GET" && /^\/api\/v1\/issues\?(?:.*&)?project=/.test(path)
      )
      .map(({ path }) => path),
    "project-wide issue reads after t h opened the children's section"
  ).toEqual([]);

  await page.goto(`/issues/${x.key}/children`);
  await expectNothingLater(page, traffic, () =>
    expect(childrenSection(page).getByText("No child issues")).toBeVisible()
  );
  await expect(childRows(page)).toHaveCount(0);
});

// SLOW(>=2s): seed the tree, then wait for the live child event before t h returns to the section.
test("a first child appears in the children's section after arriving while the section is hidden", async ({
  page,
}) => {
  const { x } = await seedMap();
  const traffic = await watchLoad(page);
  await page.goto(`/issues/${x.key}/children`);
  await expect(childrenSection(page).getByText("No child issues")).toBeVisible();
  await pressChord(page, "t", "v");
  await expect(page).toHaveURL(new RegExp(`/issues/${x.key}/activity$`));
  await expect(historyPanel(page).getByRole("list", { name: "Issue activity" })).toBeVisible();
  await expect(childrenSection(page)).toHaveCount(0);
  const child = await createIssue({
    force: true,
    parent: x.key,
    project: "MAP",
    title: "First child",
  });
  await expectNothingLater(page, traffic, () => expect(childRows(page)).toContainText(child.key));
  await pressChord(page, "t", "h");
  await expect(page).toHaveURL(new RegExp(`/issues/${x.key}/children$`));
  await expectNothingLater(page, traffic, () =>
    expect(
      childRows(page).getByRole("link", { name: `${child.key} · ${child.title}` })
    ).toBeVisible()
  );
});

// SLOW(>=2s): seed the tree, then wait for the live reparenting event.
test("reparenting a subtree updates the old parent's child list without a reload", async ({
  page,
}) => {
  const { b, b2, r, x } = await seedMap();
  await page.goto(`/issues/${r.key}/children`);
  const branch = childRows(page).filter({ hasText: `${b.key} · ${b.title}` });
  await expect(branch).toContainText("1 of 4 done");
  await page.evaluate(() => {
    Object.assign(window, { childrenPageSentinel: "same document" });
  });
  await patchIssue(b2.key, { parent: x.key });
  await expect(branch).toContainText("1 of 2 done");
  expect(await page.evaluate(() => Reflect.get(window, "childrenPageSentinel"))).toBe(
    "same document"
  );
});
