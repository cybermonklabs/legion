/** @stack real a finished issue is seeded and the browser refuses the first read of Done at once, or after a given time. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, type Page, test } from "./test";

const TITLE = "Hang the lantern";
const ROUNDS = 5;

const watch = (page: Page) =>
  page.evaluate(() => {
    const said: string[] = [];
    Object.assign(window, { said });
    let start = performance.now();
    addEventListener(
      "keydown",
      () => {
        start = performance.now();
        said.push("KEY");
      },
      { capture: true, once: true }
    );
    const on = () => {
      const { activeElement: el } = document;
      return el === null || el === document.body
        ? "BODY"
        : `${el.tagName} ${el.textContent?.slice(0, 12)}`;
    };
    const { fetch } = window;
    window.fetch = (...args) => {
      const url = args[0] instanceof Request ? args[0].url : String(args[0]);
      if (/plan_facts|builds|status=done/u.test(url)) {
        said.push(
          `[${Math.round(performance.now() - start)} asks ${url.replace(/^.*\/api\//u, "").slice(0, 30)} on ${on()}]`
        );
      }
      return fetch(...args);
    };
    const look = () => {
      const on = document.activeElement;
      const now =
        on === null || on === document.body
          ? "BODY"
          : `${on.tagName} ${(on.getAttribute("aria-label") ?? on.textContent ?? "").trim().slice(0, 20)}`;
      const gone = [...document.querySelectorAll("h1")].some(
        (each) => each.textContent === "Page not found"
      );
      const line = `${now}${gone ? " / not found" : ""}`;
      if (said.at(-1)?.replace(/^\d+ /u, "") !== line) {
        said.push(`${Math.round(performance.now() - start)} ${line}`);
      }
      requestAnimationFrame(look);
    };
    look();
  });

for (const width of [1280, 390]) {
  for (const settled of [false, true]) {
    for (const slow of [1, 6]) {
      for (let round = 1; round <= ROUNDS; round += 1) {
        // SLOW(>=2s): Open a project, and wait for a refused read.
        test(`done fast: at ${width} px, ${settled ? "a page at rest" : "a page just opened"}, processor ${slow} times slower, round ${round}`, async ({
          page,
        }) => {
          await page.setViewportSize({ height: 900, width });
          await createProject({ key: "CORE", name: "Core" });
          const { key } = await createIssue({ force: true, project: "CORE", title: TITLE });
          await patchIssue(key, { status: "done" });
          const asked: string[] = [];
          const start = Date.now();
          page.on("request", (request) => {
            const { pathname, search } = new URL(request.url());
            if (pathname.startsWith("/api/") && asked.length < 90) {
              asked.push(`${Date.now() - start} ${pathname.slice(5)}${search.slice(0, 26)}`);
            }
          });
          await page.route(
            ({ pathname, searchParams }) =>
              pathname === "/api/v2/issues" && searchParams.get("include") === "plan_facts",
            (route) => route.fulfill({ json: { code: "FORBIDDEN", error: "no" }, status: 403 })
          );
          await page.goto("/projects/CORE/issues");
          const tab = page.getByRole("tab", { name: /^Done/ });
          if (settled) {
            await expect(tab).toBeVisible();
            await page.waitForTimeout(2500);
          }
          await tab.focus();
          const cdp = await page.context().newCDPSession(page);
          await cdp.send("Emulation.setCPUThrottlingRate", { rate: slow });
          await watch(page);
          const from = asked.length;
          await tab.press("Enter");
          await expect(
            page.getByRole("heading", { level: 1, name: "Page not found" })
          ).toBeVisible();
          await page.waitForTimeout(1500);
          const said = await page.evaluate(() => Reflect.get(window, "said") as string[]);
          console.log(
            `SAID fast-${width}-${settled ? "rest" : "opened"}-${slow}x-${round} ${said.join(" > ")} | asked ${asked.slice(from, from + 8).join(" ; ")}`
          );
          await expect(page.getByRole("link", { exact: true, name: "Back to inbox" })).toBeFocused({
            timeout: 500,
          });
        });
      }
    }
  }
}
