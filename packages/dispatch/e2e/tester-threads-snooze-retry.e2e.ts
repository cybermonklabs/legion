/** @stack real Dispatch snoozes and un-snoozes the question; the case fails that write first, and then lets it through or not. */
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const pane = own.closest("[data-testid='inbox-pane'], [data-testid='inbox-reading-view']") !== null;
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}"${pane ? " in the open item" : ""}`;
  });

const ROWS = [
  ...[1440, 800].flatMap((width) =>
    (["snooze", "un-snooze"] as const).flatMap((act) =>
      (["Retry that lands", "Retry that fails again", "Discard"] as const).map((then) => ({ act, then, way: "key" as const, width }))
    )
  ),
  { act: "snooze" as const, then: "Retry that lands" as const, way: "mouse" as const, width: 1440 },
  { act: "snooze" as const, then: "Discard" as const, way: "mouse" as const, width: 1440 },
];

for (const { act, then, way, width } of ROWS)
  // SLOW(>=2s): a page load, a write that fails, and its second try held for a moment.
  test(`own Threads tab at ${width} px: after a failed ${act}, ${then} by ${way} leaves the focus on a control of the question that stays`, async ({ browser }) => {
    test.setTimeout(90_000);
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "One question" });
    await patchIssue(issue.key, { assignee: "alice" });
    await createAsk(issue.key, { options: [{ label: "Ship" }], question: "Another question?" }, asSession());
    const { id } = await createAsk(issue.key, { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the mirror?" }, asSession());
    const context = await asUser(browser, "alice", { viewport: { height: 900, width } });
    try {
      const page = await context.newPage();
      const state = { fails: false, hold: undefined as Promise<void> | undefined, writes: 0 };
      await page.route("**/api/**", async (route) => {
        const request = route.request();
        if (request.method() === "GET" || !request.url().includes(id)) return route.fallback();
        if (!/snooz/u.test(`${request.url()} ${request.postData() ?? ""}`)) return route.fallback();
        state.writes += 1;
        const { fails, hold } = state;
        await hold;
        if (fails) return route.fulfill({ json: { code: "FORBIDDEN", error: "You cannot snooze this" }, status: 403 });
        return route.fallback();
      });
      await page.goto(`/issues/${issue.key}/threads/${id}?threads=1`);
      const open = page.locator("[data-testid='inbox-pane'], [data-testid='inbox-reading-view']").first();
      const snooze = open.locator("[data-inbox-snooze]").first();
      const undo = open.locator("[data-inbox-unsnooze]");
      await expect(snooze, "STEP Snooze stands on the open question").toBeVisible({ timeout: 30_000 });
      await page.waitForTimeout(800);
      const pressSnooze = async () => {
        await snooze.focus();
        await page.keyboard.press("Enter");
        await page.waitForTimeout(400);
        await page.keyboard.type("Tomorrow");
        await page.waitForTimeout(300);
        await page.keyboard.press("Enter");
      };
      if (act === "un-snooze") {
        await pressSnooze();
        await expect(undo, "STEP the question is snoozed").toBeVisible({ timeout: 20_000 });
        await page.waitForTimeout(1200);
      }
      state.fails = true;
      state.writes = 0;
      if (act === "snooze") await pressSnooze();
      else {
        await undo.focus();
        await page.keyboard.press("Enter");
      }
      const name = then === "Discard" ? "Discard" : "Retry";
      const button = page.getByRole("button", { exact: true, name }).first();
      await expect(button, `STEP ${name} stands there`).toBeVisible({ timeout: 45_000 });
      await page.waitForTimeout(600);
      const failedAt = await at(page);
      const go = Promise.withResolvers<void>();
      state.fails = then === "Retry that fails again";
      state.hold = go.promise;
      const before = state.writes;
      const seen: string[] = [];
      const watch = async (ms: number) => {
        const until = Date.now() + ms;
        while (Date.now() < until) {
          const now = await at(page);
          if (seen.at(-1) !== now) seen.push(now);
          await page.waitForTimeout(30);
        }
      };
      if (way === "mouse") await button.click();
      else {
        await button.focus();
        await page.keyboard.press("Enter");
      }
      await watch(900);
      const during = seen.at(-1);
      const sent = state.writes - before;
      go.resolve();
      state.hold = undefined;
      await watch(5000);
      const end = seen.at(-1) ?? "";
      console.log(`SNOOZE-RETRY ${width}/${act}/${then}/${way}: after the failure ${failedAt} | during ${during} | sent ${sent} | ${seen.join(" > ")} | Un-snooze ${await undo.count()} | ${(await page.getByRole("alert").allInnerTexts()).join(" / ").replaceAll("\n", " ")}`);
      expect(sent, "STEP what the press sends").toBe(then === "Discard" ? 0 : 1);
      expect(seen.filter((each) => each === "BODY"), "the focus is never on the page's body").toEqual([]);
      const snoozed = (act === "snooze") === (then === "Retry that lands");
      expect(await undo.count(), "STEP the state of the question").toBe(snoozed ? 1 : 0);
      expect(end, "a control of the open question that stays has it").toMatch(/^(A|BUTTON|INPUT|TEXTAREA) .* in the open item/u);
    } finally {
      await context.close();
    }
  });
