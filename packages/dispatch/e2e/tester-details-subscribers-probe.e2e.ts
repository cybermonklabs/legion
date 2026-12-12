/** @stack real
 *  Another session unsubscribes an agent through the server, the fake Envoy reports the new
 *  subscriber, and the subscribers read answers live. */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { setInterests, setLiveSessions } from "./agents";
import { createIssue, createProject } from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { gotoIssue, phase } from "./issue-page";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): hold the subscribers refresh while another session replaces one subscription.
test("tester probe replacing a subscriber in one live read leaves the lost Unsubscribe focus on the body", async ({
  browser,
}, testInfo) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "SUBS", name: "Subscribers" });
      const issue = await createIssue({
        project: "SUBS",
        title: "Subscribers have distinct identities",
      });
      const first = "tester-subscriber-first";
      const next = "tester-subscriber-next";
      await setLiveSessions([
        { session_id: first, title: "Subscriber First" },
        { session_id: next, title: "Subscriber Next" },
      ]);
      const topics = [`notifications.dispatch.issue.${issue.key}.>`];
      await setInterests([{ session_id: first, topics }]);
      return { key: issue.key, first, next, topics };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}`);
      // The subscribers moved from Details to the header's "⋯" menu, which reads them only when
      // it is opened (the design's 11.3 and 11.4): its press stands where Details' opening stood,
      // and Agents following, which draws the Subscribed agents list under the header's first
      // line (`HeaderFollowing`), where Details' Subscribers count stood.
      const header = page.locator("[data-issue-page] header[data-issue-header]");
      await header.getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions }).click();
      const subscribers = header.getByRole("button", {
        exact: true,
        name: `${CONTROL_LABELS.agents_following} (1)`,
      });
      await expect(subscribers).toBeVisible();
      await subscribers.click();
      const list = header.getByRole("region", { exact: true, name: "Subscribed agents" });
      const firstRow = list.locator("li").filter({ hasText: "Subscriber First" });
      const nextRow = list.locator("li").filter({ hasText: "Subscriber Next" });
      await expect(firstRow).toHaveCount(1);
      await expect(nextRow).toHaveCount(0);
      const reader = firstRow.getByRole("button", { exact: true, name: "Unsubscribe" });
      await expect(reader).toBeEnabled();
      await reader.focus();
      await expect(reader).toBeFocused();
      await nextFrames(page);

      await page.evaluate(() => {
        const moves: string[] = [];
        Object.assign(window, { __testerSubscriberMoves: moves });
        document.addEventListener(
          "focusin",
          (event) => {
            const at = event.target;
            if (at instanceof HTMLElement)
              moves.push(
                `${at.tagName} ${at.textContent?.trim()} row=${at.closest("li")?.textContent?.trim()}`
              );
          },
          { capture: true }
        );
      });
      const offsets = await scrollOffsets(page);
      const before = await offsets();
      const release = Promise.withResolvers<void>();
      let held = 0;
      const readPath = `/api/v1/issues/${seeded.key}/subscribers`;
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
      const bob = await asUser(browser, "bob");
      try {
        const removed = await bob.request.delete(`${readPath}/${seeded.first}`, {
          data: {},
          headers: { Origin: new URL(page.url()).origin },
        });
        expect(removed.ok(), `another session's unsubscribe answered ${removed.status()}`).toBe(
          true
        );
        await expect
          .poll(() => held, { message: "unsubscribe issued no held subscribers read" })
          .toBeGreaterThan(0);
        await expect(firstRow).toHaveCount(1);
        await expect(reader).toBeFocused();
        await setInterests([{ session_id: seeded.next, topics: seeded.topics }]);
        const answered = page.waitForResponse(
          (response) =>
            new URL(response.url()).pathname === readPath && response.request().method() === "GET"
        );
        release.resolve();
        expect((await answered).ok(), "the subscribers read failed").toBe(true);
        await expect(firstRow).toHaveCount(0);
        await expect(nextRow).toHaveCount(1);
        await expect(
          nextRow.getByRole("button", { exact: true, name: "Unsubscribe" })
        ).toBeEnabled();
        await nextFrames(page);
        const observed = await page.evaluate(() => {
          if (
            !("__testerSubscriberMoves" in window) ||
            !Array.isArray(window.__testerSubscriberMoves)
          )
            throw new Error("no focus recorder");
          return {
            focused: `${document.activeElement?.tagName} ${document.activeElement?.textContent?.trim()}`,
            row: document.activeElement?.closest("li")?.textContent?.trim(),
            moves: window.__testerSubscriberMoves,
            window: [window.scrollX, window.scrollY],
          };
        });
        console.log(
          "TESTER-DETAILS-SUBSCRIBERS " +
            testInfo.project.name +
            " " +
            JSON.stringify({ ...observed, held, before })
        );
        await expectStillOnBody(
          page,
          offsets,
          before,
          "another session replaced the subscriber whose Unsubscribe held focus"
        );
      } finally {
        release.resolve();
        await bob.close();
      }
    }
  );
});
