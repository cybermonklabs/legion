/** @stack real: write issue pointers through the CLI, then follow their links on both issue pages. */
import { mkdir } from "node:fs/promises";
import { createComment, createIssue, createProject } from "./api";
import { runDispatch } from "./dispatch-cli";
import { openIssueDetails } from "./issue-details";
import { expect, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";

test("issue sidebar links a duplicate and the comment it was filed from only when present @phone", async ({ page }, info) => {
  await createProject({ key: "REL", name: "Relations" });
  const first = await createIssue({ project: "REL", title: "Measure usable width" });
  const second = await createIssue({ project: "REL", title: "Check the reader" });
  const comment = await createComment(first.key, { body: "Check the outside edge.\nDo this twice." });
  const home = info.outputPath("cli");
  await mkdir(home);
  for (const [kind, to] of [
    ["duplicate_of", `dispatch://${first.key}`],
    ["filed_from", `dispatch://${first.key}/comment/${comment.id}`],
  ] as const) {
    const run = await runDispatch([
      "pointer", "--issue", second.key, "--node", `dispatch://${second.key}`,
      "--kind", kind, "--action", "append", "--to", to,
    ], home);
    expect(run.code, run.stderr).toBe(0);
  }
  await page.setViewportSize({ width: info.project.use.hasTouch ? 390 : 1440, height: 900 });
  const traffic = await watchLoad(page);
  for (const suffix of ["", "?issue_page=new"]) {
    await page.goto(`/issues/${first.key}${suffix}`);
    const unlinked = await openIssueDetails(page);
    await expect(unlinked.getByText("Parent", { exact: true })).toBeVisible();
    await expect(unlinked.locator('[data-sidebar-row="Duplicate of"], [data-sidebar-row="Filed from"]')).toHaveCount(0);
    await expectNothingLater(page, traffic, () => expect(unlinked).toBeVisible());
    traffic.reset();
    await page.goto(`/issues/${second.key}${suffix}`);
    const linked = page.locator("[data-issue-sidebar]");
    await expect(linked).toBeVisible();
    const duplicate = linked.locator('[data-sidebar-row="Duplicate of"]');
    const source = linked.locator('[data-sidebar-row="Filed from"]');
    await expect(duplicate.getByRole("link")).toContainText(first.key);
    await expect(duplicate).toContainText(first.title);
    const origin = source.getByRole("link");
    await expect(origin).toHaveText("comment · Check the outside edge.");
    const address = `/issues/${first.key}/comments/${comment.id}`;
    await expectNothingLater(page, traffic, () => expect(origin).toHaveAttribute("href", address));
    const urls = traffic.requests.map(({ path }) => new URL(path, page.url()));
    expect(urls.some(({ pathname }) => pathname === `/api/v1/issues/${second.key}`)).toBe(true);
    expect(urls.length, `${suffix || "Tabs"} first-load API requests`).toBeLessThanOrEqual(40);
    const targets = new Set([`dispatch://${first.key}`, `dispatch://${first.key}/comment/${comment.id}`]);
    expect(urls.filter(({ pathname, searchParams }) =>
      pathname === `/api/v1/comments/${comment.id}` ||
      pathname === "/api/v1/reference-targets" && searchParams.getAll("ref").some((ref) => targets.has(ref))
    )).toEqual([]);
    await origin.click();
    await expect.poll(() => new URL(page.url()).pathname).toBe(address);
    await expect(page.getByText("Do this twice.", { exact: false }).first()).toBeVisible();
    console.log("FILED_FROM", { reader: suffix || "tabs", address });
    await page.goto(`/issues/${second.key}${suffix}`);
    await openIssueDetails(page);
    await duplicate.getByRole("link").click();
    await expect(page.getByRole("heading", { level: 1 })).toHaveText(first.title);
  }
});
