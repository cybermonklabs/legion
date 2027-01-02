/** @stack real Dispatch holds the questions; each case ends one of them by the keys of an issue's Threads tab. */
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { asSession, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { setLiveSessions } from "./agents";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const LIST = "#issue-threads-panel [data-issue-threads-list]";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const row = own.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ?? "";
    const pane = own.closest("[data-testid='inbox-pane'], [data-testid='inbox-reading-view']") !== null;
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 50)}" row ${row} ${pane ? "in the open item" : ""}`;
  });

type Act = "answers" | "declines" | "snoozes";

const QUESTIONS = ["First: ship the ledger?", "Middle: ship the mirror?", "Last: ship the clock?"] as const;

for (const width of [1440, 800])
  for (const section of ["all", "waiting"] as const)
    for (const act of ["snoozes"] as readonly Act[])
      for (const place of ["middle", "last"] as const)
       for (const reach of ["focus", "click", "arrows"] as const) {
        if (width === 800 && place === "last") continue;
        // SLOW(>=2s): a page load, and a question ended by keys alone.
        test(`own Threads tab keys at ${width} px, ${section === "all" ? "every thread" : "what waits on you"}: a person ${act} the ${place} question (${reach}), and the focus is never on the page's body`, async ({ browser }) => {
          test.setTimeout(90_000);
          await setLiveSessions([THREAD_SESSION]);
          await createProject({ key: "CORE", name: "Core" });
          const issue = await createIssue({ project: "CORE", title: "Three questions" });
          await patchIssue(issue.key, { assignee: "alice" });
          if (place === "middle") await seedCommentThread(issue.key, "A thread under the questions", "And its reply");
          const ids: string[] = [];
          for (const question of [...QUESTIONS].reverse()) {
            const ask = await createAsk(issue.key, { options: [{ label: "Ship" }, { label: "Hold" }], question }, asSession());
            ids.unshift(ask.id);
          }
          const id = ids[place === "middle" ? 1 : 2] ?? "";
          const context = await asUser(browser, "alice", { viewport: { height: 900, width } });
          try {
            const page = await context.newPage();
            await page.goto(`/issues/${issue.key}/threads?threads=1${section === "all" ? "" : "&section=waiting&state=open"}`);
            const list = page.locator(LIST);
            const row = list.locator(`[data-inbox-row="${id}"]`);
            await expect(row, "STEP the row is drawn").toBeVisible({ timeout: 30_000 });
            await page.waitForTimeout(500);
            const order = () => list.locator("[data-inbox-row]").evaluateAll((rows) => rows.map((each) => each.getAttribute("data-inbox-row") ?? ""));
            const before = await order();
            const shownNow = () => page.evaluate(() => `${new URL(location.href).pathname.split("/").at(-1)} shows ${[...document.querySelectorAll("[data-testid='inbox-pane'], [data-testid='inbox-reading-view']")].map((each) => (each.textContent ?? "").match(/(First|Middle|Last): ship/u)?.[1] ?? "none").join(",")} selected ${[...document.querySelectorAll("[data-inbox-row][aria-current], [data-inbox-row][aria-selected='true'], [data-inbox-row][data-selected]")].map((each) => (each.textContent ?? "").match(/(First|Middle|Last): ship/u)?.[1] ?? "none").join(",")}`);
            const views: string[] = [`loaded: ${await shownNow()}`];
            if (reach === "focus") await row.focus();
            else if (reach === "click") await row.click();
            else {
              await list.locator("[data-inbox-row]").first().focus();
              for (let step = 0; step < (place === "middle" ? 1 : 2); step += 1) { await page.keyboard.press("j"); await page.waitForTimeout(400); }
            }
            views.push(`row reached: ${await shownNow()}`);
            await page.waitForTimeout(700);
            views.push(`0.7 s later: ${await shownNow()}`);
            const trail: string[] = [await at(page)];
            const key = async (keys: string, wait = 350) => {
              await page.keyboard.press(keys);
              await page.waitForTimeout(wait);
              const now = await at(page);
              views.push(`${keys}: ${await shownNow()}`);
              if (trail.at(-1) !== now) trail.push(`${keys}: ${now}`);
              else trail.push(`${keys}: same`);
              expect.soft(now, `the focus after ${keys}`).not.toBe("BODY");
            };
            const writes: string[] = [];
            page.on("response", (response) => {
              if (response.request().method() !== "GET" && response.url().includes(id)) writes.push(`${response.request().method()} ${new URL(response.url()).pathname.split("/").at(-1)} ${response.status()}`);
            });
            if (act === "snoozes") {
              await key("h", 700);
              await key("Enter", 500);
              await page.keyboard.type("Tomorrow");
              await page.waitForTimeout(300);
              await key("Enter", 0);
            } else if (act === "declines") {
              if (width === 800) await key("o", 700);
              else await key("Enter", 700);
              await key("n", 600);
              const dialog = page.getByRole("dialog", { name: "Decline to answer" });
              await expect(dialog, "STEP the dialog is open").toBeVisible();
              const go = dialog.getByRole("button", { exact: true, name: "Decline to answer" });
              for (let tabs = 0; tabs < 12 && !(await go.evaluate((element) => element === document.activeElement)); tabs += 1) await page.keyboard.press("Tab");
              await key("Enter", 0);
            } else {
              await key("1", 700);
              await key("Enter", 400);
              await page.keyboard.press("ControlOrMeta+Enter");
            }
            const seen: string[] = [];
            const until = Date.now() + 5000;
            while (Date.now() < until) {
              const now = await at(page);
              if (seen.at(-1) !== now) seen.push(now);
              await page.waitForTimeout(60);
            }
            const after = await order();
            const name = (each: string) => (ids.includes(each) ? ["first", "middle", "last"][ids.indexOf(each)] : "thread");
            const say = (words: string) => ids.reduce((text, each) => text.split(each).join(String(name(each))), words);
            console.log(
              `THREADS-KEYS ${width}/${section}/${act}/${place}/${reach}: [${say(views.join(" ; "))}] ${say(trail.join(" > "))} | wrote ${writes.join(", ")} | then ${say(seen.join(" > "))} | rows ${before.map(name).join(",")} then ${after.map(name).join(",")}`
            );
            expect(writes.length, "STEP the act was sent").toBeGreaterThan(0);
            expect(seen.filter((each) => each === "BODY"), "the focus was never on the page's body").toEqual([]);
          } finally {
            await context.close();
          }
        });
      }
