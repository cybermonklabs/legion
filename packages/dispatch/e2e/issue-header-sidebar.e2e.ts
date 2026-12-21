/** @stack real each sidebar control's write, re-read from the server
 *  INFRA-6758 t-header-sidebar's rows on the real stack (plan PR 5 rows 6, 7 and 8, c-fixes row
 *  32's writes, and Verification c-quality's two word-list rows): each control of today's head
 *  and sidebar writes and the server holds what it wrote; a write Dispatch refuses while the
 *  sidebar is folded opens the fold to its row; the head's "⋯" menu sets the parent and copies
 *  the reference; and the new page's head says its two refusals in the page's word list's
 *  sentences. The measurements stand in `issue-header-sidebar.stub.e2e.ts`. */
import { CONTROL_LABELS, STATE_LINES } from "../web/src/features/issue-page/page-words";
import { setLiveSessions } from "./agents";
import {
  claimIssue,
  createIssue,
  createProject,
  getIssue,
  mintAgentToken,
  patchIssue,
} from "./api";
import { recordClipboard } from "./clipboard";
import { listTrigger, pickFromList } from "./filters";
import { issueSidebar, issueSidebarFold, openIssueDetails } from "./issue-details";
import { expect, type Page, test } from "./test";

/** One root issue of a project of its own, which the new page's header draws. */
async function seedRootIssue(): Promise<string> {
  await createProject({ key: "HSW", name: "Header words" });
  return (await createIssue({ project: "HSW", title: "The issue whose writes are refused" })).key;
}

/** The sidebar's row of `label`. */
function row(page: Page, label: string) {
  return issueSidebar(page).locator(`[data-sidebar-row="${label}"]`);
}

// Rows 6, 7 and 8 and c-fixes row 32's writes, one row with a step each, on today's page at 1440
// px, where the sidebar stands beside the body, and at 1024 px, where it folds under the head.
// Controls: break the labels save (row 6); keep the fold closed on a refusal (row 7); drop the
// menu's Set the parent (row 8); draw no editor control in Blocked by (row 32).
test("today's head and sidebar write each control, a refusal opens the fold to its row, and the menu sets the parent and copies the reference @pr", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "HSX", name: "Header writes" });
  const parent = await createIssue({ project: "HSX", title: "The parent it moves under" });
  const issue = await createIssue({ project: "HSX", title: "The issue each control writes" });
  const blockers = [
    await createIssue({ project: "HSX", title: "The first blocker" }),
    await createIssue({ project: "HSX", title: "The second blocker" }),
    await createIssue({ project: "HSX", title: "The third blocker" }),
  ];
  await patchIssue(issue.key, {
    blocked_by: [blockers[0]?.key ?? "", blockers[1]?.key ?? ""],
    external_links: [
      { kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" },
      { kind: "github_pr", url: "https://github.com/acme/widgets/pull/8" },
    ],
  });
  const token = await mintAgentToken("header-sidebar-e2e", "alice");
  await setLiveSessions([{ session_id: "header-sidebar-session", title: "Implementer" }]);
  await claimIssue(issue.key, {
    actor: {
      id: "header-sidebar-session",
      kind: "session",
      origin: { session_title: "Implementer" },
    },
    as: "agent",
    token,
  });
  const copied = await recordClipboard(page);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${issue.key}`);
  const head = page.getByTestId("issue-header");
  await expect(head.getByRole("heading", { level: 1 })).toHaveText(issue.title);
  await openIssueDetails(page);

  await test.step("row 6: each control of the head and the sidebar writes", async () => {
    await pickFromList(listTrigger(head, /^Status/), "Todo");
    await expect.poll(async () => (await getIssue(issue.key)).status).toBe("todo");
    await pickFromList(listTrigger(page, `Priority of ${issue.key}`), /^P1/);
    await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(1);

    // The Labels group names the property itself, so it draws no row label of its own.
    await issueSidebar(page).getByRole("button", { exact: true, name: "Edit labels" }).click();
    const search = page.getByRole("combobox", { name: "Search or create label" });
    await search.fill("frontend");
    await search.press("Enter");
    await page.keyboard.press("Escape");
    await expect.poll(async () => (await getIssue(issue.key)).labels).toEqual(["frontend"]);

    const due = row(page, "Due date").getByLabel(`Due date of ${issue.key}`, { exact: true });
    if (!(await due.isVisible())) await row(page, "Due date").getByRole("button").first().click();
    await due.fill("2026-12-31");
    await due.press("Enter");
    await expect.poll(async () => (await getIssue(issue.key)).due_date).toBe("2026-12-31");

    await page.getByLabel(`Repository of ${issue.key}`).click();
    await page.getByRole("combobox", { name: "Search repositories" }).fill("acme/gadgets");
    await page
      .getByRole("listbox", { name: `Repository of ${issue.key} options` })
      .getByRole("option", { exact: true, name: 'Use "acme/gadgets"' })
      .click();
    await expect.poll(async () => (await getIssue(issue.key)).repo).toBe("acme/gadgets");

    await row(page, "Parent").getByRole("button", { name: "None, set parent issue" }).click();
    await page.locator("#issue-parent").fill(parent.key);
    await page.getByRole("button", { name: "Save parent" }).click();
    await expect.poll(async () => (await getIssue(issue.key)).parent).toBe(parent.key);

    await page.getByRole("button", { name: "Messages default to no route" }).click();
    await page.getByLabel("Message route").fill("role:legion-controller-core");
    await page.getByRole("button", { name: "Save route" }).click();
    await expect
      .poll(async () => (await getIssue(issue.key)).route)
      .toBe("role:legion-controller-core");

    await row(page, "Claimed by")
      .getByRole("button", { name: `Release the claim on ${issue.key}` })
      .click();
    await expect.poll(async () => (await getIssue(issue.key)).claim).toBeNull();
  });

  await test.step("row 10, c-fixes row 32: the Blocked by editor adds, removes and refuses", async () => {
    const blockedBy = row(page, "Blocked by");
    const editor = () =>
      blockedBy.getByRole("button", { name: `Edit issues ${issue.key} waits on` });
    const box = blockedBy.getByRole("textbox");
    const save = async (keys: string) => {
      await editor().click();
      await box.fill(keys);
      await box.press("Enter");
    };
    const keys = blockers.map((blocker) => blocker.key);
    await save(keys.join(" "));
    await expect.poll(async () => (await getIssue(issue.key)).blocked_by).toEqual(keys);
    await expect(
      blockedBy.locator(`a[href="/issues/${keys[2]}"]`).locator("xpath=..")
    ).toContainText("The third blocker");
    await save(`${keys[0]} ${keys[2]}`);
    await expect
      .poll(async () => (await getIssue(issue.key)).blocked_by)
      .toEqual([keys[0], keys[2]]);
    await expect(blockedBy.locator(`a[href="/issues/${keys[1]}"]`)).toHaveCount(0);
    await editor().click();
    await box.fill(`${keys[0]} HSX-999`);
    await box.press("Enter");
    await expect(blockedBy.getByRole("alert")).toBeVisible();
    await expect(box).toHaveValue(`${keys[0]} HSX-999`);
    await page.keyboard.press("Escape");
  });

  await test.step("row 7: a refused write opens the fold to its row", async () => {
    await page.setViewportSize({ height: 900, width: 1024 });
    const fold = issueSidebarFold(page);
    await expect(fold).toBeVisible();
    await openIssueDetails(page);
    // The refusal is held until the reader has folded the sidebar over the row it comes back to.
    const { promise: held, resolve: release } = Promise.withResolvers<void>();
    await page.route(`**/api/v1/issues/${issue.key}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.continue();
      await held;
      await route.fulfill({
        json: { code: "INVALID_ISSUE", error: "repo zed/elsewhere is not allowed" },
        status: 400,
      });
    });
    await page.getByLabel(`Repository of ${issue.key}`).click();
    await page.getByRole("combobox", { name: "Search repositories" }).fill("zed/elsewhere");
    await page
      .getByRole("listbox", { name: `Repository of ${issue.key} options` })
      .getByRole("option", { exact: true, name: 'Use "zed/elsewhere"' })
      .click();
    await fold.click();
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    release();
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expect(row(page, "Repository").getByRole("alert")).toContainText(
      "repo zed/elsewhere is not allowed"
    );
    await expect(row(page, "Repository").getByRole("alert")).toBeInViewport();
    await page.unroute(`**/api/v1/issues/${issue.key}`);
  });

  await test.step("+N more opens the folded sidebar and scrolls to Code", async () => {
    const fold = issueSidebarFold(page);
    await fold.click();
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await head.getByRole("link", { name: "+1 more" }).click();
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expect(page.locator("#issue-sidebar-code")).toBeInViewport();
  });

  await test.step("row 8: the head menu sets the parent and copies the reference", async () => {
    await page.setViewportSize({ height: 900, width: 1440 });
    await head.getByRole("button", { name: "More" }).click();
    await page
      .locator("[data-issue-more-menu]")
      .getByRole("button", { name: /^Copy reference/ })
      .click();
    await expect.poll(copied).toContain(`dispatch://${issue.key}`);
    // Copy reference keeps the menu open (its button says it copied); a press of "⋯" then would
    // close it, so the menu is opened only where it is closed.
    const menu = page.locator("[data-issue-more-menu]");
    if (!(await menu.isVisible())) await head.getByRole("button", { name: "More" }).click();
    await menu.getByRole("button", { name: "Set the parent" }).click();
    const parentBox = page.locator("#issue-parent");
    await expect(parentBox).toBeFocused();
    await parentBox.fill("");
    await page.getByRole("button", { name: "Save parent" }).click();
    await expect.poll(async () => (await getIssue(issue.key)).parent).toBeNull();
  });
});

// Verification c-quality's two word-list rows: each refusal the head says is its entry of the
// page's word list (`STATE_LINES`), so a word list that changes the sentence changes what the
// head says. Their control sets each entry to a test value in the build and restores the
// hard-coded sentence of `issue-page/IssueHeader.tsx` at 6cc7414f; the row fails there.
test("the header failure to pin draws the word list sentence", async ({ page }) => {
  const key = await seedRootIssue();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.route(`**/api/v1/me/issues/${key}/state`, (route) =>
    route.request().method() === "PUT"
      ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
      : route.continue()
  );
  await page.goto(`/issues/${key}?issue_page=new`);
  await page.getByRole("button", { name: CONTROL_LABELS.issue_actions }).first().click();
  await page.locator('button[data-issue-action="pin"]').first().click();
  await expect(page.getByText(STATE_LINES.header_pin_failed, { exact: true })).toBeVisible();
});

test("the header failure to update the issue draws the word list sentence", async ({ page }) => {
  const key = await seedRootIssue();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.route(`**/api/v1/issues/${key}`, (route) =>
    route.request().method() === "PATCH"
      ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
      : route.continue()
  );
  await page.goto(`/issues/${key}?issue_page=new`);
  // A title's write, which the header says refused in its own line; a status pick alone rolls
  // back in its control instead.
  await page.getByRole("button", { name: CONTROL_LABELS.edit_title }).first().click();
  const title = page.getByRole("textbox", { name: "Issue title" });
  await title.fill("A title the server refuses");
  await title.press("Enter");
  await expect(page.getByText(STATE_LINES.header_update_failed, { exact: true })).toBeVisible();
});
