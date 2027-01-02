/** @stack real the issue, its comment and the projects are the server's; the case holds the create, and fails the one read whose Retry it presses. */
import { createComment, createIssue, createProject } from "./api";
import { closeDetails } from "./issue-page";
import { composer } from "./issue-page-l";
import { rowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}`;
  });
const state = (control: Locator) =>
  control.evaluate((each) => ({
    aria: each.getAttribute("aria-disabled"),
    focused: document.activeElement === each,
    native: (each as HTMLButtonElement).disabled,
    text: (each.textContent ?? "").trim(),
  }));

// SLOW(>=2s): a page is drawn and one create is held, then refused.
for (const by of ["Enter", "ArrowDown", "Space", "b", "a click"] as const)
  test(`join places 2: Project in Create issue keeps the focus and opens nothing on ${by} while the issue is made, and picks again once it is refused`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    await createProject({ key: "CORE", name: "Core" });
    await createProject({ key: "BETA", name: "Beta" });
    await createIssue({ project: "CORE", title: "First row" });
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
    try {
      const page = await context.newPage();
      const creates: Route[] = [];
      await page.route(
        (url) => url.pathname === "/api/v1/issues",
        (route) => {
          if (route.request().method() !== "POST") return route.fallback();
          creates.push(route);
        }
      );
      await page.goto("/projects/CORE/issues");
      await expect(page.getByText("First row").first()).toBeVisible();
      await page.keyboard.press("c");
      const dialog = page.getByRole("dialog", { exact: true, name: "Create issue" });
      const title = dialog.getByRole("textbox", { exact: true, name: "Title" });
      await expect(title).toBeFocused();
      await page.keyboard.type("Held while it is made");
      await page.keyboard.press("Enter");
      await expect.poll(() => creates.length, { message: "STEP one create is held" }).toBe(1);
      const project = dialog.getByRole("button", { name: /^Project/u });
      await page.keyboard.press("Shift+Tab");
      const held = await state(project);
      if (by === "a click") await project.click({ force: true });
      else await page.keyboard.press(by);
      await page.waitForTimeout(500);
      const lists = await page.getByRole("listbox").count();
      const during = await at(page);
      await creates[0]?.fulfill({
        json: { code: "FORBIDDEN", error: "This project is not yours." },
        status: 403,
      });
      await expect(dialog.getByText("This project is not yours.")).toBeVisible();
      await page.waitForTimeout(500);
      const end = await at(page);
      const idle = await state(project);
      await project.focus();
      await page.keyboard.press("Enter");
      await expect.soft(page.getByRole("listbox"), "it opens again").toHaveCount(1);
      await page.keyboard.type("Beta");
      await page.keyboard.press("Enter");
      await page.waitForTimeout(300);
      console.log(
        `SAID join project ${by}: held ${JSON.stringify(held)} | lists ${lists} focus ${during} creates ${creates.length} | refused: focus ${end} ${JSON.stringify(idle)} | picks ${(await state(project)).text}`
      );
      expect.soft(held.focused, "STEP Shift+Tab goes to Project").toBe(true);
      expect.soft([held.aria, held.native], "it is held, not disabled").toEqual(["true", false]);
      expect.soft([lists, creates.length], "it opens nothing and sends nothing").toEqual([0, 1]);
      expect.soft(during, "the focus stays").toMatch(/^BUTTON CORE · Core/u);
      expect.soft(end, "the focus stays at the refusal").toMatch(/^BUTTON CORE · Core/u);
      expect.soft(idle.aria, "it is free again").not.toBe("true");
      expect((await state(project)).text, "it picks again").toContain("BETA");
    } finally {
      await context.close();
    }
  });

async function pressRetry(page: Page, line: Locator, gate: PromiseWithResolvers<void>) {
  const retry = line.getByRole("button", { name: /^Retry/u });
  await expect(retry, "STEP the line offers Retry").toBeVisible({ timeout: 20_000 });
  const words = (await line.innerText()).replace(/\s+/gu, " ").slice(0, 140);
  await retry.focus();
  await page.keyboard.press("Enter");
  await page.waitForTimeout(500);
  const busy = await at(page);
  const held =
    (await line.getByRole("button").count()) === 0
      ? null
      : await state(line.getByRole("button").first());
  gate.resolve();
  return { busy, held, words };
}

// SLOW(>=2s): a page is drawn while one read fails until its tries are spent.
test("join places 2: Retry by key of the projects in Create issue keeps the focus while it reads, and hands it to a control of the form once it answers", async ({
  browser,
}) => {
  test.setTimeout(90_000);
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "First row" });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
  try {
    const page = await context.newPage();
    const gate = Promise.withResolvers<void>();
    let failing = true;
    await page.route(
      (url) => /^\/api\/v\d\/projects$/u.test(url.pathname),
      async (route) => {
        if (failing)
          return route.fulfill({ json: { code: "UNAVAILABLE", error: "Not now." }, status: 503 });
        await gate.promise;
        return route.fallback();
      }
    );
    await page.goto("/settings");
    await page.waitForTimeout(8_000);
    await page.keyboard.press("c");
    const dialog = page.getByRole("dialog", { exact: true, name: "Create issue" });
    const line = dialog.getByRole("alert").filter({ hasText: "Could not load projects." }).first();
    await expect(line, "STEP the form says that it has no projects").toBeVisible({
      timeout: 20_000,
    });
    failing = false;
    const box = line.locator("xpath=ancestor-or-self::*[.//button][1]");
    const { busy, held, words } = await pressRetry(page, box, gate);
    await page.waitForTimeout(2_000);
    const end = await at(page);
    const inside = await dialog.evaluate((each) => each.contains(document.activeElement));
    console.log(
      `SAID join projects: "${words}" | busy ${busy} ${JSON.stringify(held)} | end ${end} inside ${inside} alerts ${await dialog.getByRole("alert").count()}`
    );
    expect.soft(busy, "Retry keeps the focus and says so").toMatch(/^BUTTON Retrying/u);
    expect(inside, "the focus is on a control of the form").toBe(true);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a page is drawn and an edit's read fails, then is read again by hand.
for (const where of ["the box at the foot of the new page", "the old page's thread"] as const)
  for (const ending of ["answers", "gets no answer again", "is refused"] as const)
    test(`join places 2: Retry by key of an edit's failed read in ${where}, and the read ${ending}`, async ({
      browser,
    }) => {
      test.setTimeout(90_000);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "A comment that cannot be read" });
      const comment = await createComment(
        issue.key,
        { body: "A comment to edit." },
        { login: "alice" }
      );
      const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
      const fresh = where === "the box at the foot of the new page";
      if (fresh) await withIssuePage(context, "alice");
      try {
        const page = await context.newPage();
        const gate = Promise.withResolvers<void>();
        let round = 0;
        await page.route(`**/api/v2/comments/${comment.id}/body`, async (route) => {
          if (route.request().method() !== "GET") return route.fallback();
          if (round === 0)
            return route.fulfill({ json: { code: "UNAVAILABLE", error: "Not now." }, status: 503 });
          await gate.promise;
          if (ending === "answers") return route.fallback();
          return ending === "is refused"
            ? route.fulfill({ json: { code: "FORBIDDEN", error: "Not for you." }, status: 403 })
            : route.fulfill({ json: { code: "UNAVAILABLE", error: "Not now." }, status: 503 });
        });
        let box: Locator;
        if (fresh) {
          const facts = await rowFacts(page, issue.key, comment.id);
          await facts.getByRole("button", { exact: true, name: "Edit" }).click();
          await closeDetails(page);
          box = composer(page);
        } else {
          await page.goto(`/issues/${issue.key}/conversation`);
          box = page.locator(`[data-turn="comment:${comment.id}"]`);
          await box.getByRole("button", { name: "Expand thread" }).click();
          await box.getByRole("button", { exact: true, name: "Edit" }).click();
        }
        const line = box.getByRole("alert").filter({ hasText: "read this comment" }).first();
        await expect(line, "STEP the edit says that its comment cannot be read").toBeVisible({
          timeout: 20_000,
        });
        round = 1;
        const part = line.locator("xpath=ancestor-or-self::*[.//button][1]");
        const { busy, held, words } = await pressRetry(page, part, gate);
        await page.waitForTimeout(ending === "gets no answer again" ? 9_000 : 2_000);
        const end = await at(page);
        const inside = await box.evaluate((each) => each.contains(document.activeElement));
        const left = (await box.getByRole("alert").allInnerTexts()).map((each) =>
          each.replace(/\s+/gu, " ").slice(0, 120)
        );
        console.log(
          `SAID join edit ${fresh ? "new" : "old"} ${ending}: "${words}" | busy ${busy} ${JSON.stringify(held)} | end ${end} inside ${inside} | alerts ${JSON.stringify(left)}`
        );
        expect.soft(busy, "Retry keeps the focus and says so").toMatch(/^BUTTON Retrying/u);
        expect.soft(held?.native ?? false, "it is not disabled natively").toBe(false);
        if (ending === "answers") expect.soft(left, "the line goes").toEqual([]);
        if (ending === "gets no answer again")
          expect.soft(end, "the focus stays on Retry").toMatch(/^BUTTON Retry$/u);
        if (ending === "answers") expect(end, "a control or part that stays").not.toBe("BODY");
        else expect(inside, "the focus stays in the edit").toBe(true);
      } finally {
        await context.close();
      }
    });
