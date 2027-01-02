/** @stack real the check-in, its thread and the Inbox are the server's; the case holds one write, or fails the later reads of the filter Check-in. */
import { setLiveSessions } from "./agents";
import { createComment, createIssue, createProject, putProjectAccessPerson } from "./api";
import { turnOnCheckIn } from "./check-ins";
import { afterPress, untilRoutesSeeRequests } from "./held-press";
import { inboxPane, inboxRow, selectRow } from "./inbox-pane";
import {
  asSession,
  OTHER_SESSION,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { sql } from "./psql";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

const SIZE = { viewport: { height: 900, width: 1440 } };

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 50)}`;
  });

interface Seeded {
  readonly issueKey: string;
  readonly other: string;
  readonly thread: string;
}

async function seed(on: boolean): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Calendar release" });
  const thread = await seedCommentThread(issue.key, "What is ready?", "The checks are running.");
  const other = await seedCommentThread(issue.key, "Who reviews it?", "I ask for a review.");
  if (on) await turnOnCheckIn("alice", issue.key, thread, THREAD_SESSION.session_id);
  return { issueKey: issue.key, other, thread };
}

async function personsThread(): Promise<string> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Calendar export" });
  const { id } = await createComment(issue.key, { body: "Which fields are exported?" });
  await createComment(issue.key, { body: "All of them.", reply_to: id }, { login: "bob" });
  return id;
}

async function openThread(page: Page, thread: string): Promise<Locator> {
  await page.goto("/");
  await selectRow(page, replyRowId(thread));
  return inboxPane(page);
}

async function footMenu(page: Page, pane: Locator): Promise<Locator> {
  await pane.locator("[data-check-in-foot-line]").getByRole("button").press("Enter");
  const menu = page.getByRole("menu", { exact: true, name: "Check-in" });
  await expect(menu).toBeVisible();
  return menu;
}

async function moreMenu(pane: Locator): Promise<Locator> {
  await pane.locator("[data-ask-more]").first().press("Enter");
  const menu = pane.locator("[data-ask-more-menu]").first();
  await expect(menu).toBeVisible();
  return menu;
}

const BUTTONS: Record<string, (page: Page) => Promise<Locator>> = {
  "Get a check-in of its dialog": async (page) => {
    const pane = await openThread(page, await personsThread());
    await (await moreMenu(pane)).getByRole("menuitem", { name: "Get a check-in…" }).press("Enter");
    return page
      .getByRole("dialog", { name: "The agent for this check-in" })
      .getByRole("button", { exact: true, name: "Get a check-in" });
  },
  "Save of the agent": async (page) => {
    const pane = await openThread(page, (await seed(true)).thread);
    await (await footMenu(page, pane))
      .getByRole("menuitem", { name: /^Agent: Release bot/u })
      .press("Enter");
    const dialog = page.getByRole("dialog", { name: "The agent for this check-in" });
    await dialog.getByRole("button", { name: /Release bot/u }).click();
    await page.getByRole("option", { name: /Review bot/u }).click();
    return dialog.getByRole("button", { exact: true, name: "Save" });
  },
  "Save of the question": async (page) => {
    const pane = await openThread(page, (await seed(true)).thread);
    await (await footMenu(page, pane))
      .getByRole("menuitem", { exact: true, name: "Edit the question…" })
      .press("Enter");
    const dialog = page.getByRole("dialog", { name: "The question for this check-in" });
    await dialog.getByLabel("Question").fill("Which package is ready to ship?");
    return dialog.getByRole("button", { exact: true, name: "Save" });
  },
};

async function holdWrite(page: Page, answer: "refused" | "taken") {
  const gate = Promise.withResolvers<void>();
  const sent: string[] = [];
  await page.route(/\/api\/v2\/issues\/[^/]+$/u, async (route) => {
    if (route.request().method() === "GET") return route.fallback();
    sent.push(route.request().method());
    await gate.promise;
    return answer === "taken"
      ? route.fallback()
      : route.fulfill({ json: { code: "FORBIDDEN", error: "Not now." }, status: 403 });
  });
  await untilRoutesSeeRequests(page);
  return { gate, sent };
}

// SLOW(>=2s): one page whose write is held for a moment and then refused.
for (const [name, open] of Object.entries(BUTTONS))
  test(`check-ins: ${name} keeps the focus and says in its own words that its write runs, and its idle words again once it is refused`, async ({
    browser,
  }) => {
    test.setTimeout(60_000);
    await withAlice(
      browser,
      async (page) => {
        const control = await open(page);
        await expect(control, "STEP the button is drawn").toBeVisible();
        const { gate, sent } = await holdWrite(page, "refused");
        const pressed = await control.elementHandle();
        if (pressed === null) throw new Error("STEP the button is gone");
        const read = () =>
          pressed.evaluate((node) => ({
            focused: node === document.activeElement,
            native: node.matches(":disabled"),
            text: (node.textContent ?? "").replace(/\s+/gu, " ").trim(),
          }));
        const idle = await read();
        await control.focus();
        await page.keyboard.press("Enter");
        await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
        await afterPress(page);
        const busy = await read();
        await page.keyboard.press("Enter");
        await afterPress(page);
        const writes = sent.length;
        gate.resolve();
        await page.waitForTimeout(1_200);
        const after = await read();
        console.log(
          `SAID checkin ${name}: idle "${idle.text}" | busy "${busy.text}" focused ${busy.focused} native ${busy.native} | sent ${writes} | after "${after.text}" focus ${await at(page)} | alerts ${JSON.stringify(await page.getByRole("alert").allInnerTexts())}`
        );
        expect
          .soft(busy.text, "the button's own words say that the write runs")
          .toMatch(/ing\b.*…/u);
        expect.soft(busy.focused, "the focus stays on it").toBe(true);
        expect.soft(busy.native, "it is not natively disabled").toBe(false);
        expect.soft(writes, "a second press sends nothing").toBe(1);
        expect.soft(after.text, "its idle words come back").toBe(idle.text);
        expect(after.focused, "the focus is still on it after the refusal").toBe(true);
      },
      SIZE
    );
  });

const CHOICES: Record<string, (page: Page) => Promise<Locator>> = {
  "Every 4 hours": async (page) =>
    (await footMenu(page, await openThread(page, (await seed(true)).thread))).getByRole(
      "menuitemradio",
      { exact: true, name: "Every 4 hours" }
    ),
  "Every 2 hours of a new one": async (page) =>
    (await moreMenu(await openThread(page, (await seed(false)).thread))).getByRole("menuitem", {
      exact: true,
      name: "Every 2 hours",
    }),
  "Move it here": async (page) =>
    (await moreMenu(await openThread(page, (await seed(true)).other))).getByRole("menuitem", {
      exact: true,
      name: "Move it here",
    }),
  Pause: async (page) =>
    (await footMenu(page, await openThread(page, (await seed(true)).thread))).getByRole(
      "menuitem",
      { exact: true, name: "Pause" }
    ),
  "Turn off": async (page) =>
    (await footMenu(page, await openThread(page, (await seed(true)).thread))).getByRole(
      "menuitem",
      { exact: true, name: "Turn off" }
    ),
};

const BUSY: Record<string, string> = {
  "Every 2 hours of a new one": "Every 2 hours: saving…",
  "Every 4 hours": "Saving…",
  "Move it here": "Moving it here…",
  Pause: "Saving…",
  "Turn off": "Saving…",
};

// SLOW(>=2s): one page whose write is held for a moment and then answered.
for (const [name, open] of Object.entries(CHOICES))
  for (const answer of ["refused", "taken"] as const)
    test(`check-ins: ${name} by key keeps the focus off the page body while its write runs and once it is ${answer}`, async ({
      browser,
    }) => {
      test.setTimeout(60_000);
      await withAlice(
        browser,
        async (page) => {
          const item = await open(page);
          await expect(item, "STEP the choice is drawn").toBeVisible();
          const { gate, sent } = await holdWrite(page, answer);
          await item.focus();
          await page.keyboard.press("Enter");
          await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
          await page.waitForTimeout(700);
          const during = await at(page);
          const pane = inboxPane(page);
          const words = (await pane.locator("[data-check-in-foot-line]").allInnerTexts()).join(" ");
          const more = (await pane.locator("[data-ask-more-menu]").allInnerTexts())
            .join(" ")
            .replace(/\s+/gu, " ");
          gate.resolve();
          await page.waitForTimeout(2_000);
          const end = await at(page);
          const later = (
            await pane.locator("[data-check-in-foot-line], [data-ask-more-menu]").allInnerTexts()
          )
            .join(" ")
            .replace(/\s+/gu, " ");
          console.log(
            `SAID checkin ${name} ${answer}: during ${during} | foot ${words} | menu ${more.slice(0, 120)} | sent ${sent.join()} | end ${end} | later ${later.slice(0, 120)}`
          );
          expect.soft(during, "while the write runs").not.toBe("BODY");
          expect.soft(`${words} ${more}`, "its words say that it runs").toContain(BUSY[name]);
          expect
            .soft(later, "no busy words once it is answered")
            .not.toMatch(/(?:Saving|saving|Moving it here)…/u);
          if (name === "Move it here" || name === "Every 2 hours of a new one")
            expect.soft(more.split("…").length - 1, "one row alone says it").toBe(1);
          expect(end, "once it is answered").not.toBe("BODY");
        },
        SIZE
      );
    });

const LATER = ["gets no answer", "is refused", "answers late"] as const;

// SLOW(>=2s): the Inbox with one filter, whose later read fails with its own retries.
for (const cause of ["a reply", "a change of access"] as const)
  for (const later of LATER)
    test(`check-ins: the Inbox with the filter Check-in, whose read after ${cause} ${later}, ${later === "is refused" ? "gives its rows up to the error" : "keeps its rows"}`, async ({
      browser,
    }) => {
      test.setTimeout(90_000);
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Review calendar imports" });
      const quiet = (await createComment(issue.key, { body: "Report on the review here." })).id;
      await turnOnCheckIn("alice", issue.key, quiet, THREAD_SESSION.session_id);
      if (cause === "a change of access") {
        await sql("update projects set owner = 'alice', visibility = 'private' where key = 'CORE'");
        await putProjectAccessPerson("CORE", "bob@example.com", { login: "alice" });
      }
      await withAlice(
        browser,
        async (page) => {
          const state = { fail: false, met: 0 };
          const hold = Promise.withResolvers<void>();
          await page.route(
            ({ pathname, search }) =>
              /\/me\/inbox$/u.test(pathname) && /check_ins=(?:true|1)/u.test(search),
            async (route) => {
              if (!state.fail) return route.fallback();
              state.met += 1;
              if (later === "answers late") {
                await hold.promise;
                return route.fallback();
              }
              return later === "is refused"
                ? route.fulfill({ json: { code: "FORBIDDEN", error: "no" }, status: 403 })
                : route.fulfill({ json: { code: "UNAVAILABLE", error: "starting" }, status: 503 });
            }
          );
          await page.goto("/?type=check-in");
          const row = inboxRow(page, replyRowId(quiet));
          await expect(row, "STEP the row is drawn").toBeVisible();
          await page.waitForTimeout(2_500);
          await row.locator("a, button").first().focus();
          const before = await at(page);
          state.fail = true;
          if (cause === "a reply")
            await createComment(
              issue.key,
              { body: "I have read it.", reply_to: quiet },
              { login: "bob" }
            );
          else await putProjectAccessPerson("CORE", "mallory@example.com", { login: "alice" });
          await expect
            .poll(() => state.met, { message: "STEP the filter reads again", timeout: 20_000 })
            .toBeGreaterThan(0);
          const seen: string[] = [];
          const until = Date.now() + (later === "gets no answer" ? 12_000 : 3_000);
          while (Date.now() < until) {
            const now = `${await row.count()} row, focus ${await at(page)}`;
            if (seen.at(-1) !== now) seen.push(now);
            await page.waitForTimeout(100);
          }
          const alerts = (
            await page.getByRole("alert").filter({ visible: true }).allInnerTexts()
          ).map((words) => words.replace(/\s+/gu, " ").slice(0, 90));
          console.log(
            `SAID checkin list ${cause} ${later}: from ${before} | ${seen.join(" > ")} | alerts ${JSON.stringify(alerts)} | reads ${state.met}`
          );
          if (later === "is refused") {
            expect(seen.at(-1), "a refused list goes").toMatch(/^0 row/u);
            expect(alerts.length, "an error says so").toBeGreaterThan(0);
            return;
          }
          expect
            .soft(
              seen.filter((each) => each.startsWith("0 row")),
              "the rows stay"
            )
            .toEqual([]);
          expect
            .soft(
              seen.filter((each) => each.endsWith("BODY")),
              "the focus stays"
            )
            .toEqual([]);
          if (later === "gets no answer")
            expect.soft(alerts, "one line with Retry").toEqual([expect.stringContaining("Retry")]);
          state.fail = false;
          hold.resolve();
          const retry = page.getByRole("button", { name: /^Retry/u }).first();
          if (later === "gets no answer" && (await retry.count()) > 0) {
            await retry.focus();
            await page.keyboard.press("Enter");
          }
          await page.waitForTimeout(3_000);
          await expect(page.getByRole("alert").filter({ visible: true })).toHaveCount(0);
          await expect(row, "the row is there at the end").toBeVisible();
          expect(await at(page), "the focus at the end").not.toBe("BODY");
        },
        SIZE
      );
    });

// SLOW(>=2s): one page with a dialog opened from a menu.
for (const by of ["Enter", "mouse"] as const)
  test(`check-ins: "Use the usual question" by ${by} leaves the focus on a control of its dialog`, async ({
    browser,
  }) => {
    await withAlice(
      browser,
      async (page) => {
        const save = await BUTTONS["Save of the question"]?.(page);
        if (save === undefined) throw new Error("STEP the dialog has no Save");
        const dialog = page.getByRole("dialog", { name: "The question for this check-in" });
        const usual = dialog.getByRole("button", { name: "Use the usual question" });
        if (by === "Enter") await usual.press("Enter");
        else await usual.click();
        await expect(usual, "STEP the button goes").toHaveCount(0);
        await page.waitForTimeout(600);
        const where = await at(page);
        const inside = await dialog.evaluate((node) => node.contains(document.activeElement));
        console.log(`SAID checkin usual ${by}: focus ${where} inside ${inside}`);
        expect(where).not.toBe("BODY");
        expect(inside, "the focus is in the dialog").toBe(true);
        await expect(save).toBeVisible();
      },
      SIZE
    );
  });

// SLOW(>=2s): one page whose write lands at once and is answered later than its live event.
for (const name of ["Move it here", "Every 2 hours of a new one", "Turn off"] as const)
  test(`check-ins: ${name} by key keeps the focus off the page body when the live event comes before the write's answer`, async ({
    browser,
  }) => {
    test.setTimeout(60_000);
    await withAlice(
      browser,
      async (page) => {
        const item = await CHOICES[name]?.(page);
        if (item === undefined) throw new Error("STEP no such choice");
        await expect(item, "STEP the choice is drawn").toBeVisible();
        const gate = Promise.withResolvers<void>();
        let landed = 0;
        await page.route(/\/api\/v2\/issues\/[^/]+$/u, async (route) => {
          if (route.request().method() === "GET") return route.fallback();
          const response = await route.fetch();
          landed += 1;
          await gate.promise;
          return route.fulfill({ response });
        });
        await untilRoutesSeeRequests(page);
        const pressed = await item.elementHandle();
        await item.focus();
        await page.keyboard.press("Enter");
        await expect.poll(() => landed, { message: "STEP the write has landed" }).toBe(1);
        const seen: string[] = [];
        const look = async (ms: number) => {
          const until = Date.now() + ms;
          while (Date.now() < until) {
            const now = await at(page);
            if (seen.at(-1) !== now) seen.push(now);
            await page.waitForTimeout(50);
          }
        };
        await look(4_000);
        const during = seen.at(-1);
        const stands =
          pressed !== null &&
          (await pressed.evaluate((node) => node.isConnected && node === document.activeElement));
        const words = (
          await inboxPane(page)
            .locator("[data-check-in-foot-line], [data-ask-more-menu]")
            .allInnerTexts()
        )
          .join(" ")
          .replace(/\s+/gu, " ");
        gate.resolve();
        await look(2_000);
        console.log(
          `SAID checkin event-first ${name}: ${seen.join(" > ")} | during ${during} | the pressed row has the focus ${stands} | words ${words.slice(0, 120)}`
        );
        expect.soft(seen, "never the page body before the answer").not.toContain("BODY");
        if (name !== "Turn off") {
          expect.soft(stands, "the pressed row stays, with the focus").toBe(true);
          expect.soft(words, "and with its busy words").toContain(BUSY[name]);
          expect.soft(seen.at(-1), "then the focus is on More").toBe("BUTTON More");
        }
        expect(seen.at(-1), "once it is answered").not.toBe("BODY");
      },
      SIZE
    );
  });

// SLOW(>=2s): an open thread whose later read fails with its own retries.
for (const read of ["the thread", "the check-in"] as const)
  for (const answer of [403, 503] as const)
    test(`check-ins: the line under an open thread ${answer === 403 ? "goes" : "stays"} when the next read of ${read} answers ${answer}`, async ({
      browser,
    }) => {
      test.setTimeout(90_000);
      const { issueKey, thread } = await seed(true);
      if (read === "the check-in")
        await sql("update projects set owner = 'alice', visibility = 'private' where key = 'CORE'");
      await withAlice(
        browser,
        async (page) => {
          const pane = await openThread(page, thread);
          const foot = pane.locator("[data-check-in-foot-line]");
          await expect(foot, "STEP the line is drawn").toContainText(/Next check-in/u);
          await page.waitForTimeout(2_500);
          const state = { met: 0 };
          await page.route("**/api/**", async (route) => {
            const { pathname, searchParams } = new URL(route.request().url());
            const own =
              read === "the thread"
                ? pathname.endsWith(`/comments/${thread}`)
                : /\/issues\/[^/]+$/u.test(pathname) &&
                  searchParams.getAll("include").includes("check_in");
            if (route.request().method() !== "GET" || !own) return route.fallback();
            state.met += 1;
            return answer === 403
              ? route.fulfill({ json: { code: "FORBIDDEN", error: "no" }, status: 403 })
              : route.fulfill({ json: { code: "UNAVAILABLE", error: "starting" }, status: 503 });
          });
          await untilRoutesSeeRequests(page);
          await foot.getByRole("button").focus();
          if (read === "the check-in")
            await putProjectAccessPerson("CORE", "mallory@example.com", { login: "alice" });
          else
            await createComment(
              issueKey,
              { body: "One more check is running.", reply_to: thread },
              asSession()
            );
          await expect
            .poll(() => state.met, { message: "STEP it is read again", timeout: 20_000 })
            .toBeGreaterThan(0);
          const seen: string[] = [];
          const until = Date.now() + (answer === 503 ? 12_000 : 4_000);
          while (Date.now() < until) {
            const now = `${await foot.count()} line, focus ${await at(page)}`;
            if (seen.at(-1) !== now) seen.push(now);
            await page.waitForTimeout(100);
          }
          const alerts = (
            await page.getByRole("alert").filter({ visible: true }).allInnerTexts()
          ).map((words) => words.replace(/\s+/gu, " ").slice(0, 90));
          console.log(
            `SAID checkin foot ${read} ${answer}: ${seen.join(" > ")} | alerts ${JSON.stringify(alerts)} | reads ${state.met}`
          );
          if (answer === 403) {
            expect.soft(seen.at(-1), "no line, no menu").toMatch(/^0 line/u);
            expect(seen.at(-1), "the focus is on a control or the thread").not.toMatch(/BODY$/u);
          } else {
            expect(
              seen.filter((each) => each.startsWith("0 line")),
              "the line stays"
            ).toEqual([]);
            expect(
              seen.filter((each) => each.endsWith("BODY")),
              "the focus stays"
            ).toEqual([]);
          }
        },
        SIZE
      );
    });

const rowsOf = (menu: Locator) =>
  menu.getByRole("menuitem").evaluateAll((items) =>
    items.map((item) => ({
      busy: item.getAttribute("aria-busy"),
      held: item.getAttribute("aria-disabled"),
      text: (item.textContent ?? "").replace(/\s+/gu, " ").trim(),
    }))
  );

// SLOW(>=2s): one page whose write lands at once and is answered later than its live event.
for (const name of ["Every 2 hours of a new one", "Move it here"] as const)
  for (const event of ["before the live event", "through the live event"] as const)
    test(`check-ins: More opened again while ${name} is out says so on the pressed row alone and keeps the focus there, ${event}`, async ({
      browser,
    }) => {
      test.setTimeout(60_000);
      await withAlice(
        browser,
        async (page) => {
          const item = await CHOICES[name]?.(page);
          if (item === undefined) throw new Error("STEP no such choice");
          await expect(item, "STEP the choice is drawn").toBeVisible();
          const pane = inboxPane(page);
          const menu = pane.locator("[data-ask-more-menu]").first();
          const idle = await rowsOf(menu);
          const go = Promise.withResolvers<void>();
          const gate = Promise.withResolvers<void>();
          const count = { landed: 0, sent: 0 };
          await page.route(/\/api\/v2\/issues\/[^/]+$/u, async (route) => {
            if (route.request().method() === "GET") return route.fallback();
            count.sent += 1;
            await go.promise;
            const response = await route.fetch();
            count.landed += 1;
            await gate.promise;
            return route.fulfill({ response });
          });
          await untilRoutesSeeRequests(page);
          await item.focus();
          await page.keyboard.press("Enter");
          await expect.poll(() => count.sent, { message: "STEP one write goes out" }).toBe(1);
          await page.keyboard.press("Escape");
          await expect(menu, "STEP Escape closes the menu").toBeHidden();
          const closed = await at(page);
          await moreMenu(pane);
          const pressed = menu.getByRole("menuitem", { exact: true, name: BUSY[name] ?? "" });
          const found = await pressed.count();
          const busy = await rowsOf(menu);
          const seen: string[] = [];
          if (found === 1) {
            await pressed.focus();
            if (event === "through the live event") {
              go.resolve();
              await expect.poll(() => count.landed, { message: "STEP it has landed" }).toBe(1);
            }
            const until = Date.now() + 4_000;
            while (Date.now() < until) {
              const now = await at(page);
              if (seen.at(-1) !== now) seen.push(now);
              await page.waitForTimeout(50);
            }
            await page.keyboard.press("Enter");
            await afterPress(page);
          }
          const later = (await menu.isHidden()) ? [] : await rowsOf(menu);
          const sent = count.sent;
          go.resolve();
          gate.resolve();
          await page.waitForTimeout(2_000);
          const end = await at(page);
          console.log(
            `SAID checkin again ${name}, ${event}: closed ${closed} | rows ${JSON.stringify(busy.map(({ text }) => text))} | focus ${seen.join(" > ")} | then ${JSON.stringify(later.map(({ text }) => text))} | sent ${sent} | end ${end}`
          );
          const want = idle.map(({ text }) =>
            text === name.replace(" of a new one", "") ? BUSY[name] : text
          );
          expect.soft(closed, "after Escape").not.toBe("BODY");
          expect
            .soft(
              busy.map(({ text }) => text),
              "the pressed row alone says so"
            )
            .toEqual(want);
          expect.soft(seen, "the focus stays on the pressed row").toEqual([`BUTTON ${BUSY[name]}`]);
          expect
            .soft(
              later.map(({ text }) => text),
              "and its words stay"
            )
            .toEqual(want);
          expect.soft(sent, "a second press sends nothing").toBe(1);
          expect(end, "once it is answered").not.toBe("BODY");
        },
        SIZE
      );
    });

// SLOW(>=2s): one page whose write is held while the reader opens another thread.
test('check-ins: while Pause of the line is out, "Move it here" in another thread\'s More is held with its own words, and free once Pause is refused', async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await withAlice(
    browser,
    async (page) => {
      const { other, thread } = await seed(true);
      const pane = await openThread(page, thread);
      const pause = (await footMenu(page, pane)).getByRole("menuitem", {
        exact: true,
        name: "Pause",
      });
      const { gate, sent } = await holdWrite(page, "refused");
      await pause.press("Enter");
      await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
      await selectRow(page, replyRowId(other));
      const menu = await moreMenu(pane);
      const move = menu.getByRole("menuitem", { name: /^Mov(?:e|ing) it here/u });
      await expect(move, "STEP the row is drawn").toBeVisible();
      const held = (await rowsOf(menu)).find(({ text }) => text.startsWith("Mov"));
      await move.focus();
      await page.keyboard.press("Enter");
      await afterPress(page);
      const during = await at(page);
      const writes = sent.length;
      gate.resolve();
      await page.waitForTimeout(2_000);
      const after = (await menu.isHidden())
        ? undefined
        : (await rowsOf(menu)).find(({ text }) => text.startsWith("Mov"));
      const end = await at(page);
      console.log(
        `SAID checkin beside Pause: ${JSON.stringify(held)} focus ${during} sent ${writes} | after ${JSON.stringify(after)} focus ${end}`
      );
      expect.soft(held?.text, "it keeps its own words").toBe("Move it here");
      expect.soft(held?.held, "it is held").toBe("true");
      expect.soft(writes, "a press on it sends nothing").toBe(1);
      expect.soft(during, "the focus stays on it").toBe("BUTTON Move it here");
      if (after !== undefined) expect.soft(after.held, "it is free again").not.toBe("true");
      expect(end).not.toBe("BODY");
    },
    SIZE
  );
});
