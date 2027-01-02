/** @stack real each row seeds its own page; the case holds one write and then refuses it, or fails one later read of an open thread. */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createPriority,
  createProject,
  putProjectAccessPerson,
} from "./api";
import { issueCheckIn, moveCheckInClock, recordReminder, turnOnCheckIn } from "./check-ins";
import { afterPress, untilRoutesSeeRequests } from "./held-press";
import { inboxPane, selectRow } from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { sql } from "./psql";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

const SIZE = { viewport: { height: 900, width: 1440 } };

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}`;
  });

const words = (control: Locator) =>
  control.evaluate((node) => ({
    busy: node.getAttribute("aria-busy"),
    held: node.getAttribute("aria-disabled"),
    label: node.getAttribute("aria-label"),
    native: node.matches(":disabled"),
    text: (node.textContent ?? "").replace(/\s+/gu, " ").trim(),
  }));

async function holdPatch(page: Page, key: string) {
  const gate = Promise.withResolvers<void>();
  const sent: string[] = [];
  await page.route(new RegExp(`/issues/${key}$`, "u"), async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    sent.push(route.request().postData() ?? "");
    await gate.promise;
    return route.fulfill({ json: { code: "FORBIDDEN", error: "Not now." }, status: 403 });
  });
  await untilRoutesSeeRequests(page);
  return { gate, sent };
}

// SLOW(>=2s): one page whose write is held for a moment and then refused.
test("three places: the + of Priorities on the old issue page says that it saves while its write runs, and is idle again once it is refused", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  await createPriority({ title: "Ship the daemon" });
  const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
  await withAlice(
    browser,
    async (page) => {
      await page.goto(`/issues/${issue.key}`);
      const details = await openIssueDetails(page);
      const control = details.getByRole("button", { exact: true, name: "Edit priorities" });
      await expect(control, "STEP the button is drawn").toBeVisible();
      const node = await control.elementHandle();
      if (node === null) throw new Error("STEP no button");
      const idle = await words(control);
      const { gate, sent } = await holdPatch(page, issue.key);
      await control.focus();
      await page.keyboard.press("Enter");
      const option = page
        .getByRole("listbox", { name: "Priorities options" })
        .getByRole("option")
        .first();
      await option.click();
      await expect(option, "STEP it is ticked").toHaveAttribute("aria-selected", "true");
      await page.keyboard.press("Escape");
      await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
      await afterPress(page);
      const read = () =>
        node.evaluate((each) => ({
          busy: each.getAttribute("aria-busy"),
          focused: each === document.activeElement,
          label: each.getAttribute("aria-label"),
          native: each.matches(":disabled"),
          stands: each.isConnected,
          text: (each.textContent ?? "").replace(/\s+/gu, " ").trim(),
        }));
      const busy = await read();
      const line = (await details.innerText()).replace(/\s+/gu, " ").slice(0, 260);
      await page.keyboard.press("Enter");
      await afterPress(page);
      const opened = await page.getByRole("listbox", { name: "Priorities options" }).count();
      gate.resolve();
      await expect(details.getByRole("alert"), "STEP the refusal is said").toBeVisible();
      await page.waitForTimeout(600);
      const after = await read();
      console.log(
        `SAID place priorities: idle "${idle.text}" [${idle.label}] | busy "${busy.text}" [${busy.label}] aria-busy ${busy.busy} focused ${busy.focused} native ${busy.native} | sent ${sent.length} opened ${opened} | after "${after.text}" [${after.label}] focus ${await at(page)} | line ${line}`
      );
      expect
        .soft(`${busy.text} ${busy.label}`, "its own words say that it saves")
        .toMatch(/saving/iu);
      expect.soft(line, "a reader sees that it saves").toMatch(/saving/iu);
      expect.soft(busy.focused, "the focus stays on it").toBe(true);
      expect.soft(busy.native, "it is not natively disabled").toBe(false);
      expect.soft([sent.length, opened], "a second press does nothing").toEqual([1, 0]);
      expect
        .soft([after.text, after.label], "its idle words come back")
        .toEqual([idle.text, idle.label]);
      expect(await at(page)).not.toBe("BODY");
    },
    SIZE
  );
});

const FAILS = {
  "all three reads get": ["thread", "check_in", "check_in_reminders"],
  "the check-in's read alone gets": ["check_in"],
  "the reminders' read alone gets": ["check_in_reminders"],
  "the thread's own read alone gets": ["thread"],
} as const;

async function remindedThread(): Promise<{ readonly key: string; readonly thread: string }> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Calendar release" });
  const thread = await seedCommentThread(issue.key, "What is ready?", "The checks are running.");
  await turnOnCheckIn("alice", issue.key, thread, THREAD_SESSION.session_id);
  const on = (await issueCheckIn(issue.key)).check_in;
  if (on === null) throw new Error("STEP no check-in");
  await moveCheckInClock(on.interval_hours * 3600 + 60);
  const recorded = await recordReminder(issue.key, THREAD_SESSION.session_id, on.id);
  if (!recorded.ok) throw new Error(`STEP no reminder: ${recorded.status} ${recorded.code}`);
  await sql("update projects set owner = 'alice', visibility = 'private' where key = 'CORE'");
  return { key: issue.key, thread };
}

async function openReminded(page: Page, thread: string) {
  await page.goto("/");
  await selectRow(page, replyRowId(thread));
  const pane = inboxPane(page);
  const foot = pane.locator("[data-check-in-foot-line]");
  const line = pane.locator("[data-check-in-line]");
  await expect(foot, "STEP the check-in is drawn").toHaveCount(1);
  await expect(line, "STEP the reminder is drawn").toHaveCount(1);
  await page.waitForTimeout(2_500);
  return { foot, line, pane };
}

async function failReads(page: Page, thread: string, fails: readonly string[], status: 403 | 503) {
  const state = { fail: true, met: {} as Record<string, number> };
  await page.route("**/api/**", async (route) => {
    const { pathname, searchParams } = new URL(route.request().url());
    const asks = pathname.endsWith(`/comments/${thread}`)
      ? "thread"
      : /\/issues\/[^/]+$/u.test(pathname)
        ? searchParams.getAll("include").join()
        : "";
    if (route.request().method() !== "GET" || !fails.includes(asks)) return route.fallback();
    state.met[asks] = (state.met[asks] ?? 0) + 1;
    if (!state.fail) return route.fallback();
    return route.fulfill({
      json: { code: status === 403 ? "FORBIDDEN" : "UNAVAILABLE", error: "no" },
      status,
    });
  });
  await untilRoutesSeeRequests(page);
  return state;
}

test.afterEach(async () => moveCheckInClock(0));

// SLOW(>=2s): an open thread whose later reads get no answer through their own retries.
for (const [name, fails] of Object.entries(FAILS))
  test(`three places: an open thread with a check-in keeps the check-in, its reminder and the focus when ${name} no answer, and ${(fails as readonly string[]).includes("thread") ? "says once that the thread may be old, with a Retry that takes the line away" : "says nothing"}`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const own = (fails as readonly string[]).includes("thread");
    const { key, thread } = await remindedThread();
    await withAlice(
      browser,
      async (page) => {
        const { foot, line, pane } = await openReminded(page, thread);
        const state = await failReads(page, thread, fails, 503);
        await (name.startsWith("the reminders") ? line : foot).getByRole("button").first().focus();
        if (own) await createComment(key, { body: "One more word.", reply_to: thread });
        if (fails.length !== 1 || !own)
          await putProjectAccessPerson("CORE", "mallory@example.com", { login: "alice" });
        for (const each of fails)
          await expect
            .poll(() => state.met[each] ?? 0, {
              message: `STEP ${each} is read again`,
              timeout: 20_000,
            })
            .toBeGreaterThan(0);
        const seen: string[] = [];
        const look = async (ms: number) => {
          const until = Date.now() + ms;
          while (Date.now() < until) {
            const now = `${await foot.count()} foot, ${await line.count()} reminder, focus ${await at(page)}`;
            if (seen.at(-1) !== now) seen.push(now);
            await page.waitForTimeout(100);
          }
        };
        await look(12_000);
        const said = (await pane.getByRole("alert").filter({ visible: true }).allInnerTexts()).map(
          (text) => text.replace(/\s+/gu, " ").trim()
        );
        const failed = { ...state.met };
        state.fail = false;
        const retry = pane.getByRole("button", { name: /^Retry/u });
        const retries = await retry.count();
        if (retries > 0) {
          await retry.first().focus();
          await page.keyboard.press("Enter");
          await look(4_000);
        }
        const left = await pane.getByRole("alert").filter({ visible: true }).count();
        const end = await at(page);
        console.log(
          `SAID place thread, ${name}: ${seen.join(" > ")} | said ${JSON.stringify(said)} | Retry ${retries} | reads ${JSON.stringify(failed)} then ${JSON.stringify(state.met)} | left ${left} | foot ${await foot.innerText()} | end ${end}`
        );
        expect
          .soft(said, own ? "one line says that the thread may be old" : "nothing is said")
          .toEqual(own ? [expect.stringMatching(/^Could not refresh this thread\b.*Retry/u)] : []);
        expect
          .soft(
            seen.filter((each) => /^0 foot|, 0 reminder|BODY$/u.test(each)),
            "the check-in, its reminder and the focus stay"
          )
          .toEqual([]);
        expect.soft(left, "the line goes once the thread's read has answered").toBe(0);
        if (own)
          expect
            .soft(state.met["thread"] ?? 0, "Retry reads the thread again")
            .toBeGreaterThan(failed["thread"] ?? 0);
        expect(end).not.toBe("BODY");
      },
      SIZE
    );
  });

// SLOW(>=2s): an open thread whose later read is refused.
for (const from of ["the check-in's line", "the reminder"] as const)
  test(`three places: an open thread drops its reminders once Dispatch refuses their read, with the focus on ${from}, and keeps the thread and its check-in`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    const { thread } = await remindedThread();
    await withAlice(
      browser,
      async (page) => {
        const { foot, line, pane } = await openReminded(page, thread);
        const state = await failReads(page, thread, ["check_in_reminders"], 403);
        await (from === "the reminder" ? line : foot).getByRole("button").first().focus();
        await putProjectAccessPerson("CORE", "mallory@example.com", { login: "alice" });
        await expect
          .poll(() => state.met["check_in_reminders"] ?? 0, {
            message: "STEP they are read again",
            timeout: 20_000,
          })
          .toBeGreaterThan(0);
        const seen: string[] = [];
        const until = Date.now() + 4_000;
        while (Date.now() < until) {
          const now = `${await foot.count()} foot, ${await line.count()} reminder, focus ${await at(page)}`;
          if (seen.at(-1) !== now) seen.push(now);
          await page.waitForTimeout(100);
        }
        const thread2 = (await pane.innerText()).includes("The checks are running.");
        console.log(
          `SAID place reminders refused, from ${from}: ${seen.join(" > ")} | thread ${thread2} | alerts ${JSON.stringify(await pane.getByRole("alert").allInnerTexts())} | reads ${JSON.stringify(state.met)}`
        );
        expect
          .soft(seen.at(-1), "the reminder goes, the check-in stays")
          .toMatch(/^1 foot, 0 reminder/u);
        expect.soft(thread2, "the thread stays").toBe(true);
        expect(await at(page), "the focus is on the thread or a control").not.toBe("BODY");
      },
      SIZE
    );
  });

const SAVE = { parent: "save_parent", route: "save_route" } as const;

// SLOW(>=2s): one page whose write is held for a moment and then refused.
for (const editor of ["route", "parent"] as const)
  test(`three places: Save ${editor} of the new issue page, opened again while its write runs, says that it saves, the other Save keeps its words, and it is idle once the write is refused`, async ({
    browser,
  }) => {
    test.setTimeout(60_000);
    await createProject({ key: "CORE", name: "Core" });
    const parent = await createIssue({ project: "CORE", title: "The parent" });
    const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
    await withAlice(
      browser,
      async (page) => {
        await withIssuePage(page.context(), "alice");
        await gotoIssue(page, `/issues/${issue.key}`);
        await openDetails(page);
        const open = async (which: "parent" | "route") => {
          const row = marginShell(page).locator(`[data-details-row="${which}"]`);
          const box = row.getByRole("textbox", { exact: true, name: PROPERTY_LABELS[which] });
          if ((await box.count()) === 0)
            await row.locator('[data-details-opener="control"]').click();
          await expect(box, `STEP the ${which} editor is open`).toBeVisible();
          return { box, save: row.locator('button[type="submit"]') };
        };
        const { gate, sent } = await holdPatch(page, issue.key);
        const own = await open(editor);
        await own.box.fill(editor === "route" ? "role:legion-controller-core" : parent.key);
        const idle = await words(own.save);
        await own.save.focus();
        await page.keyboard.press("Enter");
        await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
        await afterPress(page);
        const landed = await at(page);
        const other = editor === "route" ? "parent" : "route";
        const beside = await words((await open(other)).save);
        const again = await open(editor);
        const busy = await words(again.save);
        await again.save.focus();
        await page.keyboard.press("Enter");
        await afterPress(page);
        const held = await at(page);
        const writes = sent.length;
        gate.resolve();
        await page.waitForTimeout(1_500);
        const end = await at(page);
        const after = await words((await open(editor)).save);
        console.log(
          `SAID place save ${editor}: idle "${idle.text}" | landed ${landed} | other "${beside.text}" busy ${beside.busy} | again "${busy.text}" busy ${busy.busy} held ${busy.held} focus ${held} | sent ${writes} | after "${after.text}" focus ${end}`
        );
        expect.soft(idle.text).toBe(CONTROL_LABELS[SAVE[editor]]);
        expect.soft(landed, "the press that closes the editor").not.toBe("BODY");
        expect.soft(beside.text, "the other Save").toBe(CONTROL_LABELS[SAVE[other]]);
        expect.soft(busy.text, "its own words say that it saves").toMatch(/^Saving\b.*…$/u);
        expect.soft(busy.native, "it is not natively disabled").toBe(false);
        expect.soft(held, "the focus stays on it").toMatch(/^BUTTON Saving/u);
        expect.soft(writes, "a second press sends nothing").toBe(1);
        expect.soft(after.text, "its idle words come back").toBe(idle.text);
        expect(end, "the focus after the refusal").not.toBe("BODY");
      },
      SIZE
    );
  });
