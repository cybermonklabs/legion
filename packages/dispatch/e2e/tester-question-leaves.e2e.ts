/** @stack real Dispatch holds the threads and the acts on them; the tab opens its first thread by itself. */
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, requestApproval, withOpenedAsk } from "./api";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, test } from "./test";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const where = own.closest("[data-issue-threads-pane]") !== null ? "in the pane" : own.closest("[data-inbox-row]") !== null ? "in the list" : own.closest("#issue-threads-panel") !== null ? "in the tab" : "elsewhere";
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}" ${where}`;
  });

const watch = (page: Page) =>
  page.evaluate(() => {
    const line: string[] = [];
    const body: number[] = [];
    Object.assign(window, { body, line });
    let last = performance.now();
    const look = () => {
      const own = document.activeElement as HTMLElement | null;
      const now = own === null || own === document.body ? "BODY" : `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 26)}`;
      const time = performance.now();
      if (now === "BODY" && line.some((each) => each !== "BODY")) body.push(time - last);
      last = time;
      if (line.at(-1) !== now) line.push(now);
      requestAnimationFrame(look);
    };
    requestAnimationFrame(look);
  });

for (const act of ["Answer", "Approve"] as const)
  for (const section of ["&state=open", "&section=waiting&state=open"] as const)
    for (const count of [1, 3] as const)
      for (const read of ["later", "at once"] as const)
        for (const by of ["key", "mouse"] as const)
          for (const width of ["1440", "1440, then 800"] as const) {
            if (width !== "1440" && (read === "at once" || section !== "&state=open" || by === "mouse")) continue;
            // SLOW(>=2s): a page load, an act on the open question, and a list read that is held for some time.
            test(`own question leaves the tab: ${act} by ${by} in the Threads tab (${section.slice(1)}), ${count} in the list, its list read ${read}, ${width} px: the focus is on the page body for no more than 100 ms`, async ({ page }) => {
              test.setTimeout(90_000);
              await page.setViewportSize({ height: 900, width: 1440 });
              await setLiveSessions([THREAD_SESSION]);
              await createProject({ key: "CORE", name: "Core" });
              const issue = await createIssue({ assignee: "alice", project: "CORE", spec: "The plan.", title: "Design gate" });
              const key = issue.key;
              for (let n = 2; n <= count; n += 1) await createAsk(key, { options: [{ label: "Ship" }, { label: "Hold" }], question: `Ship mirror ${n}?` }, asSession());
              const id = act === "Approve"
                ? withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, asSession())).ask.id
                : (await createAsk(key, { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship mirror 1?" }, asSession())).id;
              let acts = 0;
              let held = 0;
              page.on("request", (request) => {
                if (request.method() === "POST" && /\/answer$/u.test(new URL(request.url()).pathname)) acts += 1;
              });
              await page.route((url) => /^\/api\/v\d+\/(issues\/[A-Z]+-\d+\/(asks|comments|messages)|(me\/)?inbox\b.*|me\/.*)$/u.test(url.pathname), async (route) => {
                if (route.request().method() === "GET" && acts > 0 && read === "later") {
                  held += 1;
                  await page.waitForTimeout(2000);
                }
                await route.fallback().catch(() => undefined);
              });
              await page.goto(`/issues/${key}/threads?threads=1${section}`);
              const pane = page.locator("[data-issue-threads-pane], [data-testid='inbox-reading-view']").first();
              const control = page.locator("#issue-threads-panel").getByRole("button", { exact: true, name: "Answer" });
              await expect.poll(() => new URL(page.url()).pathname, { message: "STEP the tab opens the newest question by itself", timeout: 30_000 }).toContain(id);
              await page.locator("#issue-threads-panel").getByRole("radio", { name: act === "Answer" ? /^Ship/u : /^Approve/u }).first().check({ timeout: 30_000 });
              await expect(control, `STEP the question is open with its control (${(await pane.innerText().catch(() => "no pane")).replace(/\s+/gu, " ").slice(0, 300)})`).toBeVisible({ timeout: 30_000 });
              await page.waitForTimeout(1500);
              await watch(page);
              if (by === "key") {
                await control.focus();
                await page.keyboard.press("Enter");
              } else await control.click();
              await expect.poll(() => acts, { message: "STEP the act is sent once" }).toBe(1);
              if (width !== "1440") {
                await expect.poll(() => held, { message: "STEP a list read is out" }).toBeGreaterThan(0);
                await page.setViewportSize({ height: 900, width: 800 });
              }
              await page.waitForTimeout(6000);
              const end = await at(page);
              const all = await page.evaluate(() => Reflect.get(window, "line") as string[]);
              const line = all.slice(Math.max(0, all.findIndex((each) => each !== "BODY")));
              const onBody = Math.round((await page.evaluate(() => Reflect.get(window, "body") as number[])).reduce((sum, each) => sum + each, 0));
              const rows = await page.locator("#issue-threads-panel [data-inbox-row]").count();
              let after = "";
              if (/New thread/u.test(end)) {
                await page.keyboard.press("Enter");
                await page.waitForTimeout(700);
                const box = await at(page);
                await page.keyboard.press("Escape");
                await page.waitForTimeout(700);
                after = ` | Enter: ${box}, Escape: ${await at(page)}`;
                expect.soft(box, "Enter opens the box of a new thread").toMatch(/^TEXTAREA/u);
                expect.soft(await at(page), "Escape goes back to its button").toMatch(/New thread/u);
              }
              console.log(`QUESTION-GOES ${act}/${section.slice(1)}/${count}/${read}/${by}/${width}: ${JSON.stringify(line)} | end ${end} | open ${new URL(page.url()).pathname.includes(id) ? "the same question" : new URL(page.url()).pathname.replace(/[0-9a-f-]{36}/gu, "ID")} | rows ${rows} | ms on the page body ${onBody} | reads held ${held}${after}`);
              if (read === "later") expect(held, "STEP a list read was held").toBeGreaterThan(0);
              expect(end, "the focus once the question has gone").not.toBe("BODY");
              expect(onBody, "the time on the page body, in ms").toBeLessThanOrEqual(100);
            });
          }
