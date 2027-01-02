/** @stack real the case seeds a thread with a check-in and a reminder, and refuses one later read of the open thread. */
import { setLiveSessions } from "./agents";
import { createIssue, createProject, putProjectAccessPerson } from "./api";
import { issueCheckIn, moveCheckInClock, recordReminder, turnOnCheckIn } from "./check-ins";
import { untilRoutesSeeRequests } from "./held-press";
import { inboxPane, selectRow } from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { sql } from "./psql";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

const SIZE = { viewport: { height: 900, width: 1440 } };

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}`;
  });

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

// SLOW(>=2s): an open thread whose later read is refused.
for (const read of ["check_in_reminders", "check_in"] as const)
  for (const from of ["the check-in's line", "the reminder"] as const)
    test(`own thread parts: an open thread keeps its check-in and its reminder when Dispatch refuses the read of ${read} alone, with the focus on ${from}`, async ({
      browser,
    }) => {
      test.setTimeout(90_000);
      const { thread } = await remindedThread();
      await withAlice(
        browser,
        async (page) => {
          const { foot, line, pane } = await openReminded(page, thread);
          const state = await failReads(page, thread, [read], 403);
          const own = (from === "the reminder" ? line : foot).getByRole("button").first();
          await own.focus();
          const focus = await at(page);
          const before = (await pane.innerText()).length;
          await putProjectAccessPerson("CORE", "mallory@example.com", { login: "alice" });
          await expect
            .poll(() => state.met[read] ?? 0, { message: "STEP it is read again", timeout: 20_000 })
            .toBeGreaterThan(0);
          const seen: string[] = [];
          for (const until = Date.now() + 7_000; Date.now() < until; ) {
            const now = `${await foot.count()} foot, ${await line.count()} reminder, focus ${await at(page)}`;
            if (seen.at(-1) !== now) seen.push(now);
            await page.waitForTimeout(100);
          }
          console.log(
            `READ thread parts ${read} from ${from}: ${seen.join(" > ")} | text ${before} > ${(await pane.innerText()).length} | alerts ${JSON.stringify(await pane.getByRole("alert").allInnerTexts())} | reads ${JSON.stringify(state.met)}`
          );
          expect
            .soft(
              seen.filter((each) => !each.startsWith("1 foot, 1 reminder")),
              "both lines stay"
            )
            .toEqual([]);
          expect
            .soft(await pane.innerText(), "the thread stays")
            .toContain("The checks are running.");
          expect.soft(await pane.getByRole("alert").count(), "no line says it").toBe(0);
          expect(await at(page), "the focus stays where it was").toBe(focus);
        },
        SIZE
      );
    });
