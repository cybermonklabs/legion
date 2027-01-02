/** @stack real the question or thread, its replies and the Inbox are the server's; the case fails the later reads of one item's replies. */
import { setLiveSessions } from "./agents";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { inboxPane, readingView, selectRow } from "./inbox-pane";
import { asSession, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

const AGENT = { actor: { id: "e2e-foot", kind: "session" as const }, as: "agent" as const };
const FIRST = "Reply one: alice asks about the lease.";
const SECOND = "Reply two: the agent answers.";
const LATER = "Reply three: one more from the agent.";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}`;
  });

const KINDS = {
  question: async () => {
    const issue = await createIssue({ project: "CORE", title: "Lease mirror" });
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Keep" }, { label: "Hand back" }], question: "Keep the lease?" },
      AGENT
    );
    await createComment(issue.key, { ask_id: ask.id, body: FIRST }, { login: "alice" });
    await createComment(issue.key, { ask_id: ask.id, body: SECOND }, AGENT);
    return {
      later: () => createComment(issue.key, { ask_id: ask.id, body: LATER }, AGENT),
      read: `/api/v1/asks/${ask.id}`,
      row: ask.id,
      words: "the replies",
    };
  },
  thread: async () => {
    await setLiveSessions([THREAD_SESSION]);
    const issue = await createIssue({ project: "CORE", title: "Lease handover" });
    const root = await createComment(issue.key, { body: "How long does the mirror hold it?" });
    await createComment(issue.key, { body: FIRST, reply_to: root.id });
    await createComment(issue.key, { body: SECOND, reply_to: root.id }, asSession());
    return {
      later: () => createComment(issue.key, { body: LATER, reply_to: root.id }, asSession()),
      read: `/api/v1/comments/${root.id}`,
      row: replyRowId(root.id),
      words: "this thread",
    };
  },
} as const;

async function open(page: Page, kind: keyof typeof KINDS, width: number) {
  await createProject({ key: "CORE", name: "Core" });
  const seeded = await KINDS[kind]();
  const state = { failing: 0, gate: undefined as Promise<void> | undefined, reads: 0 };
  await page.route(
    (url) => url.pathname === seeded.read,
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      state.reads += 1;
      if (state.failing !== 0)
        return route.fulfill({
          json: { code: state.failing === 403 ? "FORBIDDEN" : "UNAVAILABLE", error: "Not now." },
          status: state.failing,
        });
      await state.gate;
      return route.fallback();
    }
  );
  await page.goto("/?assignee=everyone");
  const pane = width >= 1024 ? inboxPane(page) : readingView(page);
  const start = async () => {
    await selectRow(page, seeded.row);
  };
  const line = pane.locator("[data-foot-line]");
  const openReplies = async () => {
    await expect(line, "STEP the foot has its line").toBeVisible({ timeout: 15_000 });
    await page.waitForTimeout(800);
    if ((await line.getAttribute("aria-expanded")) !== "true") await line.click();
    await expect(pane.getByText(SECOND).last(), "STEP the replies are drawn").toBeVisible();
  };
  const drawn = async () => {
    const shown = async (words: string) => {
      const all = pane.getByText(words);
      let count = 0;
      for (let n = 0; n < (await all.count()); n++) if (await all.nth(n).isVisible()) count += 1;
      return count > 0;
    };
    return {
      alerts: (await pane.getByRole("alert").allInnerTexts()).map((each) =>
        each.replace(/\s+/gu, " ").trim()
      ),
      first: await shown(FIRST),
      later: await shown(LATER),
      retries: await pane.getByRole("button", { name: /^Retry/u }).count(),
      second: await shown(SECOND),
    };
  };
  const inSight = (control: Locator) =>
    control.evaluate((each) => {
      const box = each.getBoundingClientRect();
      const top = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
      return top !== null && (each.contains(top) || top.contains(each));
    });
  return { drawn, inSight, line, openReplies, pane, seeded, start, state };
}

for (const kind of ["question", "thread"] as const)
  for (const width of [1440, 390] as const) {
    const size = { viewport: { height: width === 390 ? 844 : 900, width } };
    // SLOW(>=2s): one page whose later read fails until its tries are spent, then is read again by hand.
    for (const ending of [503, 403] as const)
      test(`foot replies: a later read of a ${kind}'s replies ${ending === 503 ? "gets no answer" : "is refused"} at ${width} px, and Retry by key once it has one`, async ({
        browser,
      }) => {
        test.setTimeout(90_000);
        await withAlice(
          browser,
          async (page) => {
            const { drawn, inSight, line, openReplies, pane, seeded, start, state } = await open(
              page,
              kind,
              width
            );
            await start();
            await openReplies();
            await line.focus();
            const before = await at(page);
            state.failing = ending;
            const reads = state.reads;
            await seeded.later();
            await expect
              .poll(() => state.reads, { message: "STEP the live event starts a read" })
              .toBeGreaterThan(reads);
            await page.waitForTimeout(ending === 403 ? 3_000 : 12_000);
            const failed = await drawn();
            const during = await at(page);
            const retry = pane.getByRole("button", { name: /^Retry/u }).first();
            const offered = (await retry.count()) > 0;
            const seen = offered ? await inSight(retry) : false;
            let busy = "";
            let end = during;
            let after = failed;
            if (offered) {
              const gate = Promise.withResolvers<void>();
              state.gate = gate.promise;
              state.failing = 0;
              await retry.focus();
              await page.keyboard.press("Enter");
              await page.waitForTimeout(500);
              busy = await at(page);
              gate.resolve();
              await page.waitForTimeout(2_000);
              after = await drawn();
              end = await at(page);
            }
            console.log(
              `SAID foot ${kind} ${width} ${ending}: ${before} > ${during} | ${JSON.stringify(failed)} retry in sight ${seen} | busy ${busy} | after ${JSON.stringify(after)} end ${end} | reads ${state.reads}`
            );
            expect.soft(failed.alerts.length, "one line").toBe(1);
            if (ending === 503) {
              expect
                .soft(failed.alerts[0], "it says that the replies are old")
                .toContain(`Could not refresh ${seeded.words}. Showing what was last loaded.`);
              expect.soft(failed.second, "the replies stay").toBe(true);
              expect.soft(during, "the focus stays").toBe(before);
              expect.soft([offered, seen], "its Retry is in sight").toEqual([true, true]);
              expect.soft(busy, "Retry keeps the focus and says so").toMatch(/^BUTTON Retrying/u);
              expect.soft(after.alerts, "the line goes").toEqual([]);
              expect.soft(after.later, "the later reply is drawn").toBe(true);
              expect(end, "the focus is off the page body").not.toBe("BODY");
            } else {
              expect.soft(failed.alerts[0], "it is the error").toMatch(/^Could not load/u);
              expect.soft([failed.first, failed.second], "the replies go").toEqual([false, false]);
            }
          },
          size
        );
      });
  }

// SLOW(>=2s): one page whose first read fails until its tries are spent, then is read again by hand.
for (const width of [1440, 390] as const)
  test(`foot replies: a question whose first read of its replies gets no answer at ${width} px offers Retry, which draws them and keeps the focus off the page body`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    await withAlice(
      browser,
      async (page) => {
        const { drawn, pane, start, state } = await open(page, "question", width);
        state.failing = 503;
        await start();
        await page.waitForTimeout(12_000);
        const failed = await drawn();
        const retry = pane.getByRole("button", { name: /^Retry/u }).first();
        await expect(retry, "the foot offers a Retry").toBeVisible();
        state.failing = 0;
        await retry.focus();
        await page.keyboard.press("Enter");
        await page.waitForTimeout(3_000);
        const after = await drawn();
        const end = await at(page);
        console.log(
          `SAID foot first ${width}: ${JSON.stringify(failed)} | after ${JSON.stringify(after)} end ${end} | reads ${state.reads}`
        );
        expect.soft(failed.alerts, "one line, the error").toHaveLength(1);
        expect.soft(failed.alerts[0]).toMatch(/^Could not load the replies\./u);
        expect.soft(after.alerts, "the line goes").toEqual([]);
        expect.soft(await pane.locator("[data-foot-line]").count(), "the replies' line").toBe(1);
        expect(end, "the focus is off the page body").not.toBe("BODY");
      },
      { viewport: { height: width === 390 ? 844 : 900, width } }
    );
  });
