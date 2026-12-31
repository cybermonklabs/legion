/** @stack real: persist and re-read the issue fields, then check both readers at the sidebar boundaries. */
import { COPY_FALLBACK_ATTRIBUTE } from "../web/src/lib/clipboard";
import { getUnsubscribeCalls, setInterests, setLiveSessions } from "./agents";
import {
  claimIssue,
  createIssue,
  createMessage,
  createProject,
  getIssue,
  mintAgentToken,
  patchIssue,
  requestApproval,
} from "./api";
import { recordClipboard } from "./clipboard";
import { designFindings, expectDesignAudits, expectFieldRow } from "./design-audits";
import { listTrigger, pickFromList } from "./filters";
import { chunkHolding, webDistOf } from "./harness-processes";
import { issueSidebar, issueSidebarFold, openIssueDetails } from "./issue-details";
import { holdClipboard } from "./issue-page-p";
import { expect, type Locator, type Page, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { reportUnsubscribeRequest } from "./unsubscribe-requests";
import { assertPageFits, assertWhole } from "./unclipped";

/** One root issue of a project of its own, which the new page's header draws. */
async function seedRootIssue(): Promise<string> {
  await createProject({ key: "HSW", name: "Header words" });
  return (await createIssue({ project: "HSW", title: "The issue whose writes are refused" })).key;
}

/** The sidebar's row of `label`. */
function row(page: Page, label: string) {
  return issueSidebar(page).locator(`[data-sidebar-row="${label}"]`);
}

async function controlledPopup(opener: Locator): Promise<Locator> {
  const id = await opener.getAttribute("aria-controls");
  if (!id) throw new Error("The header menu trigger has no aria-controls");
  const popup = opener.page().locator(`[id=${JSON.stringify(id)}]`);
  await expect(popup).toHaveCount(1);
  return popup;
}

test("Spec requests the Conversation bundle only after the reader opens Conversation", async ({ page }) => {
  await createProject({ key: "HCR", name: "Issue reader" });
  const issue = await createIssue({ project: "HCR", title: "Read an issue before opening the conversation" });
  const body = "The conversation loaded after its tab opened.";
  await createMessage(issue.key, { body });
  const traffic = await watchLoad(page);
  const chunk = chunkHolding(
    webDistOf("a"),
    "packages/dispatch/web/src/features/conversation/ConversationTab.tsx"
  );
  const requests: string[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === chunk) requests.push(request.url());
  });

  await page.goto(`/issues/${issue.key}/spec`);
  const spec = page.getByRole("tab", { name: "Spec", exact: true });
  await expectNothingLater(page, traffic, () => expect(spec).toHaveAttribute("aria-selected", "true"));
  expect(requests, `requests for ${chunk} while Spec is open`).toHaveLength(0);

  await page.getByRole("tab", { name: "Conversation", exact: true }).click();
  await expect(page.getByText(body, { exact: true })).toBeVisible();
  expect(requests, `requests for ${chunk} after opening Conversation`).toHaveLength(1);
});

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
    await header.getByRole("button", { name: "Pin issue", exact: true }).click();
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
    const editTitle = header.getByRole("button", { name: "Edit title", exact: true });
    await expect(editTitle).toHaveCount(1);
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
      const keepsTitleFocus = width === 390 || width === 1440;
      const details = page.getByRole("dialog", { name: "Details", exact: true });
      await expect(issueSidebarFold(page)).toHaveCount(folds ? 1 : 0);
      await page.keyboard.press("Shift+Slash");
      const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
      await expect(help).toBeVisible();
      await expect(
        help.getByText("Open or close Details", { exact: true }),
        `${reader} at ${width} px shows the retired Details shortcut label`
      ).toHaveCount(0);
      const shortcut = help.locator("li").filter({ hasText: "Open or close issue properties" });
      const enabled = help.locator('li[data-enabled="true"]').filter({ hasText: "Open or close issue properties" });
      await expect(enabled).toHaveCount(width < 1280 ? 1 : 0);
      if (width < 1280) await expect(shortcut).toContainText(/Shift.*M/i);
      await page.keyboard.press("Escape");
      await expect(help).toHaveCount(0);
      if (folds) await expect(issueSidebarFold(page)).toHaveAttribute("aria-expanded", "false");
      if (keepsTitleFocus) {
        await expect(code).toBeVisible();
        await editTitle.focus();
        await expect(editTitle).toBeFocused();
      }
      await page.keyboard.press("Shift+M");
      if (width <= 760) {
        await expect(code).toBeHidden();
        await expect(details).toHaveCount(0);
        if (keepsTitleFocus) await expect(editTitle).toBeFocused();
        await page.keyboard.press("Shift+M");
      }
      await expect(issueSidebarFold(page)).toHaveCount(folds ? 1 : 0);
      if (folds) await expect(issueSidebarFold(page)).toHaveAttribute("aria-expanded", "true");
      await expect(code).toBeVisible();
      if (keepsTitleFocus) {
        await expect(editTitle).toBeFocused();
        await expect(details).toHaveCount(0);
      }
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
        if (width === 1024) {
          const disclosure = issueSidebarFold(page);
          await disclosure.focus();
          await page.keyboard.press("Space");
          await expect(disclosure).toHaveAttribute("aria-expanded", "true");
          await expect(code).toBeVisible();
          await expect(disclosure).toBeFocused();
          await page.keyboard.press("Space");
          await expect(disclosure).toHaveAttribute("aria-expanded", "false");
          await expect(code).toBeHidden();
          await expect(disclosure).toBeFocused();
        }
      } else {
        await expect(code).toBeVisible();
        await expect(issueSidebarFold(page)).toHaveCount(0);
        if (width === 1440) {
          await expect(editTitle).toBeFocused();
          await expect(details).toHaveCount(0);
        }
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
  const copied = await recordClipboard(page);
  for (const reader of ["tabs", "outline"]) {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/issues/${issue.key}${reader === "outline" ? "?issue_page=new" : ""}`);
    const header = page.getByTestId("issue-header");
    const more = header.getByRole("button", {
      name: reader === "tabs" ? "More" : "Issue actions",
      exact: true,
    });
    const popup = await controlledPopup(more);
    await expect(more).toHaveAttribute("aria-expanded", "false");
    await expect(popup).toBeHidden();
    await expect(
      header.getByRole("button", { name: /^Copy reference\b/ }),
      "the copy action only appears inside the open issue menu"
    ).toHaveCount(0);
    expect(await copied()).toEqual([]);
    await more.click();
    await expect(popup).toBeVisible();
    const reference = `dispatch://${issue.key}`;
    await popup.getByRole("button", { name: `Copy reference ${reference}`, exact: true }).click();
    await expect.poll(copied).toEqual([reference]);
    await popup.getByRole("button", { name: "Agents following 1", exact: true }).click();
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

test("Outline keeps Copy reference available when the clipboard falls back @webkit", async ({ page }) => {
  const key = await seedRootIssue();
  const clipboard = await holdClipboard(page);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${key}?issue_page=new`);
  const header = page.getByTestId("issue-header");
  const more = header.getByRole("button", { name: "Issue actions", exact: true });
  const popup = await controlledPopup(more);
  const reference = `dispatch://${key}`;
  await more.press("Enter");
  const copy = popup.getByRole("button", { name: `Copy reference ${reference}`, exact: true });
  await expect(copy).toBeVisible();
  const fallback = await copy.evaluateHandle((button, attribute) => {
    const attempts: { fromCopy: boolean; selected: string }[] = [];
    const tookFocusFromCopy = new WeakSet<HTMLTextAreaElement>();
    document.addEventListener("focusin", (event) => {
      if (event.relatedTarget === button && event.target instanceof HTMLTextAreaElement) {
        tookFocusFromCopy.add(event.target);
      }
    });
    const execCommand = document.execCommand.bind(document);
    document.execCommand = (command, showUI, value) => {
      if (command !== "copy") return execCommand(command, showUI, value);
      const field = document.querySelector<HTMLTextAreaElement>(`body > textarea[${attribute}]`);
      if (field === null) return false;
      // Keep the real selection and focus transfer even in browsers where select() leaves focus alone.
      if (document.activeElement !== field) field.focus({ preventScroll: true });
      attempts.push({
        fromCopy: document.activeElement === field && tookFocusFromCopy.has(field),
        selected: field.value.slice(field.selectionStart, field.selectionEnd),
      });
      return attempts.length === 1;
    };
    return attempts;
  }, COPY_FALLBACK_ATTRIBUTE);

  const proof = { fromCopy: true, selected: reference };
  await test.step("the fallback copies the reference and leaves the menu open", async () => {
    await copy.press("Enter");
    await expect.poll(clipboard.writes).toBe(1);
    await clipboard.refuse();
    await expect.poll(() => fallback.evaluate((attempts) => [...attempts])).toEqual([proof]);
    await expect(more, "the menu closed when focus went to the clipboard textarea").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await expect(popup.getByText("Copied", { exact: true })).toBeVisible();
    await expect(copy).toBeFocused();
    await expect(copy).toBeEnabled();
  });

  await test.step("when the fallback fails, the reference stays visible and selectable", async () => {
    await copy.press("Enter");
    await expect.poll(clipboard.writes).toBe(2);
    await clipboard.refuse();
    await expect.poll(() => fallback.evaluate((attempts) => [...attempts])).toEqual([proof, proof]);
    await expect(more).toHaveAttribute("aria-expanded", "true");
    const selectableReference = popup.getByText(reference, { exact: true });
    await expect(popup.getByText(/^Copy failed - /)).toBeVisible();
    await expect(selectableReference).toBeVisible();
    expect(await selectableReference.evaluate((node) => getComputedStyle(node).userSelect)).toBe(
      "all"
    );
    await expect(copy).toBeFocused();
  });

  const pin = header.getByRole("button", { name: "Pin issue", exact: true });
  await pin.focus();
  await expect(pin).toBeFocused();
  await expect(popup).toBeHidden();

  await more.press("Enter");
  await copy.focus();
  await expect(copy).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(popup).toBeHidden();
  await expect(more).toBeFocused();
});

// SLOW(>=2s): hold the retry until focus returns, then wait for the agent's report.
test("Retry returns to the same subscriber until the agent reports removal @webkit", async ({ page }) => {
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
  const endpoint = `/api/v2/issues/${issue.key}/subscribers/${target}`;
  const release = Promise.withResolvers<void>();
  let attempts = 0;
  await page.route(`**${endpoint}`, async (route) => {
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
  const opener = row.getByRole("button", { name: /^(?:Unsubscribe|Requesting…)$/u });
  await opener.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
  await expect(dialog).toContainText("Selected reader");
  await dialog.getByRole("button", { name: "Confirm" }).press("Enter");
  const retry = header.locator(`[data-unsubscribe-retry="${target}"]`).getByRole("button", {
    name: "Retry",
  });
  await expect.poll(() => attempts).toBe(1);
  await expect(retry).toBeVisible();
  const answer = page.waitForResponse((response) =>
    response.request().method() === "DELETE" && new URL(response.url()).pathname === endpoint
  );
  try {
    await retry.press("Enter");
    await expect.poll(() => attempts).toBe(2);
    await expect(retry).toHaveCount(0);
    await expect(opener).toBeFocused();
  } finally {
    release.resolve();
  }
  const accepted = await answer;
  const code = accepted.ok() ? undefined : (await accepted.json()).code;
  expect(accepted.status(), `The real v2 unsubscribe returned ${code ?? "an answer"}`).toBe(202);
  await expect.poll(async () =>
    (await getUnsubscribeCalls()).filter((call) => call.session_id === target)
  ).toHaveLength(1);
  await expect(row.getByText("Unsubscribe requested", { exact: true })).toBeVisible();
  await expect(opener).toHaveCount(0);
  await reportUnsubscribeRequest(target);
  await expect(row).toHaveCount(0);
  await expect(more).toBeFocused();
  await expect(agents.getByText("First reader", { exact: true })).toBeVisible();
  expect(attempts).toBe(2);
});

async function outlineRowBoxes(controls: readonly Locator[], width: number) {
  const boxes = [];
  for (const control of controls) {
    await expect(control).toBeInViewport({ ratio: 1 });
    const box = await control.boundingBox();
    if (box === null) throw new Error(`An Outline header control is missing at ${width} px`);
    boxes.push(box);
  }
  for (const [index, box] of boxes.entries()) {
    const next = boxes[index + 1];
    if (next === undefined) break;
    expect(box.x + box.width, `Outline controls overlap or are out of order at ${width} px`)
      .toBeLessThanOrEqual(next.x);
    expect(box.y + box.height / 2, `Outline controls wrap at ${width} px`).toBeCloseTo(
      next.y + next.height / 2,
      0
    );
  }
  return boxes;
}

// SLOW(>=2s): render both readers and measure the header and mounted properties at each width.
test("both issue headers and sidebars pass the design audits @phone", async ({ page }, info) => {
  await createProject({ key: "HSD", name: "Header design" });
  const issue = await createIssue({ project: "HSD", title: "The issue under design review" });
  const header = '[data-testid="issue-header"]';
  const properties = "[data-issue-sidebar]";
  const coarse = await page.evaluate(() => matchMedia("(pointer: coarse)").matches);
  expect(coarse).toBe(info.project.use.hasTouch === true);
  for (const reader of ["tabs", "outline"] as const) {
    await page.goto(`/issues/${issue.key}${reader === "outline" ? "?issue_page=new" : ""}`);
    await expect(page.locator("[data-issue-page]")).toHaveCount(reader === "outline" ? 1 : 0);
    await expect(page.locator(header).getByRole("heading", { level: 1 })).toHaveText(issue.title);
    for (const width of coarse ? [390] : [1440, 1024]) {
      await page.setViewportSize({ height: 900, width });
      await expect(issueSidebarFold(page)).toHaveCount(width === 1024 ? 1 : 0);
      await openIssueDetails(page);
      await page.evaluate(() => document.fonts.ready);
      await page.locator(header).scrollIntoViewIfNeeded();
      if (reader === "outline") {
        const head = page.locator(header);
        const more = head.getByRole("button", { name: "Issue actions", exact: true });
        await expect(more).toHaveAttribute("aria-expanded", "false");
        await outlineRowBoxes(
          [
            head.getByRole("navigation", { name: "Tree", exact: true }),
            head.getByRole("button", { name: "Pin issue", exact: true }),
            head.getByRole("button", { name: "Close issue", exact: true }),
            more,
          ],
          width
        );
      }
      await expectDesignAudits(page, header, `${reader} header`, {
        textSurfaces: 'button[aria-label="Edit title"]',
      });
      await issueSidebar(page).scrollIntoViewIfNeeded();
      const parent = issueSidebar(page).getByRole("button", { name: "None, set parent issue" });
      await expectDesignAudits(page, properties, `${reader} properties`, {
        scrollPressControls: coarse,
      });
      if (coarse) {
        await parent.evaluate((button) => button.scrollIntoView({ block: "center" }));
        const points = await parent.evaluate((button) => {
          const rect = button.getBoundingClientRect();
          const radiusX = Math.max(rect.width, 44) / 2 - 1;
          const radiusY = Math.max(rect.height, 44) / 2 - 1;
          const centerX = rect.x + rect.width / 2;
          const centerY = rect.y + rect.height / 2;
          const hits = [-radiusY, 0, radiusY].flatMap((dy) =>
            [-radiusX, 0, radiusX].flatMap((dx) => {
              if (dx === 0 && dy === 0) return [];
              const x = centerX + dx;
              const y = centerY + dy;
              const hit = document.elementFromPoint(x, y);
              return [{ x, y, received: button.contains(hit), html: hit?.outerHTML.split(">")[0] }];
            })
          );
          const before = getComputedStyle(button, "::before");
          return {
            button: rect.toJSON(),
            wrapper: button.parentElement?.getBoundingClientRect().toJSON(),
            pressArea: { height: before.height, width: before.width, position: before.position },
            hits,
          };
        });
        await info.attach(`${reader}-parent-presses`, {
          body: JSON.stringify(points),
          contentType: "application/json",
        });
        expect(points.hits).toHaveLength(8);
        expect(points.hits.filter(({ received }) => !received)).toEqual([]);
        const corner = points.hits[2];
        if (corner === undefined) throw new Error("the Parent audit measured no press points");
        await page.touchscreen.tap(corner.x, corner.y);
        const editor = issueSidebar(page).getByRole("textbox", { name: "Parent", exact: true });
        await expect(editor).toBeFocused();
        await editor.press("Escape");
        await expect(parent).toBeFocused();
      }
    }
    const width = coarse ? 1024 : 390;
    await page.setViewportSize({ height: 900, width });
    await expect
      .poll(() => page.evaluate(() => matchMedia("(max-width: 760px)").matches))
      .toBe(width <= 760);
    // Outline mounts its phone state row inside the identity block and its wide row after it.
    const priorityRow =
      reader === "tabs"
        ? '[data-testid="issue-state"]'
        : `${coarse ? ">" : "[data-identity-block] >"} [data-testid="issue-state-actions"]`;
    const priority = `${header} ${priorityRow} button[data-issue-priority]`;
    const trigger = page.locator(priority);
    await expect(trigger, `${reader} priority in its state row at ${width} px`).toBeVisible();
    expect(await designFindings(page, priority, "controls")).toEqual([]);
    if (coarse) {
      await expectFieldRow(trigger);
      await test.step(`the ${reader} header fits at 1024 px with touch`, async () => {
        const head = page.locator(header);
        const drawnHeader = reader === "outline" ? head.locator("[data-identity-block]") : head;
        await drawnHeader.scrollIntoViewIfNeeded();
        await expect(drawnHeader, `${reader} header fits inside the 1024 px viewport`).toBeInViewport({
          ratio: 1,
        });
        await assertPageFits(page);
        const tree = head.getByRole("navigation", { name: "Tree", exact: true });
        for (const text of [
          head.getByRole("heading", { name: issue.title, level: 1, exact: true }),
          tree.getByRole("link", { name: "HSD", exact: true }),
          tree.getByText(issue.key, { exact: true }),
          trigger.getByText("No priority", { exact: true }),
          head.getByText("Close issue", { exact: true }),
        ]) {
          await expect(text).toBeInViewport({ ratio: 1 });
          await assertWhole(text);
        }
        await expectDesignAudits(page, header, `${reader} header`, {
          scrollPressControls: true,
          textSurfaces: 'button[aria-label="Edit title"]',
        });
      });
    }
  }

  if (coarse) return;

  const parentTitle = `${"WWWWWWWWWW Wide ".repeat(12)}End here`;
  expect(parentTitle).toHaveLength(200);
  const parent = await createIssue({ project: "HSD", title: parentTitle });
  const child = await createIssue({
    parent: parent.key,
    project: "HSD",
    title: "The child with a long parent breadcrumb",
  });
  for (const width of [1024, 1440]) {
    await test.step(`the long parent fits beside Outline's controls at ${width} px`, async () => {
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/issues/${child.key}?issue_page=new`);
      await expect(page.locator("[data-issue-page]")).toHaveCount(1);
      const head = page.locator(header);
      const heading = head.getByRole("heading", { level: 1, name: child.title, exact: true });
      await expect(heading).toBeVisible();
      const tree = head.getByRole("navigation", { name: "Tree", exact: true });
      const parentPath = `/issues/${parent.key}`;
      const parentLink = tree.getByRole("link", { name: `${parent.key} ${parentTitle}`, exact: true });
      await expect(parentLink).toHaveAttribute("href", parentPath);
      await page.evaluate(() => document.fonts.ready);

      const parentPaint = await parentLink.evaluate((link) => {
        const title = link.querySelector("[data-breadcrumb-title]");
        const clip = link.closest("[data-header-ancestor]");
        if (title === null || clip === null) throw new Error("Missing the parent breadcrumb title");
        const range = document.createRange();
        range.selectNodeContents(title);
        const fragments = [...range.getClientRects()].filter((rect) => rect.width > 0);
        const first = fragments[0];
        if (first === undefined) throw new Error("The parent breadcrumb title has no text bounds");
        // An ellipsized line can return several text fragments at the same vertical position.
        const rowTops: number[] = [];
        for (const top of fragments.map((rect) => rect.top).sort((a, b) => a - b)) {
          const rowTop = rowTops.at(-1);
          if (rowTop === undefined || top - rowTop > 1) rowTops.push(top);
        }
        const box = clip.getBoundingClientRect();
        const x = first.left + 2;
        const y = first.top + first.height / 2;
        return {
          clip: { bottom: box.bottom, left: box.left, right: box.right, top: box.top },
          fragments: fragments.map(({ bottom, left, right, top }) => ({ bottom, left, right, top })),
          hit: { x, y },
          overflow: Math.max(...fragments.map((rect) => rect.right)) - box.right,
          receivesPress: title.contains(document.elementFromPoint(x, y)),
          rowTops,
          spillsPastClip: link.contains(document.elementFromPoint(box.right + 1, y)),
          textOverflow: getComputedStyle(clip).textOverflow,
          viewport: { height: window.innerHeight, width: window.innerWidth },
          whiteSpace: getComputedStyle(title).whiteSpace,
        };
      });
      console.log("OUTLINE_PARENT_BREADCRUMB", width, parentPaint);
      expect(parentPaint.rowTops, "the full parent title wraps inside the link").toHaveLength(1);
      expect(parentPaint.overflow, "the parent title fits without an ellipsis").toBeGreaterThan(1);
      expect(parentPaint.receivesPress, "the visible parent title cannot be clicked").toBe(true);
      expect(parentPaint.spillsPastClip, "the parent link receives clicks past its clip").toBe(false);
      expect(parentPaint.textOverflow).toBe("ellipsis");

      const more = head.getByRole("button", { name: "Issue actions", exact: true });
      await expect(more).toHaveAttribute("aria-expanded", "false");
      const boxes = await outlineRowBoxes(
        [
          tree.getByText(child.key, { exact: true }),
          tree.getByRole("button", { name: new RegExp(`^Copy issue key ${child.key} `) }),
          head.getByRole("button", { name: "Pin issue", exact: true }),
          head.getByRole("button", { name: "Close issue", exact: true }),
          more,
        ],
        width
      );
      const keyBox = boxes[0];
      const headingBox = await heading.boundingBox();
      if (keyBox === undefined || headingBox === null) throw new Error("Missing child key or title");
      expect(parentPaint.clip.right, "the parent link overlaps the child key").toBeLessThanOrEqual(
        keyBox.x
      );
      expect(
        (parentPaint.clip.top + parentPaint.clip.bottom) / 2,
        "the parent link is off the control row"
      ).toBeCloseTo(keyBox.y + keyBox.height / 2, 0);
      expect(Math.max(...boxes.map((box) => box.y + box.height))).toBeLessThanOrEqual(headingBox.y);

      await page.mouse.click(parentPaint.hit.x, parentPaint.hit.y);
      await expect(page).toHaveURL(new RegExp(`${parentPath}(?:[?#]|$)`));
      const parentHeading = head.getByRole("heading", { level: 1, name: parentTitle, exact: true });
      await expect(parentHeading).toBeVisible();
      await assertWhole(parentHeading);
    });
  }
});

// SLOW(>=2s): check both readers and re-read the title after the real save.
test("the existing title action returns focus on cancel and save @phone @webkit", async (
  { page },
  info
) => {
  await createProject({ key: "PEN", name: "Title editing" });
  for (const reader of ["tabs", "outline"]) {
    const title =
      `The ${reader} reader shows the whole issue title. `.repeat(12) + "The last word stays visible.";
    const issue = await createIssue({ project: "PEN", title });
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/issues/${issue.key}${reader === "outline" ? "?issue_page=new" : ""}`);
    const header = page.getByTestId("issue-header");
    const heading = header.getByRole("heading", { level: 1 });
    const edit = header.getByRole("button", { exact: true, name: "Edit title" });
    const menu = `[data-testid="issue-header"] button[aria-label="${reader === "outline" ? "Issue actions" : "More"}"]`;
    const more = page.locator(menu);
    const field = header.getByRole("textbox", { name: "Issue title" });
    await expect(heading).toHaveText(title);
    await expect(page.locator("[data-issue-page]")).toHaveCount(reader === "outline" ? 1 : 0);
    await expect(edit).toHaveCount(1);
    await expect(edit).toHaveAccessibleDescription(title);
    const receivesPress = () =>
      heading.evaluate((node) => {
        const range = document.createRange();
        range.selectNodeContents(node);
        const lines = [...range.getClientRects()].filter((rect) => rect.width > 0);
        return lines.length > 0 && lines.every((line) =>
          document
            .elementFromPoint(line.left + line.width / 2, line.top + line.height / 2)
            ?.closest('button[aria-label="Edit title"]') != null
        );
      });
    for (const width of [390, 1024, 1440]) {
      await page.setViewportSize({ width, height: 844 });
      await heading.scrollIntoViewIfNeeded();
      await page.evaluate(() => document.fonts.ready);
      const hidden = await page.addStyleTag({
        content: '[aria-label="Edit title"] { visibility: hidden !important }',
      });
      await expect.poll(receivesPress, `${reader} at ${width} accepts a press without its edit control`).toBe(false);
      await hidden.evaluate((style) => style.parentNode?.removeChild(style));
      await expect.poll(receivesPress, `${reader} at ${width} cannot edit by pressing the title`).toBe(true);
      await expect(edit.locator("svg")).toHaveCount(0);
      await assertWhole(heading);
      const badHeight = await page.addStyleTag({
        content: `${menu} { height: 40px !important; min-height: 40px !important; }`,
      });
      expect(await designFindings(page, menu, "controls")).toEqual([
        expect.stringContaining("40 px"),
      ]);
      await badHeight.evaluate((style) => style.parentNode?.removeChild(style));
      expect(await designFindings(page, menu, "controls")).toEqual([]);
      if (info.project.use.hasTouch) await expectFieldRow(more);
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
    const titleBox = await heading.boundingBox();
    if (titleBox === null) throw new Error("The title is not visible");
    await page.mouse.click(titleBox.x + titleBox.width / 2, titleBox.y + 8);
    await expect(field).toBeFocused();
    await field.press("Escape");
    await expect(edit).toBeFocused();
    console.log("TITLE_RETURN", reader, saved);
  }
});
