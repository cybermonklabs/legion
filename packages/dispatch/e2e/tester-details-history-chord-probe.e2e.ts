/** @stack real
 *  Another session clears the issue's parent through the server, and the live feed's issue read
 *  removes the focused parent link. */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { createIssue, createProject, patchIssue } from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { detailsClose, gotoIssue, marginShell, openDetails, phase } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { historyHeading } from "./issue-page-m";
import { pressChord } from "./keyboard";
import { expect, type Page, test } from "./test";

interface HeldFrames {
  cancelAnimationFrame: typeof cancelAnimationFrame;
  frames: Map<number, FrameRequestCallback>;
  requestAnimationFrame: typeof requestAnimationFrame;
}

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
      await openDetails(page);
      const newestOnly = marginShell(page).getByRole("button", {
        exact: true,
        name: CONTROL_LABELS.show_history,
      });
      await expect(newestOnly).toHaveCount(1);
      const parent = detailsRow(page, "Parent").getByRole("link", {
        exact: true,
        name: seeded.parent,
      });
      await expect(parent).toBeVisible();
      await detailsClose(page).focus();
      await expect(detailsClose(page)).toBeFocused();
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
        await pressChord(page, "t", "v");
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
        await expect(newestOnly, "the chord opened no whole history").toHaveCount(0);
        await expect(historyHeading(page)).toBeAttached();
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
