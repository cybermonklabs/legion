/** @stack real
 *  The server answers the held comment lookup, and the page follows the comment to the issue
 *  that owns it. */
import { createComment, createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { issuePage } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): hold an item lookup while the reader acts, then follow its cross-issue redirect.
test("tester probe a wrong-issue comment lookup that redirects after the reader's Tab preserves the reader's focus", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "XREF", name: "Cross issue focus" });
  const from = await createIssue({ project: "XREF", title: "The address starts here" });
  const owner = await createIssue({ project: "XREF", title: "The comment belongs here" });
  const comment = await createComment(owner.key, {
    body: "A comment looked up after the reader acts.",
  });
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await page.setViewportSize({ width: 1440, height: 900 });
    const released = Promise.withResolvers<void>();
    let held = 0;
    await page.route(
      (url) => url.pathname === `/api/v1/comments/${comment.id}`,
      async (route) => {
        if (route.request().method() === "GET") {
          held += 1;
          await released.promise;
        }
        await route.continue();
      }
    );
    await page.goto(`/issues/${from.key}/comments/${comment.id}`);
    await expect
      .poll(() => held, { message: "the page issued no comment lookup" })
      .toBeGreaterThan(0);
    await expect(issuePage(page)).toHaveCount(1);
    await expect(page).toHaveURL(`/issues/${from.key}/comments/${comment.id}`);

    const skip = page.getByRole("link", { exact: true, name: "Skip to content" });
    await skip.focus();
    await page.keyboard.press("Tab");
    await page.evaluate(() =>
      document.activeElement?.setAttribute("data-tester-cross-issue-placed", "")
    );
    const placed = page.locator("[data-tester-cross-issue-placed]");
    await expect(placed).toHaveCount(1);
    await expect(placed).toHaveAttribute("aria-label", "Dispatch");
    await expect(placed).toBeFocused();
    await expect(issuePage(page).locator("[data-tester-cross-issue-placed]")).toHaveCount(0);
    await page.evaluate(() => {
      const moves: string[] = [];
      Object.assign(window, { __testerCrossIssueMoves: moves });
      document.addEventListener(
        "focusin",
        (event) => {
          const element = event.target;
          if (element instanceof HTMLElement) moves.push(`${element.tagName}#${element.id}`);
        },
        { capture: true }
      );
    });
    released.resolve();
    await expect(page).toHaveURL(`/issues/${owner.key}/comments/${comment.id}`);
    await expect(issuePage(page)).toContainText("The comment belongs here");
    await nextFrames(page);
    const observed = await page.evaluate(() => {
      if (
        !("__testerCrossIssueMoves" in window) ||
        !Array.isArray(window.__testerCrossIssueMoves)
      ) {
        throw new Error("the probe did not install its focus recorder");
      }
      return {
        focused: `${document.activeElement?.tagName}#${document.activeElement?.id}`,
        moves: window.__testerCrossIssueMoves,
        window: [window.scrollX, window.scrollY],
      };
    });
    console.log(`TESTER-LATE-CROSS-ISSUE ${testInfo.project.name} ${JSON.stringify(observed)}`);
    await expect(
      placed,
      "the automatic cross-issue redirect took focus after the reader's Tab"
    ).toBeFocused();
    await nextFrames(page);
    await expect(placed, "the late redirect took focus a frame later").toBeFocused();
  } finally {
    await context.close();
  }
});
