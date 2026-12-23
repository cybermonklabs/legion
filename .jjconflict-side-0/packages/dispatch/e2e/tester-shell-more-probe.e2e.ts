/** @stack real
 *  The server serves two tabs of one person, and the sidebar choice that one tab stores changes
 *  the other tab's layout. */
import { createIssue, createProject } from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): two tabs load before a stored sidebar choice changes the first tab's bar width.
test("tester probe a sidebar preference stored in another tab leaves a disappearing bar action's focus on the body and scrolls nothing", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "MORE", name: "Stored sidebar focus" });
  const issue = await createIssue({ project: "MORE", title: "An action moves behind More" });
  const context = await asUser(browser, "alice");
  try {
    await context.addInitScript(() => {
      localStorage.setItem("dispatch.issue.page:alice", "tabs");
      localStorage.setItem("dispatch.shell.sidebar:alice", "hidden");
      localStorage.setItem("dispatch.shell.margin:alice", "shown");
      localStorage.setItem("dispatch.shell.margin-width:alice", "384");
    });
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto(`/issues/${issue.key}/artifacts`);
    await expect(page.getByTestId("issue-header")).toContainText("An action moves behind More");
    await expect(page.getByTestId("sidebar-rail")).toBeVisible();
    await expect(page.getByTestId("desktop-margin-shell")).toBeVisible();
    const row = page.locator('[data-control="control-row"]').filter({
      has: page.getByLabel("Filter artifacts", { exact: true }),
    });
    await expect(row).toHaveCount(1);
    await expect(row).toBeVisible();
    await expect
      .poll(() => row.evaluate((element) => element.getBoundingClientRect().width))
      .toBeGreaterThanOrEqual(640);
    const action = row.getByRole("button", { exact: true, name: "Upload" });
    await expect(action).toBeVisible();
    await expect(row.getByRole("button", { exact: true, name: "New document" })).toBeVisible();
    await expect(row.getByRole("button", { exact: true, name: "More" })).toHaveCount(0);

    const other = await context.newPage();
    await other.setViewportSize({ width: 1280, height: 900 });
    await other.goto("/settings");
    await expect(
      other.getByRole("heading", { level: 1, exact: true, name: "Settings" })
    ).toBeVisible();
    const showSidebar = other.getByRole("button", { exact: true, name: "Show sidebar" });
    await expect(showSidebar).toBeVisible();
    await action.focus();
    await expect(action).toBeFocused();
    await nextFrames(page);
    await expect(action).toBeFocused();
    await action.evaluate((element) => element.setAttribute("data-tester-shell-more-action", ""));
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    const viewport = await page.evaluate(() => [innerWidth, innerHeight]);
    await page.evaluate(() => {
      const moves: string[] = [];
      Object.assign(window, { __testerShellMoreMoves: moves });
      document.addEventListener(
        "focusin",
        (event) => {
          const element = event.target;
          if (element instanceof HTMLElement) {
            moves.push(
              `${element.tagName}#${element.id}[${element.getAttribute("data-control") ?? ""}] ${element.getAttribute("aria-label") ?? element.textContent?.trim() ?? ""}`
            );
          }
        },
        { capture: true }
      );
    });

    // Only the second tab's reader opens the sidebar. The first tab receives a storage event.
    await showSidebar.click();
    await expect(other.locator('aside[aria-label="Navigation"]')).toBeVisible();
    await expect
      .poll(() => page.evaluate(() => localStorage.getItem("dispatch.shell.sidebar:alice")))
      .toBe("shown");
    await expect(page.locator('aside[aria-label="Navigation"]')).toBeVisible();
    await expect(page.getByTestId("sidebar-rail")).toHaveCount(0);
    await expect
      .poll(() => row.evaluate((element) => element.getBoundingClientRect().width))
      .toBeLessThan(640);
    await expect(action).toHaveCount(0);
    await expect(page.locator("[data-tester-shell-more-action]")).toHaveCount(0);
    const more = row.getByRole("button", { exact: true, name: "More" });
    await expect(more).toBeVisible();
    await expect(more).toHaveAttribute("aria-expanded", "false");
    expect(
      await page.evaluate(() => [innerWidth, innerHeight]),
      "the first tab's viewport changed"
    ).toEqual(viewport);
    await nextFrames(page);
    const observed = await page.evaluate(() => {
      if (!("__testerShellMoreMoves" in window) || !Array.isArray(window.__testerShellMoreMoves)) {
        throw new Error("the probe did not install its focus recorder");
      }
      const element = document.activeElement;
      return {
        focused: `${element?.tagName}#${element?.id}[${element?.getAttribute("data-control") ?? ""}]`,
        moves: window.__testerShellMoreMoves,
        viewport: [innerWidth, innerHeight],
        window: [scrollX, scrollY],
      };
    });
    console.log("TESTER-SHELL-MORE " + testInfo.project.name + " " + JSON.stringify(observed));
    await expectStillOnBody(
      page,
      offsets,
      before,
      "another tab's sidebar preference moved the focused action into More"
    );
  } finally {
    await context.close();
  }
});
