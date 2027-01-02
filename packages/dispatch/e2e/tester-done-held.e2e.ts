/** @stack real a finished issue is seeded; the browser holds the code of the issue list until after the press, and refuses or answers the first read of Done. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, type Page, test } from "./test";

const TITLE = "Hang the lantern";

const focusOf = (page: Page) =>
  page.evaluate(() => {
    const { activeElement: on } = document;
    return on === null || on === document.body
      ? "BODY"
      : `${on.tagName} ${(on.getAttribute("aria-label") ?? on.textContent ?? "").trim().slice(0, 24)}`;
  });

async function open(page: Page, width: number, late: number, path: string) {
  await page.setViewportSize({ height: 900, width });
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ force: true, project: "CORE", title: TITLE });
  await patchIssue(key, { status: "done" });
  const state = { codes: 0, reads: 0, refuses: true };
  await page.route(
    ({ pathname, searchParams }) =>
      pathname === "/api/v2/issues" && searchParams.get("include") === "plan_facts",
    async (route) => {
      state.reads += 1;
      if (!state.refuses) return route.fallback();
      if (late > 0) await new Promise((done) => setTimeout(done, late));
      return route.fulfill({ json: { code: "FORBIDDEN", error: "no" }, status: 403 });
    }
  );
  const code = Promise.withResolvers<void>();
  await page.route(/\/assets\/IssuesTable-[^/]+\.js$/u, async (route) => {
    state.codes += 1;
    await code.promise;
    await route.fallback();
  });
  await page.goto(path);
  await expect(page.getByText("Loading issues…")).toBeVisible();
  await expect
    .poll(() => state.codes, { message: "STEP the code of the list is held" })
    .toBeGreaterThan(0);
  return {
    arrives: () => code.resolve(),
    key,
    state,
    tab: page.getByRole("tab", { name: /^Done/ }),
  };
}

const gone = (page: Page) => page.getByRole("heading", { level: 1, name: "Page not found" });
const back = (page: Page) => page.getByRole("link", { exact: true, name: "Back to inbox" });

for (const width of [1280, 390]) {
  for (const by of ["key", "mouse"] as const) {
    for (const held of [40, 300, 1500]) {
      for (const late of [0, 1200]) {
        // SLOW(>=2s): Open a project, and wait for the held code and a refused read.
        test(`done held: at ${width} px, Done pressed by ${by} ${held} ms before its code, refused after ${late} ms, hands the focus to Back to inbox`, async ({
          page,
        }) => {
          const { arrives, state, tab } = await open(page, width, late, "/projects/CORE/issues");
          await tab.focus();
          if (by === "key") await page.keyboard.press("Enter");
          else await tab.click();
          await page.waitForTimeout(held);
          const during = await focusOf(page);
          arrives();
          await expect(gone(page)).toBeVisible();
          await page.waitForTimeout(700);
          console.log(
            `SAID held-${width}-${by}-${held}-${late} during ${during} | after ${await focusOf(page)} | reads ${state.reads}`
          );
          expect(during, "the tab keeps the focus while the code loads").toMatch(/^BUTTON Done/u);
          await expect(back(page)).toBeFocused({ timeout: 500 });
        });
      }
    }
  }

  // SLOW(>=2s): Open a project, and wait for the held code.
  test(`done held: at ${width} px, Done that is answered leaves the focus on its tab`, async ({
    page,
  }) => {
    const { arrives, key, state, tab } = await open(page, width, 0, "/projects/CORE/issues");
    state.refuses = false;
    await tab.focus();
    await page.keyboard.press("Enter");
    await page.waitForTimeout(600);
    arrives();
    await expect(page.getByRole("link", { exact: true, name: `${key} ${TITLE}` })).toBeVisible();
    await page.waitForTimeout(700);
    console.log(`SAID held-${width}-answered ${await focusOf(page)} | reads ${state.reads}`);
    await expect(tab).toBeFocused();
  });

  // SLOW(>=2s): Open a project, and wait for the held code and a refused read.
  test(`done held: at ${width} px, a reader who leaves the tab while the code loads is not moved`, async ({
    page,
  }) => {
    const { arrives, state, tab } = await open(page, width, 1200, "/projects/CORE/issues");
    await tab.focus();
    await page.keyboard.press("Enter");
    await page.waitForTimeout(200);
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Shift+Tab");
    const moved = await focusOf(page);
    arrives();
    await expect(gone(page)).toBeVisible();
    await page.waitForTimeout(700);
    const after = await focusOf(page);
    console.log(`SAID held-${width}-moved ${moved} | after ${after} | reads ${state.reads}`);
    expect(moved).not.toMatch(/^BUTTON Done|^BODY/u);
  });

  // SLOW(>=2s): Open Done by its address, and wait for the held code and a refused read.
  test(`done held: at ${width} px, Done opened by its address and refused moves no focus`, async ({
    page,
  }) => {
    const { arrives, state } = await open(page, width, 300, "/projects/CORE/issues?view=done");
    await page.waitForTimeout(400);
    const before = await focusOf(page);
    arrives();
    await expect(gone(page)).toBeVisible();
    await page.waitForTimeout(700);
    console.log(
      `SAID held-${width}-address ${before} | after ${await focusOf(page)} | reads ${state.reads}`
    );
    await expect(back(page)).not.toBeFocused();
  });
}
