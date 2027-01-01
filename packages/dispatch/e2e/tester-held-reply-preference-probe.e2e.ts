/** @stack real
 *  The server serves two tabs of one person, and the issue page choice that one tab stores
 *  changes the other tab's frame round the panels, which stay. */
import { createComment, createIssue, createProject } from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { issuePage } from "./issue-page";
import { viewPanel } from "./issue-views";
import { answeredPost, WRITE_REFUSED, WRITE_REFUSED_TEXT } from "./sends";
import { settingsDrawn } from "./settings-drawn";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): a refused reply is kept while a second tab switches the issue page twice.
test("tester probe returning to today's issue page through another tab's stored preference leaves the lost reader control's focus on the body instead of focusing a refused reply", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "RPLY", name: "Held reply focus" });
  const issue = await createIssue({ project: "RPLY", title: "A reply whose composer stays" });
  const parent = await createComment(issue.key, { body: "The parent of the kept reply." });
  const draft = "A refused reply that must not take focus on its own.";
  const context = await asUser(browser, "alice");
  try {
    await context.addInitScript(() => localStorage.setItem("dispatch.issue.page:alice", "tabs"));
    const page = await context.newPage();
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByTestId("issue-header")).toContainText("A reply whose composer stays");
    await expect(issuePage(page)).toHaveCount(0);
    const composer = viewPanel(page, "Conversation").getByRole("form", {
      exact: true,
      name: "Comment composer",
    });
    const field = composer.getByRole("textbox", { exact: true, name: "Comment" });
    await expect(composer).toHaveCount(1);
    await expect(field).toBeVisible();
    await expect(field).toBeEnabled();
    const turn = page.locator(`[data-turn="comment:${parent.id}"]`);
    await expect(turn).toHaveCount(1);
    await expect(turn).toContainText("The parent of the kept reply.");
    const reply = turn.getByRole("button", { exact: true, name: "Reply" });
    await expect(reply).toBeVisible();

    const other = await context.newPage();
    await other.setViewportSize({ width: 1440, height: 900 });
    await other.goto("/settings");
    await expect(
      other.getByRole("heading", { level: 1, exact: true, name: "Settings" })
    ).toBeVisible();
    await settingsDrawn(other);
    const choice = other
      .getByRole("region", { exact: true, name: "Preview" })
      .getByRole("checkbox", {
        exact: true,
        name: "New issue page",
      });
    await expect(choice).not.toBeChecked();

    let refusedPosts = 0;
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/comments`,
      async (route) => {
        if (route.request().method() !== "POST") return route.continue();
        refusedPosts += 1;
        await route.fulfill({
          body: JSON.stringify({ code: WRITE_REFUSED.code, error: WRITE_REFUSED.error }),
          contentType: "application/json",
          status: WRITE_REFUSED.status,
        });
      }
    );
    await reply.click();
    await expect(field).toBeFocused();
    await expect(composer).toContainText("The parent of the kept reply.");
    await field.fill(draft);
    await expect(field).toHaveValue(draft);
    const refused = answeredPost(
      page,
      `/api/v1/issues/${issue.key}/comments`,
      WRITE_REFUSED.status
    );
    await composer.getByRole("button", { exact: true, name: "Send" }).click();
    await refused;
    expect(refusedPosts, "the probe did not refuse exactly one reply POST").toBe(1);
    await expect(composer.getByText(WRITE_REFUSED_TEXT, { exact: true })).toBeVisible();
    await expect(field).toBeEnabled();
    await expect(field).toHaveValue(draft);
    await expect(composer).toContainText("The parent of the kept reply.");
    await page.evaluate(() => Object.assign(window, { __testerHeldReplyDocument: true }));

    await choice.check();
    await expect(choice).toBeChecked();
    await expect(issuePage(page)).toHaveCount(1);
    await expect(
      issuePage(page).getByRole("heading", {
        level: 1,
        exact: true,
        name: "A reply whose composer stays",
      })
    ).toBeVisible();
    await expect(composer, "the change of page took the composer away").toHaveCount(1);
    await expect(field).toHaveValue(draft);
    await expect(page).toHaveURL(`/issues/${issue.key}/conversation`);
    const reader = page.getByTestId("issue-identity").getByRole("button", {
      exact: true,
      name: "Pin issue",
    });
    await expect(reader).toBeVisible();
    await reader.focus();
    await expect(reader).toBeFocused();
    await nextFrames(page);
    await expect(reader).toBeFocused();
    await reader.evaluate((element) => element.setAttribute("data-tester-held-reply-reader", ""));
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    await page.evaluate(() => {
      const moves: string[] = [];
      Object.assign(window, { __testerHeldReplyMoves: moves });
      document.addEventListener(
        "focusin",
        (event) => {
          const element = event.target;
          if (element instanceof HTMLElement) {
            moves.push(
              `${element.tagName}#${element.id}[${element.getAttribute("aria-label") ?? ""}] ${element.textContent?.trim().slice(0, 100) ?? ""}`
            );
          }
        },
        { capture: true }
      );
    });

    await choice.uncheck();
    await expect(choice).not.toBeChecked();
    await expect(issuePage(page)).toHaveCount(0);
    await expect(page.locator("[data-tester-held-reply-reader]")).toHaveCount(0);
    await expect(page).toHaveURL(`/issues/${issue.key}/conversation`);
    await expect(composer).toHaveCount(1);
    await expect(composer.getByText(WRITE_REFUSED_TEXT, { exact: true })).toBeVisible();
    await expect(field).toBeEnabled();
    await expect(field).toHaveValue(draft);
    await expect(composer).toContainText("The parent of the kept reply.");
    expect(refusedPosts, "a second send occurred while switching the page preference").toBe(1);
    expect(
      await page.evaluate(
        () => "__testerHeldReplyDocument" in window && window.__testerHeldReplyDocument === true
      ),
      "the first tab reloaded and lost its held-send store"
    ).toBe(true);
    await nextFrames(page);
    const observed = await page.evaluate(() => {
      if (!("__testerHeldReplyMoves" in window) || !Array.isArray(window.__testerHeldReplyMoves)) {
        throw new Error("the probe did not install its focus recorder");
      }
      const element = document.activeElement;
      return {
        focused: `${element?.tagName}#${element?.id}[${element?.getAttribute("aria-label") ?? ""}]`,
        moves: window.__testerHeldReplyMoves,
        choice: localStorage.getItem("dispatch.issue.page:alice"),
        window: [scrollX, scrollY],
      };
    });
    console.log(
      `TESTER-HELD-REPLY-PREFERENCE ${testInfo.project.name} ${JSON.stringify(observed)}`
    );
    await expectStillOnBody(
      page,
      offsets,
      before,
      "another tab's stored choice removed Pin beside the refused reply's composer"
    );
  } finally {
    await context.close();
  }
});
