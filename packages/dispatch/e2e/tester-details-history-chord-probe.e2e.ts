/** @stack real
 *  Another session clears the issue's parent through the server, and the live feed's issue read
 *  removes the focused parent link. */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { createIssue, createProject, patchIssue } from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { gotoIssue, issuePage, issueSidebar, phase, showWholeHistory } from "./issue-page";
import { parentIssueLink } from "./issue-page-h";
import { expect, type Page, test } from "./test";

interface HeldFrames {
  cancelAnimationFrame: typeof cancelAnimationFrame;
  frames: Map<number, FrameRequestCallback>;
  requestAnimationFrame: typeof requestAnimationFrame;
}

// The same frame hold as deep-links.e2e.ts:249-284: network answers and React commits
// continue, but a frame-scheduled landing waits for the reader and the live update.
async function holdFrames(page: Page): Promise<void> {
  await page.evaluate(() => {
    const frames = new Map<number, FrameRequestCallback>();
    const held: HeldFrames = {
      cancelAnimationFrame: window.cancelAnimationFrame,
      frames,
      requestAnimationFrame: window.requestAnimationFrame,
    };
    Object.assign(window, { __testerHistoryFrames: held });
    let next = 0;
    window.requestAnimationFrame = (callback) => {
      next += 1;
      frames.set(next, callback);
      return next;
    };
    window.cancelAnimationFrame = (id) => {
      frames.delete(id);
    };
  });
}

async function releaseFrames(page: Page): Promise<void> {
  await page.evaluate(() => {
    const target = window as typeof window & { __testerHistoryFrames?: HeldFrames };
    const held = target.__testerHistoryFrames;
    if (held === undefined) return;
    window.requestAnimationFrame = held.requestAnimationFrame;
    window.cancelAnimationFrame = held.cancelAnimationFrame;
    for (const callback of held.frames.values()) held.requestAnimationFrame.call(window, callback);
    delete target.__testerHistoryFrames;
  });
}

// SLOW(>=2s): hold the live issue read and animation-frame landing across a parent-link removal.
test("tester probe a deferred History chord leaves focus on the body after a live update takes the control the reader moved to", async ({
  browser,
}, testInfo) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "TVCH", name: "History chord" });
      const parent = await createIssue({
        project: "TVCH",
        title: "The parent the reader moves to",
      });
      const issue = await createIssue({
        project: "TVCH",
        title: "History may not take a later place",
        parent: parent.key,
      });
      return { key: issue.key, parent: parent.key };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}`);
      // What Details held stands in the sidebar (the design's Part 2, 11.2). Its History group
      // draws the three newest events until "Show the history" draws the whole list in their
      // place (`showWholeHistory`), and its Parent row draws the parent's link. The press is made
      // before the chord, so the chord's own focus is the one the probe reads.
      await showWholeHistory(page);
      const history = issueSidebar(page).getByTestId("issue-history");
      await expect(history).toBeVisible();
      const parent = parentIssueLink(page, seeded.parent);
      await expect(parent).toBeVisible();
      // The chord is pressed from the header's "Issue actions", a control outside the sidebar
      // that the header draws in every state, where Details' Close stood.
      const actions = issuePage(page)
        .locator("[data-issue-header]")
        .getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions });
      await actions.focus();
      await expect(actions).toBeFocused();
      await nextFrames(page);
      const release = Promise.withResolvers<void>();
      let held = 0;
      const readPath = `/api/v1/issues/${seeded.key}`;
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
      await page.evaluate(() => {
        const moves: string[] = [];
        Object.assign(window, { __testerHistoryMoves: moves });
        document.addEventListener(
          "focusin",
          (event) => {
            const at = event.target;
            if (at instanceof HTMLElement)
              moves.push(
                `${at.tagName}#${at.id} ${at.getAttribute("data-testid") ?? at.textContent?.trim()}`
              );
          },
          { capture: true }
        );
      });
      await holdFrames(page);
      try {
        await page.keyboard.press("t");
        await page.keyboard.press("v");
        await expect(page).toHaveURL(`/issues/${seeded.key}/activity`);
        expect(
          await page.evaluate(() => {
            const target = window as typeof window & { __testerHistoryFrames?: HeldFrames };
            return target.__testerHistoryFrames?.frames.size ?? 0;
          }),
          "the History chord scheduled no held frame"
        ).toBeGreaterThan(0);
        await parent.focus();
        await expect(parent).toBeFocused();
        await page.keyboard.press("Shift");
        await expect(parent).toBeFocused();
        const updated = await patchIssue(seeded.key, { parent: null }, { login: "bob" });
        expect(updated.parent, "another session did not clear the issue's parent").toBeNull();
        await expect
          .poll(() => held, { message: "the live parent change issued no held issue read" })
          .toBeGreaterThan(0);
        await expect(parent).toHaveCount(1);
        await expect(parent).toBeFocused();
        const answered = page.waitForResponse(
          (response) =>
            new URL(response.url()).pathname === readPath && response.request().method() === "GET"
        );
        release.resolve();
        expect((await answered).ok(), "the live issue read failed").toBe(true);
        await expect(parent).toHaveCount(0);
        await expect(
          page.locator("body"),
          "the removed parent link did not drop focus to the body"
        ).toBeFocused();
        const offsets = await scrollOffsets(page);
        const before = await offsets();
        await releaseFrames(page);
        await nextFrames(page);
        await nextFrames(page);
        await expect(history).toBeVisible();
        const observed = await page.evaluate(() => {
          if (!("__testerHistoryMoves" in window) || !Array.isArray(window.__testerHistoryMoves))
            throw new Error("no focus recorder");
          return {
            focused: `${document.activeElement?.tagName}#${document.activeElement?.id} ${document.activeElement?.getAttribute("data-testid") ?? document.activeElement?.textContent?.trim()}`,
            moves: window.__testerHistoryMoves,
            window: [window.scrollX, window.scrollY],
          };
        });
        console.log(
          "TESTER-DETAILS-HISTORY-CHORD " +
            testInfo.project.name +
            " " +
            JSON.stringify({ ...observed, held, before })
        );
        await expectStillOnBody(
          page,
          offsets,
          before,
          "the History chord's frame arrived after the parent link was lost"
        );
      } finally {
        release.resolve();
        await releaseFrames(page);
      }
    }
  );
});
