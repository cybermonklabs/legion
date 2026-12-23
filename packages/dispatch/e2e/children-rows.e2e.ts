/** @stack real blocker statuses and expanded children come from the issue read. */
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { expect, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";

for (const newPage of [false, true]) {
  test(`Children draws one row per child, opens a child, and requests no map on the ${newPage ? "new" : "current"} page @phone`, async ({
    page,
  }, testInfo) => {
    await createProject({ key: "CORE", name: "Core" });
    await createProject({ key: "OTHER", name: "Another project" });
    const parent = await createIssue({ project: "CORE", title: "Parent issue" });
    const open = await createIssue({ project: "OTHER", title: "Open blocker" });
    const done = await createIssue({ project: "CORE", title: "Finished blocker" });
    const child = await createIssue({
      blocked_by: [done.key, open.key],
      parent: parent.key,
      project: "CORE",
      title: "Direct child",
    });
    const grandchild = await createIssue({
      parent: child.key,
      project: "CORE",
      title: "Grandchild issue",
    });
    await patchIssue(child.key, { status: "todo" });
    await patchIssue(open.key, { status: "in_progress" });
    await patchIssue(done.key, { status: "done" });
    expect((await getIssue(parent.key)).children).toMatchObject([
      {
        blockers: [
          { key: done.key, status: "done" },
          { key: open.key, status: "in_progress" },
        ],
        key: child.key,
        status: "todo",
        subtree_total: 2,
      },
    ]);
    if (newPage) {
      await page.goto("/settings");
      await page
        .getByRole("region", { name: "Preview" })
        .getByRole("checkbox", { name: "New issue page", exact: true })
        .check();
    }
    const traffic = await watchLoad(page);
    const chunks: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (/^\/assets\/IssueMap-[\w-]+\.js$/.test(path)) chunks.push(path);
    });
    await page.goto(`/issues/${parent.key}/children`);
    const childRow = page
      .locator(newPage ? "[data-node-row]" : "#issue-children-panel li")
      .filter({ hasText: child.title });
    await expectNothingLater(page, traffic, () => expect(childRow).toHaveCount(1));
    expect(traffic.requests.filter(({ path }) => /\/issues\/[^/]+\/map$/.test(path))).toEqual([]);
    expect(chunks).toEqual([]);
    const blocker = childRow.getByRole("link", { name: new RegExp(open.key) });
    await expect(blocker).toHaveAttribute("href", `/issues/${open.key}`);
    await expect(childRow).toContainText("In progress");
    await expect(childRow.getByRole("link", { name: new RegExp(done.key) })).toHaveCount(0);
    await expect(page.getByRole("link", { name: new RegExp(grandchild.title) })).toHaveCount(0);
    const expand = childRow.getByRole("button", { name: `Show the children of ${child.key}` });
    await expect(expand).toHaveAttribute("aria-expanded", "false");
    await expand.click();
    await expect(
      childRow.getByRole("button", { name: `Hide the children of ${child.key}` })
    ).toHaveAttribute("aria-expanded", "true");
    await expect(childRow.getByRole("link", { name: new RegExp(grandchild.title) })).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("children-expanded.png") });
  });
}
