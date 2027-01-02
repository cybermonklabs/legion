/** @stack real the issue, its check-in and its pin are the server's; the case holds one write and then refuses it. */
import { setLiveSessions } from "./agents";
import { createIssue, createProject } from "./api";
import { afterPress, untilRoutesSeeRequests } from "./held-press";
import { inboxPane, selectRow } from "./inbox-pane";
import { OTHER_SESSION, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

const SIZE = { viewport: { height: 900, width: 1440 } };

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 50)}`;
  });

async function hold(page: Page, url: RegExp) {
  const gate = Promise.withResolvers<void>();
  const sent: string[] = [];
  await page.route(url, async (route) => {
    if (route.request().method() === "GET") return route.fallback();
    sent.push(route.request().method());
    await gate.promise;
    return route.fulfill({ json: { code: "FORBIDDEN", error: "Not now." }, status: 403 });
  });
  await untilRoutesSeeRequests(page);
  return { gate, sent };
}

// SLOW(>=2s): one page whose write is held while another thread of the issue is opened.
test("last places: the schedule rows of another thread's More keep their idle words while a check-in of the first thread is saved, and are held", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Calendar release" });
  const thread = await seedCommentThread(issue.key, "What is ready?", "The checks are running.");
  const other = await seedCommentThread(issue.key, "Who reviews it?", "I ask for a review.");
  await withAlice(
    browser,
    async (page) => {
      await page.goto("/");
      const pane = inboxPane(page);
      const menu = pane.locator("[data-ask-more-menu]").first();
      const openMore = async () => {
        await pane.locator("[data-ask-more]").first().press("Enter");
        await expect(menu, "STEP More is open").toBeVisible();
      };
      const rows = () =>
        menu.getByRole("menuitem").evaluateAll((all) =>
          all
            .map((each) => ({
              held: each.getAttribute("aria-disabled"),
              text: (each.textContent ?? "").replace(/\s+/gu, " ").trim(),
            }))
            .filter(({ text }) => text.startsWith("Every"))
        );
      await selectRow(page, replyRowId(thread));
      await openMore();
      const { gate, sent } = await hold(page, /\/api\/v2\/issues\/[^/]+$/u);
      await menu.getByRole("menuitem", { exact: true, name: "Every 2 hours" }).press("Enter");
      await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
      const own = await menu.getByRole("menuitem", { name: /^Every 2 hours/u }).textContent();
      await page.keyboard.press("Escape");
      await selectRow(page, replyRowId(other));
      await expect(pane, "STEP the other thread is drawn").toContainText("Who reviews it?");
      await openMore();
      const beside = await rows();
      gate.resolve();
      await page.waitForTimeout(1_200);
      console.log(
        `SAID last schedule: own "${own}" | other ${JSON.stringify(beside)} | sent ${sent.length} | end ${await at(page)}`
      );
      expect.soft(own, "the pressed row says that it saves").toMatch(/saving…$/u);
      expect.soft(beside.length, "STEP the other thread offers the schedules").toBe(4);
      expect
        .soft(
          beside.filter(({ text }) => text.includes("…")),
          "no row of the other thread says that it saves"
        )
        .toEqual([]);
      expect(
        beside.every(({ held }) => held === "true"),
        "they are held"
      ).toBe(true);
    },
    SIZE
  );
});

// SLOW(>=2s): one page whose write is held for a moment and then refused.
for (const pinned of [false, true])
  test(`last places: ${pinned ? "Unpin" : "Pin"} issue on the old issue page says in its name that its write runs, and has its idle name again once it is refused`, async ({
    browser,
  }) => {
    test.setTimeout(60_000);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
    await withAlice(
      browser,
      async (page) => {
        await page.goto(`/issues/${issue.key}`);
        if (pinned) {
          await page.getByRole("button", { exact: true, name: "Pin issue" }).first().click();
          await expect(
            page.getByRole("button", { exact: true, name: "Unpin issue" }).first(),
            "STEP it is pinned"
          ).toBeVisible();
          await page.waitForTimeout(800);
        }
        const pin = await page
          .getByRole("button", { exact: true, name: pinned ? "Unpin issue" : "Pin issue" })
          .first()
          .elementHandle();
        if (pin === null) throw new Error("STEP no pin");
        const read = () =>
          pin.evaluate((each) => ({
            focused: each === document.activeElement,
            held: each.getAttribute("aria-disabled"),
            name: each.getAttribute("aria-label") ?? (each.textContent ?? "").trim(),
            stands: each.isConnected,
          }));
        const idle = await read();
        const { gate, sent } = await hold(
          page,
          /\/api\/v\d\/.*(?:pin|issues\/[^/]+(?:\/state)?$)/u
        );
        await pin.focus();
        await page.keyboard.press("Enter");
        await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
        await afterPress(page);
        const busy = await read();
        await page.keyboard.press("Enter");
        await afterPress(page);
        const writes = sent.length;
        gate.resolve();
        await page.waitForTimeout(1_500);
        const after = await read();
        const end = await at(page);
        console.log(
          `SAID last ${pinned ? "unpin" : "pin"}: idle "${idle.name}" | busy "${busy.name}" held ${busy.held} focused ${busy.focused} | sent ${writes} | after "${after.name}" stands ${after.stands} focus ${end}`
        );
        expect
          .soft(busy.name, "its name says that it runs")
          .toBe(pinned ? "Unpinning issue…" : "Pinning issue…");
        expect.soft(busy.focused, "the focus stays on it").toBe(true);
        expect.soft(writes, "a second press sends nothing").toBe(1);
        expect.soft(after.name, "its idle name comes back").toBe(idle.name);
        expect(end, "the focus is off the page body").not.toBe("BODY");
      },
      SIZE
    );
  });
