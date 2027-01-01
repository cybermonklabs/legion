/** @stack real
 *  Another session unsubscribes an agent through the server, the fake Envoy reports the new
 *  subscriber, and the subscribers read answers live. */
import { setInterests, setLiveSessions } from "./agents";
import { createIssue, createProject } from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { gotoIssue, phase } from "./issue-page";
import { openAgentsFollowing } from "./issue-page-h";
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
      const list = await openAgentsFollowing(page);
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
        const removed = await bob.request.delete(
          `/api/v2/issues/${seeded.key}/subscribers/${seeded.first}`,
          { data: {}, headers: { Origin: new URL(page.url()).origin } }
        );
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
        await expect(
          firstRow.getByRole("button", { exact: true, name: "Unsubscribe" })
        ).toHaveCount(0);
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

// SLOW(>=2s): hold the subscribers refresh while another session replaces one subscription.
test("SHUT tester probe replacing a subscriber in one live read leaves the lost Unsubscribe focus on the body", async ({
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
      const list = await openAgentsFollowing(page);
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
        const removed = await bob.request.delete(
          `/api/v2/issues/${seeded.key}/subscribers/${seeded.first}`,
          { data: {}, headers: { Origin: new URL(page.url()).origin } }
        );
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
        await expect(
          firstRow.getByRole("button", { exact: true, name: "Unsubscribe" })
        ).toHaveCount(0);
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
    },
    { details: "shut" }
  );
});
