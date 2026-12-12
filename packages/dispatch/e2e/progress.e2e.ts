/** @stack real it asserts the progress the server computes over an issue's children before it opens
 *  a page */
import { createIssue, createProject, getIssue, listIssues, patchIssue } from "./api";
import { openIssueDetails } from "./issue-details";
import { navigateInApp } from "./sends";
import { expect, test } from "./test";
import { asUser } from "./users";

// @pr: The progress surface's only row: the spec's task list and the children count, on the issue page, the list and the board.
test("an issue shows its spec's task list and its children counted, on its page, in the list and on the board @pr", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const root = await createIssue({
    project: "CORE",
    spec: "## Plan\n\n- [x] decide\n- [ ] build\n  - [x] nested done\n- [ ] ship\n",
    title: "Tracked work",
  });
  const first = await createIssue({ parent: root.key, project: "CORE", title: "First child" });
  await createIssue({ parent: root.key, project: "CORE", title: "Second child" });
  await patchIssue(first.key, { status: "done" });
  const plain = await createIssue({ project: "CORE", spec: "Just prose.\n", title: "Plain" });

  // The API, before any screen: the contract the check-in collector reads.
  const read = await getIssue(root.key);
  expect(read.progress).toEqual({
    tasks: { done: 2, total: 4 },
    children: { done: 1, total: 2 },
  });
  const rows = await listIssues("CORE");
  expect(rows.find((row) => row.key === root.key)?.progress).toEqual(read.progress);
  expect(rows.find((row) => row.key === plain.key)?.progress).toEqual({
    tasks: null,
    children: null,
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1280 });
    const shot = async (name: string) => {
      const path = testInfo.outputPath(`progress-${name}-${testInfo.project.name}.png`);
      await page.screenshot({ fullPage: true, path });
      await testInfo.attach(`progress ${name} ${testInfo.project.name}`, {
        contentType: "image/png",
        path,
      });
    };

    await page.goto(`/issues/${root.key}`);
    const sidebar = await openIssueDetails(page);
    await expect(sidebar.locator('[data-sidebar-row="Checklist"] [data-sidebar-tasks]')).toHaveText(
      "2 of 4 items"
    );
    await expect(
      sidebar.locator('[data-sidebar-row="Children"] [data-sidebar-children]')
    ).toHaveText("1 of 2 done");
    await shot("issue");

    await navigateInApp(page, `/issues/${plain.key}`);
    await expect(
      page.getByTestId("issue-header").getByRole("heading", { level: 1, name: "Plain" })
    ).toBeVisible();
    const plainSidebar = await openIssueDetails(page);
    await expect(
      plainSidebar.locator('[data-sidebar-row="Checklist"] [data-sidebar-tasks]')
    ).toHaveCount(0);
    await expect(
      plainSidebar.locator('[data-sidebar-row="Children"] [data-sidebar-children]')
    ).toHaveCount(0);

    await navigateInApp(page, "/projects/CORE/issues");
    const rootRow = page.getByRole("row", { name: `${root.key} Tracked work`, exact: true });
    await expect(rootRow.getByTestId("issue-progress-tasks")).toHaveText("2/4 tasks");
    await expect(rootRow.getByTestId("issue-progress-children")).toHaveText("1/2 children");
    const plainRow = page.getByRole("row", { name: `${plain.key} Plain`, exact: true });
    await expect(plainRow).toBeVisible();
    await expect(plainRow.getByTestId("issue-progress-tasks")).toHaveCount(0);
    await shot("list");

    // The board is one toggle away from the list this row is already on.
    await page.getByRole("button", { name: "Board" }).click();
    const rootCard = page.getByRole("article", { name: `${root.key} Tracked work` });
    await expect(rootCard.getByTestId("issue-progress-tasks")).toHaveText("2/4 tasks");
    await expect(rootCard.getByTestId("issue-progress-children")).toHaveText("1/2 children");
    await shot("board");
  } finally {
    await alice.close();
  }
});
