/** @stack real: persist and re-read the issue fields, then check both readers at the sidebar boundaries. */
import { getUnsubscribeCalls, setInterests, setLiveSessions } from "./agents";
import {
  claimIssue,
  createIssue,
  createProject,
  getIssue,
  mintAgentToken,
  patchIssue,
  requestApproval,
} from "./api";
import { recordClipboard } from "./clipboard";
import { designFindings, expectFieldRow } from "./design-audits";
import { listTrigger, pickFromList } from "./filters";
import { issueSidebar, issueSidebarFold, openIssueProperties } from "./issue-details";
import { modKey } from "./keyboard-palette";
import { expect, type Page, test } from "./test";
import { assertWhole } from "./unclipped";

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
test("today's head and sidebar write each control, a refusal opens the fold to its row, and the menu sets the parent and copies the reference", async ({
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
  await openIssueProperties(page);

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
    await openIssueProperties(page);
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
    // Copy keeps the menu open for the next action.
    const menu = page.locator("[data-issue-more-menu]");
    await menu.getByRole("button", { name: "Set the parent" }).click();
    const parentBox = page.locator("#issue-parent");
    await expect(parentBox).toBeFocused();
    await parentBox.fill("");
    await page.getByRole("button", { name: "Save parent" }).click();
    await expect.poll(async () => (await getIssue(issue.key)).parent).toBeNull();
  });
});

for (const reader of ["tabs", "outline"] as const) {
  test(`${reader}: the header failure to pin draws the word list sentence`, async ({ page }) => {
    const key = await seedRootIssue();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.route(`**/api/v1/me/issues/${key}/state`, (route) =>
      route.request().method() === "PUT"
        ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
        : route.continue()
    );
    await page.goto(`/issues/${key}${reader === "outline" ? "?issue_page=new" : ""}`);
    const header = page.getByTestId("issue-header");
    if (reader === "outline") {
      await header.getByRole("button", { name: "Issue actions", exact: true }).click();
      await header.locator('button[data-issue-action="pin"]').click();
    } else {
      await header.getByRole("button", { name: "Pin issue", exact: true }).click();
    }
    const alert = header.getByRole("alert");
    await expect(alert.locator("p")).toHaveText(process.env.SIDEBAR_PIN_WORDS ?? /could not.*pin/i);
    await expect(alert.getByRole("button", { name: "Retry" })).toBeEnabled();
  });

  test(`${reader}: the header failure to update the issue draws the word list sentence`, async ({ page }) => {
    const key = await seedRootIssue();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.route(`**/api/v1/issues/${key}`, (route) =>
      route.request().method() === "PATCH"
        ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
        : route.continue()
    );
    await page.goto(`/issues/${key}${reader === "outline" ? "?issue_page=new" : ""}`);
    const header = page.getByTestId("issue-header");
    await header.getByRole("button", { name: "Edit title", exact: true }).click();
    const title = header.getByRole("textbox", { name: "Issue title" });
    await title.fill("A title the server refuses");
    await title.press("Enter");
    const alert = header.getByRole("alert");
    await expect(alert.locator("p")).toHaveText(process.env.SIDEBAR_UPDATE_WORDS ?? /could not.*update.*issue/i);
    await expect(alert.getByRole("button", { name: "Retry" })).toBeEnabled();
  });
}

test("the Code sidebar shows the whole repository label on both readers @phone", async ({ page }, info) => {
  await createProject({ key: "SID", name: "Sidebars" });
  const title = "A reader sees the whole issue title and the last word even on a narrow phone";
  const issue = await createIssue({ project: "SID", title });
  const sidebarKey = (await modKey(page)) === "Meta" ? "⇧+M" : "Shift+M";
  for (const reader of ["tabs", "outline"]) {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/issues/${issue.key}${reader === "outline" ? "?issue_page=new" : ""}`);
    await expect(page.locator("[data-issue-page]")).toHaveCount(reader === "outline" ? 1 : 0);
    const header = page.getByTestId("issue-header");
    await expect(header.getByRole("heading", { level: 1 })).toHaveText(title);
    const heading = header.getByRole("heading", { level: 1 });
    await assertWhole(heading);
    expect(await heading.evaluate((node) => {
      const range = document.createRange();
      range.selectNodeContents(node);
      const rect = node.getBoundingClientRect();
      const lines = Array.from(range.getClientRects());
      return lines.length > 1 && lines.every((line) => line.left >= rect.left - 1 && line.right <= rect.right + 1 && line.bottom <= rect.bottom + 1);
    }), "all lines of the title must fit").toBe(true);
    await expect(header.getByRole("button", { name: "Edit title", exact: true })).toHaveCount(1);
    await expect(page.getByRole("button", { name: "Details", exact: true })).toHaveCount(0);
    const sidebar = issueSidebar(page);
    await expect(sidebar).toHaveCount(1);
    await expect(page.locator("[data-issue-references]")).toHaveCount(1);
    const review = sidebar.getByTestId("issue-review");
    await expect(review).toContainText("Not requested");
    await expect(review.locator("[data-approval-loading]")).toHaveCount(0);
    const code = sidebar.getByRole("region", { name: "Code", exact: true });
    const marker = code.locator("button").filter({ hasText: /^No repository$/ });
    await expect(marker).toHaveCount(1);
    await marker.scrollIntoViewIfNeeded();
    await page.evaluate(() => document.fonts.ready);
    const read = () => marker.evaluate((button) => {
      const walker = document.createTreeWalker(button, NodeFilter.SHOW_TEXT);
      const range = document.createRange();
      for (let text = walker.nextNode(); text; text = walker.nextNode()) {
        if (text.nodeValue?.trim() !== "No repository") continue;
        range.selectNodeContents(text);
        const words = Array.from(range.getClientRects());
        const element = text.parentElement;
        if (!element || words.length === 0) throw new Error("No visible repository text");
        let clipped = words.some((rect) => rect.left < 0 || rect.right > innerWidth || rect.width <= 0);
        for (let box: HTMLElement | null = element; box; box = box.parentElement) {
          const edge = box.getBoundingClientRect();
          const style = getComputedStyle(box);
          if (style.overflowX !== "visible" || box === button) {
            clipped ||= words.some((rect) => rect.left < edge.left - 1 || rect.right > edge.right + 1);
          }
          if (style.overflowY !== "visible" || box === button) {
            clipped ||= words.some((rect) => rect.top < edge.top - 1 || rect.bottom > edge.bottom + 1);
          }
        }
        return { width: innerWidth, client: element.clientWidth, scroll: element.scrollWidth, clipped };
      }
      throw new Error("No repository text in the Code control");
    });
    const fault = await page.addStyleTag({ content: '[data-sidebar-group="Code"] button { width: 44px !important; max-width:44px !important; white-space:nowrap !important; height:28px !important; overflow:hidden !important }' });
    await expect.poll(async () => (await read()).clipped, "a cut repository label must fail").toBe(true);
    await fault.evaluate((node) => { node.parentNode?.removeChild(node); });
    const measured = await read();
    console.log("CODE_LABEL", reader, JSON.stringify(measured));
    await page.screenshot({ path: info.outputPath(`${reader}-390-code.png`) });
    expect(measured.width).toBe(390);
    expect(measured.client).toBeGreaterThan(0);
    expect(measured.scroll).toBeLessThanOrEqual(measured.client);
    expect(measured.clipped, "the Code control clips No repository").toBe(false);
    for (const width of [390, 760, 761, 1024, 1279, 1280, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      const folds = width > 760 && width < 1280;
      await expect(issueSidebarFold(page)).toHaveCount(folds ? 1 : 0);
      await page.keyboard.press("Shift+Slash");
      const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
      await expect(help).toBeVisible();
      const shortcut = help.locator("li").filter({ hasText: "Open or close issue properties" });
      const enabled = help.locator('li[data-enabled="true"]').filter({ hasText: "Open or close issue properties" });
      await expect(enabled).toHaveCount(width < 1280 ? 1 : 0);
      if (width < 1280) await expect(shortcut.locator("kbd")).toHaveText(sidebarKey);
      await page.keyboard.press("Escape");
      await expect(help).toHaveCount(0);
      if (folds) await expect(issueSidebarFold(page)).toHaveAttribute("aria-expanded", "false");
      await page.keyboard.press("Shift+M");
      if (width <= 760) {
        await expect(code).toBeHidden();
        await expect(page.getByRole("dialog", { name: "Details" })).toHaveCount(0);
        await page.keyboard.press("Shift+M");
      }
      await expect(issueSidebarFold(page)).toHaveCount(folds ? 1 : 0);
      if (folds) await expect(issueSidebarFold(page)).toHaveAttribute("aria-expanded", "true");
      await expect(code).toBeVisible();
      const body = reader === "outline" ? page.getByTestId("issue-column") : page.getByRole("tabpanel").first();
      await expect(body).toBeVisible();
      const panel = await sidebar.boundingBox();
      const content = await body.boundingBox();
      if (!panel || !content) throw new Error("Missing properties or issue body");
      if (width <= 760) expect(panel.y).toBeGreaterThanOrEqual(content.y + content.height - 1);
      else if (folds) expect(panel.y + panel.height).toBeLessThanOrEqual(content.y + 1);
      else expect(panel.x).toBeGreaterThanOrEqual(content.x + content.width - 1);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      console.log("SIDEBAR_GEOMETRY", reader, width, { panel, content });
      if ([390, 1024, 1440].includes(width)) {
        await page.screenshot({ fullPage: true, path: info.outputPath(`${reader}-${width}.png`) });
      }
      if (width > 760) await page.keyboard.press("Shift+M");
      if (folds) {
        await expect(issueSidebarFold(page)).toHaveAttribute("aria-expanded", "false");
        await expect(code).toBeHidden();
      } else {
        await expect(code).toBeVisible();
        await expect(issueSidebarFold(page)).toHaveCount(0);
      }
    }
  }
});


test("the sidebar settles approval and lists the subscribed agent on both readers @phone", async ({ page }, info) => {
  await createProject({ key: "SUB", name: "Sidebar review" });
  const issue = await createIssue({ project: "SUB", title: "Check the display", spec: "Read both pages." });
  const session = "e2e-sidebar-agent";
  await setLiveSessions([{ session_id: session, title: "Sidebar reader" }]);
  await setInterests([
    { session_id: session, topics: [`notifications.dispatch.issue.${issue.key}.>`] },
  ]);
  await requestApproval(issue.primary_artifact_id, { summary: "Check the display." }, { login: "bob" });
  for (const reader of ["tabs", "outline"]) {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/issues/${issue.key}${reader === "outline" ? "?issue_page=new" : ""}`);
    const header = page.getByTestId("issue-header");
    await header.getByRole("button", { name: reader === "tabs" ? "More" : "Issue actions", exact: true }).click();
    await page.getByRole("button", { name: /^Agents following 1$/ }).click();
    const agents = page.getByRole("region", { name: "Subscribed agents" });
    await expect(agents.getByText("Sidebar reader", { exact: true })).toBeVisible();
    await agents.getByRole("button", { name: "Unsubscribe" }).click();
    const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
    await expect(dialog).toContainText(issue.key);
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(agents.getByText("Sidebar reader", { exact: true })).toBeVisible();
    const review = issueSidebar(page).getByTestId("issue-review");
    const approve = review.getByRole("button", { name: /^Approve\b/ });
    await review.scrollIntoViewIfNeeded();
    await expect(approve).toBeVisible();
    await expect(review.locator("[data-approval-loading]")).toHaveCount(0);
    await expect(review.getByRole("button", { name: /Request changes/ })).toBeVisible();
    await approve.click({ trial: true });
    await page.screenshot({ path: info.outputPath(`${reader}-approval.png`) });
    console.log("SIDEBAR_REVIEW", reader, await review.innerText());
  }
});

// SLOW(>=2s): hold the second DELETE until the focus handoff, then check the real subscriber list.
test("Retry returns to the same subscriber until the write removes it @webkit", async ({ page }) => {
  await createProject({ key: "RTRY", name: "Retry focus" });
  const issue = await createIssue({ project: "RTRY", title: "Who will receive the next reply" });
  const sessions = [
    { session_id: "e2e-focus-first", title: "First reader" },
    { session_id: "e2e-focus-target", title: "Selected reader" },
  ];
  await setLiveSessions(sessions);
  await setInterests(
    sessions.map(({ session_id }) => ({
      session_id,
      topics: [`notifications.dispatch.issue.${issue.key}.>`],
    }))
  );
  const target = "e2e-focus-target";
  const release = Promise.withResolvers<void>();
  let attempts = 0;
  await page.route(`**/api/v1/issues/${issue.key}/subscribers/${target}`, async (route) => {
    if (route.request().method() !== "DELETE") return route.continue();
    if (++attempts === 1) {
      return route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 });
    }
    await release.promise;
    return route.continue();
  });
  await page.goto(`/issues/${issue.key}`);
  const header = page.getByTestId("issue-header");
  const more = header.getByRole("button", { name: "More", exact: true });
  await more.click();
  await page.getByRole("button", { name: "Agents following 2", exact: true }).click();
  const agents = header.getByRole("region", { name: "Subscribed agents" });
  const row = agents.getByRole("listitem").filter({ hasText: "Selected reader" });
  const opener = row.getByRole("button", { name: "Unsubscribe" });
  await opener.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
  await expect(dialog).toContainText("Selected reader");
  await dialog.getByRole("button", { name: "Confirm" }).press("Enter");
  const retry = header.getByRole("button", { name: "Retry" });
  try {
    await retry.press("Enter");
    await expect.poll(() => attempts).toBe(2);
    await expect(retry).toHaveCount(0);
    await expect(opener).toBeFocused();
  } finally {
    release.resolve();
  }
  await expect(row).toHaveCount(0);
  await expect(more).toBeFocused();
  await expect(agents.getByText("First reader", { exact: true })).toBeVisible();
  const calls = (await getUnsubscribeCalls()).filter((call) => call.session_id === target);
  expect(calls).toHaveLength(1);
  expect(attempts).toBe(2);
});

// SLOW(>=2s): check both readers and re-read the title after the real save.
// WebKit covers native title textarea focus and cancel/save keyboard handling.
test("the title is the only edit target and returns focus on cancel and save @phone @webkit", async ({
  page,
}, info) => {
  await createProject({ key: "PEN", name: "Title editing" });
  for (const reader of ["tabs", "outline"]) {
    const title = `The ${reader} reader shows the whole title with its last word on a narrow screen`;
    const issue = await createIssue({ project: "PEN", title });
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/issues/${issue.key}${reader === "outline" ? "?issue_page=new" : ""}`);
    const header = page.getByTestId("issue-header");
    const heading = header.getByRole("heading", { level: 1 });
    const edit = header.getByRole("button", { exact: true, name: "Edit title" });
    const field = header.getByRole("textbox", { name: "Issue title" });
    await expect(heading).toHaveText(title);
    await expect(page.locator("[data-issue-page]")).toHaveCount(reader === "outline" ? 1 : 0);
    await expect(edit).toHaveCount(1);
    await expect(edit).toHaveAccessibleDescription(title);
    await expect(heading).toHaveAccessibleName(title);
    await expect(edit.locator("svg, img, kbd")).toHaveCount(0);
    await expect(edit).toHaveText("");
    for (const width of [390, 1024, 1440]) {
      await page.setViewportSize({ width, height: 844 });
      await edit.scrollIntoViewIfNeeded();
      await page.evaluate(() => document.fonts.ready);
      const fault = await page.addStyleTag({
        content: '[aria-label="Edit title"] { height: 40px !important }',
      });
      expect(await designFindings(page, edit, "controls")).toEqual([
        expect.stringContaining("40 px"),
      ]);
      await fault.evaluate((style) => style.parentNode?.removeChild(style));
      expect(await designFindings(page, edit, "controls")).toEqual([]);
      if (info.project.use.hasTouch) await expectFieldRow(edit);
      await assertWhole(heading);
      await expect(edit).toBeInViewport({ ratio: 1 });
      const target = await edit.boundingBox();
      const label = await heading.boundingBox();
      if (!target || !label) throw new Error("The title has no edit target");
      expect(target.x).toBeGreaterThanOrEqual(label.x);
      expect(target.x + target.width).toBeLessThanOrEqual(label.x + label.width + 1);
      expect(target.width).toBeGreaterThanOrEqual(label.width - 12);
      await expect(header.locator("kbd:visible")).toHaveCount(0);
      await page.screenshot({ path: info.outputPath(`${reader}-${width}-title.png`) });
    }
    await page.setViewportSize({ width: 390, height: 844 });
    if (info.project.use.hasTouch) await edit.tap();
    else await edit.click();
    await expect(field).toBeFocused();
    await field.fill("Discard this change");
    await field.press("Escape");
    await expect(edit).toBeFocused();
    await expect(heading).toHaveText(title);
    await edit.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await expect(edit).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(field).toBeFocused();
    await expect(field).toHaveValue(title);
    const saved = `Saved on ${reader}`;
    await field.fill(saved);
    await field.press("Enter");
    await expect(edit).toBeFocused();
    await expect(heading).toHaveText(saved);
    await expect.poll(async () => (await getIssue(issue.key)).title).toBe(saved);
    await expect(edit).toBeFocused();
    await edit.press("Space");
    await expect(field).toBeFocused();
    await field.press("Escape");
    await expect(edit).toBeFocused();
    await heading.click();
    await expect(field).toBeFocused();
    await field.press("Escape");
    await expect(edit).toBeFocused();
    console.log("TITLE_RETURN", reader, saved);
  }
});

// SLOW(>=2s): edit every line of the rendered title on both readers and three widths.
// WebKit covers focus in a native textarea opened from a wrapped title.
test("each line of a wrapped title opens the editor and shares its focus ring @phone @webkit", async ({
  page,
}, info) => {
  await createProject({ key: "WRAP", name: "Wrapped titles" });
  for (const reader of ["tabs", "outline"]) {
    const issue = await createIssue({ project: "WRAP", title: "Release plan" });
    const address = `/issues/${issue.key}${reader === "outline" ? "?issue_page=new" : ""}`;
    const header = page.getByTestId("issue-header");
    const heading = header.getByRole("heading", { level: 1 });
    const edit = header.getByRole("button", { name: "Edit title", exact: true });
    const field = header.getByRole("textbox", { name: "Issue title" });
    await page.goto(address);
    await expect(heading).toHaveAccessibleName("Release plan");
    for (const width of [390, 1024, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      await page.evaluate(() => document.fonts.ready);
      const title = await heading.evaluate((node) => {
        const label = node.querySelector("span");
        if (label === null) throw new Error("The title has no painted label");
        const previous = label.textContent;
        const range = document.createRange();
        const words = "Verify the release window and preserve the selected discussion during a change of reader. ".repeat(12).trim().split(" ");
        try {
          let text = "";
          for (const word of words) {
            text = text === "" ? word : `${text} ${word}`;
            label.textContent = text;
            range.selectNodeContents(label);
            const lines = new Set(Array.from(range.getClientRects(), (rect) => rect.top));
            if (lines.size === 3) return text;
          }
          throw new Error("The seed could not produce a three-line title");
        } finally {
          label.textContent = previous;
        }
      });
      await patchIssue(issue.key, { title });
      await page.goto(address);
      await expect(heading).toHaveAccessibleName(title);
      await expect(edit).toHaveAccessibleDescription(title);
      await expect(page.locator("[data-issue-page]")).toHaveCount(reader === "outline" ? 1 : 0);
      await page.evaluate(() => document.fonts.ready);
      await edit.scrollIntoViewIfNeeded();
      await edit.press("Shift+Tab");
      await page.keyboard.press("Tab");
      await expect(edit).toBeFocused();
      await page.screenshot({ path: info.outputPath(`${reader}-${width}-focused.png`) });
      const lines = await heading.evaluate((node) => {
        const span = node.querySelector("span");
        const button = node.querySelector("button");
        if (!span || !button) throw new Error("Missing heading text or edit button");
        const range = document.createRange();
        range.selectNodeContents(span);
        const ring = getComputedStyle(button, "::after");
        const widestByLine = new Map<number, DOMRect>();
        for (const rect of range.getClientRects()) {
          if (rect.width > (widestByLine.get(rect.top)?.width ?? 0)) {
            widestByLine.set(rect.top, rect);
          }
        }
        const rects = [...widestByLine.values()].sort((a, b) => a.top - b.top);
        return {
          focus: ring.boxShadow,
          height: Number.parseFloat(ring.height),
          textHeight: (rects.at(-1)?.bottom ?? 0) - (rects[0]?.top ?? 0),
          hits: rects.map((rect) => {
            const x = rect.left + rect.width / 2;
            const y = rect.top + rect.height / 2;
            return { x, y, hit: document.elementFromPoint(x, y) === button };
          }),
        };
      });
      expect(lines.hits.length, "the fixture wraps the title").toBeGreaterThanOrEqual(2);
      expect(lines.hits.length).toBeLessThanOrEqual(4);
      if (info.project.use.hasTouch) await expectFieldRow(edit);
      expect(lines.hits[0]?.hit, "the first painted line opens the title editor").toBe(true);
      expect(lines.hits.filter(({ hit }) => hit)).toHaveLength(lines.hits.length);
      expect(lines.focus, "keyboard focus is visible around the title").not.toBe("none");
      expect(lines.height, "the focus indicator spans all title lines").toBeGreaterThanOrEqual(lines.textHeight);
      if (width === 1440 && !info.project.use.hasTouch) {
        await heading.hover();
        await expect(heading).toHaveCSS("outline-style", "solid");
        await page.screenshot({ path: info.outputPath(`${reader}-${width}-hover.png`) });
      }
      for (const { x, y } of lines.hits) {
        if (info.project.use.hasTouch) await page.touchscreen.tap(x, y);
        else await page.mouse.click(x, y);
        await expect(field).toBeFocused();
        await expect(field).toHaveValue(title);
        await field.press("Escape");
        await expect(edit).toBeFocused();
      }
      console.log("WRAPPED_TITLE", reader, width, JSON.stringify(lines));
    }
  }
});
