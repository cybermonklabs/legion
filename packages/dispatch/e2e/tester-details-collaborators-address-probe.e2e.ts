/** @stack real
 *  The server answers the issue read that the collaborators address waits on, after the
 *  reader's key. */
import { createIssue, createProject } from "./api";
import { nextFrames, scrollOffsets } from "./frames";
import { issuePage, issueRead, marginShell } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { issueLandingWithout } from "./landing";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): hold the issue read while the reader Tabs to a shell control after following the address.
test("tester probe a collaborators address answered after the reader's first act preserves the reader's focus", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "COLL", name: "Collaborators" });
  const issue = await createIssue({
    project: "COLL",
    title: "An address does not own later focus",
  });
  const context = await asUser(browser, "alice");
  const release = Promise.withResolvers<void>();
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await page.setViewportSize({ width: 1440, height: 900 });
    // Keep the issue's route as the source, so the shell draws before its held answer.
    await issueLandingWithout(page, "issue");
    const readPath = `/api/v1/issues/${issue.key}`;
    let held = 0;
    await page.route(
      (url) => url.pathname === readPath,
      async (route) => {
        if (route.request().method() === "GET") {
          held += 1;
          await release.promise;
        }
        await route.continue();
      }
    );
    await page.goto(`/issues/${issue.key}/collaborators`);
    await expect(issuePage(page)).toHaveCount(1);
    await expect
      .poll(() => held, { message: "the collaborators address issued no held issue read" })
      .toBeGreaterThan(0);
    await expect(page.getByTestId("issue-column")).toHaveCount(0);
    const skip = page.getByRole("link", { exact: true, name: "Skip to content" });
    await expect(skip).toHaveCount(1);
    await skip.focus();
    await expect(skip).toBeFocused();
    await page.keyboard.press("Tab");
    await page.evaluate(() =>
      document.activeElement?.setAttribute("data-tester-collaborators-reader", "")
    );
    const reader = page.locator("[data-tester-collaborators-reader]");
    await expect(reader).toHaveCount(1);
    await expect(reader).toHaveAttribute("aria-label", "Dispatch");
    await expect(reader).toBeFocused();
    await expect(issuePage(page).locator("[data-tester-collaborators-reader]")).toHaveCount(0);
    await page.evaluate(() => {
      const moves: string[] = [];
      Object.assign(window, { __testerCollaboratorsMoves: moves });
      document.addEventListener(
        "focusin",
        (event) => {
          const at = event.target;
          if (at instanceof HTMLElement)
            moves.push(
              `${at.tagName}#${at.id} ${at.getAttribute("aria-label") ?? at.textContent?.trim()}`
            );
        },
        { capture: true }
      );
    });
    await nextFrames(page);
    await expect(reader).toBeFocused();
    expect(
      await page.evaluate(() =>
        "__testerCollaboratorsMoves" in window ? window.__testerCollaboratorsMoves : null
      ),
      "focus moved before the held issue read was released"
    ).toEqual([]);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    const answered = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === readPath && response.request().method() === "GET"
    );
    release.resolve();
    expect((await answered).ok(), "the held issue read failed").toBe(true);
    await issueRead(page);
    const collaborators = marginShell(page)
      .locator('[data-details-row="collaborators"]')
      .getByRole("button", { exact: true, name: "Collaborators" });
    await expect(collaborators).toBeVisible();
    await expect(collaborators).toHaveAttribute("aria-expanded", "true");
    await nextFrames(page);
    await nextFrames(page);
    const observed = await page.evaluate(() => {
      if (
        !("__testerCollaboratorsMoves" in window) ||
        !Array.isArray(window.__testerCollaboratorsMoves)
      )
        throw new Error("no focus recorder");
      return {
        focused: `${document.activeElement?.tagName}#${document.activeElement?.id} ${document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.textContent?.trim()}`,
        moves: window.__testerCollaboratorsMoves,
        window: [window.scrollX, window.scrollY],
      };
    });
    console.log(
      "TESTER-DETAILS-COLLABORATORS-ADDRESS " +
        testInfo.project.name +
        " " +
        JSON.stringify({ ...observed, held, before })
    );
    await expect(reader, "the late collaborators address took the reader's focus").toBeFocused();
    await nextFrames(page);
    await expect(reader, "the late collaborators address took focus a frame later").toBeFocused();
    expect((await offsets()).window, "the late address scrolled the window").toEqual(before.window);
  } finally {
    release.resolve();
    await context.close();
  }
});
