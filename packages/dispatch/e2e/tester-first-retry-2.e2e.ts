/** @stack real the issue is the server's; the case fails the issue's first read and lets it answer once Retry is pressed. */
import { createComment, createIssue, createProject } from "./api";
import { withIssuePage } from "./issue-page-option";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return { inside: false, top: 0, what: "BODY" };
    const box = own.getBoundingClientRect();
    return {
      inside: box.bottom > 0 && box.top < innerHeight && box.right > 0 && box.left < innerWidth,
      top: Math.round(box.top),
      what: `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}`,
    };
  });

for (const kind of ["new", "old"] as const)
  // SLOW(>=2s): a page whose first read fails until its tries are spent, then is read again by hand.
  for (const width of [1440, 390] as const)
    for (const view of ["", "/conversation", "/activity", "/dashboard"] as const)
      test(`first retry 2: Retry by key of an issue that could not load on the ${kind} page at ${width} px${view === "" ? "" : ` in ${view.slice(1)}`} lands inside the window and not on Referenced by`, async ({
        browser,
      }) => {
        test.setTimeout(90_000);
        await createProject({ key: "CORE", name: "Core" });
        const issue = await createIssue({
          project: "CORE",
          spec: "# What\n\nThe log keeps each notice for a week.\n",
          title: "An issue that is read late",
        });
        const other = await createIssue({ project: "CORE", title: "One that names it" });
        await createComment(other.key, { body: `See dispatch://${issue.key}` });
        await createComment(issue.key, { body: "Keep the photos too." });
        const context = await asUser(browser, "alice", {
          viewport: { height: width === 390 ? 844 : 900, width },
        });
        if (kind === "new") await withIssuePage(context, "alice");
        try {
          const page = await context.newPage();
          const gate = Promise.withResolvers<void>();
          let failing = true;
          await page.route(
            (url) => new RegExp(`^/api/v\\d/issues/${issue.key}$`, "u").test(url.pathname),
            async (route) => {
              if (route.request().method() !== "GET") return route.fallback();
              if (failing)
                return route.fulfill({
                  json: { code: "UNAVAILABLE", error: "Not now." },
                  status: 503,
                });
              await gate.promise;
              return route.fallback();
            }
          );
          await page.goto(`/issues/${issue.key}${view}`);
          const retry = page.getByRole("button", { exact: true, name: "Retry" }).first();
          await expect(retry, "STEP the page offers Retry").toBeVisible({ timeout: 25_000 });
          failing = false;
          await retry.focus();
          await page.keyboard.press("Enter");
          await page.waitForTimeout(500);
          const busy = await at(page);
          gate.resolve();
          await expect(
            page.getByText("An issue that is read late").filter({ visible: true }).first(),
            "STEP the page is drawn"
          ).toBeVisible({ timeout: 15_000 });
          await page.waitForTimeout(2_500);
          const end = await at(page);
          const foot = page.getByRole("button", { name: /^Referenced by/u }).last();
          const footTop =
            (await foot.count()) === 0 ? null : Math.round((await foot.boundingBox())?.y ?? -1);
          const scrolled = await page.evaluate(() =>
            Math.max(
              scrollY,
              ...[...document.querySelectorAll("main, main *")].map((each) => each.scrollTop)
            )
          );
          console.log(
            `SAID first ${kind} ${width} ${view === "" ? "/" : view}: busy ${busy.what} | end ${JSON.stringify(end)} | Referenced by at ${footTop} of ${width === 390 ? 844 : 900} | scrolled ${scrolled}`
          );
          expect.soft(busy.what, "Retry keeps the focus and says so").toMatch(/^BUTTON Retrying/u);
          expect.soft(end.what, "not Referenced by").not.toMatch(/Referenced by/u);
          expect.soft(end.what, "not the page body").not.toBe("BODY");
          expect(end.inside, "the focus is inside the window").toBe(true);
        } finally {
          await context.close();
        }
      });
