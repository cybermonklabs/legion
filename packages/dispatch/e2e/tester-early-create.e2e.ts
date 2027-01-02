/** @stack real The dialogs' script is a file of the served build that the case holds; the one create is held, and answered or refused at the route. */
import { createIssue, createProject } from "./api";
import { afterPress, expectFocus, untilRoutesSeeRequests } from "./held-press";
import { expect, type Page, type Route, test } from "./test";
import { asUser } from "./users";

test.use({ viewport: { height: 900, width: 1280 } });

const DIALOGS = /\/assets\/dialog-parts-[\w-]+\.js$/;

const focusedAt = (page: Page) =>
  page.evaluate(() => {
    const node = document.activeElement;
    return node === null || node === document.body ? "BODY" : `${node.tagName} ${node.getAttribute("aria-label") ?? node.textContent?.slice(0, 40)}`;
  });

const ENDS = ["is refused", "meets a possible duplicate", "gets no answer, then an answer"] as const;

async function sendEarly(page: Page, { holdProjects = false } = {}) {
  const script = Promise.withResolvers<void>();
  const asked = Promise.withResolvers<void>();
  const projects = Promise.withResolvers<void>();
  await page.route(DIALOGS, async (route) => {
    asked.resolve();
    await script.promise;
    await route.continue();
  });
  const creates: Route[] = [];
  await page.route((url) => url.pathname === "/api/v1/issues", async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    creates.push(route);
  });
  if (holdProjects)
    await page.route((url) => /^\/api\/v\d\/projects$/u.test(url.pathname), async (route) => {
      await projects.promise;
      await route.fallback();
    });
  await page.goto(holdProjects ? "/issues/CORE-1" : "/projects/CORE/issues", { waitUntil: "commit" });
  await expect(page.getByText("First row").first()).toBeVisible();
  await asked.promise;
  await untilRoutesSeeRequests(page);
  await page.keyboard.press("c");
  await page.keyboard.type("Sent with Enter");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog", { name: "Create issue" }).getByRole("status")).toHaveText("Creates the issue as soon as the form has loaded…");
  script.resolve();
  const dialog = page.getByRole("dialog", { exact: true, name: "Create issue" });
  await expect(dialog.getByRole("button", { exact: true, name: "Cancel" })).toBeVisible();
  return { creates, dialog, releaseProjects: projects.resolve };
}

for (const end of ENDS) {
  // SLOW(>=2s): a page is drawn while a script is held, and one create is held and answered.
  test(`own early create: a title sent with Enter before the form has come keeps the focus in the title while the issue is made, and once it ${end}`, async ({ browser }) => {
    test.setTimeout(120_000);
    await createProject({ key: "CORE", name: "Core" });
    await createIssue({ project: "CORE", title: "First row" });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const { creates, dialog } = await sendEarly(page);
      const title = dialog.getByRole("textbox", { exact: true, name: "Title" });
      await expect.poll(() => creates.length).toBe(1);
      await afterPress(page);
      await expectFocus(title, { message: "STEP the title has the focus while the issue is made", timeout: 2000 });
      await page.keyboard.press("Enter");
      await afterPress(page);
      expect(creates.length, "a second Enter sends nothing").toBe(1);
      const [create] = creates;
      if (create === undefined) throw new Error("no create");
      if (end === "is refused") {
        await create.fulfill({ json: { code: "FORBIDDEN", error: "This project is not yours." }, status: 403 });
        await expect(dialog.getByText("This project is not yours.")).toBeVisible();
      } else if (end === "meets a possible duplicate") {
        await create.fulfill({ json: { code: "POSSIBLE_DUPLICATE", error: "Possible duplicate of CORE-1" }, status: 409 });
        await expect(dialog.getByRole("button", { name: "Create anyway" })).toBeVisible();
      } else {
        await create.abort("connectionrefused");
        await afterPress(page);
        await expect(async () => expect(creates.length, "the create is sent again").toBeGreaterThan(1)).toPass({ timeout: 40_000 });
        await afterPress(page);
        await expectFocus(title, { message: "STEP the title has the focus after a create with no answer", timeout: 2000 });
        await creates.at(-1)?.continue();
        await expect(page).toHaveURL((url) => url.pathname.startsWith("/issues/CORE-"));
        await expect(dialog).toHaveCount(0);
        return;
      }
      await afterPress(page);
      await expectFocus(title, { message: "STEP the title has the focus once the create has ended", timeout: 2000 });
      await page.keyboard.press("End");
      await page.keyboard.type(" again");
      await expect(title, "the title takes words again").toHaveValue("Sent with Enter again");
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): a page is drawn while a script and a read are held, and one create is held.
test("own early create: the focus on Project stays in the form as the create of the early title starts", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "First row" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { creates, dialog, releaseProjects } = await sendEarly(page, { holdProjects: true });
    await page.keyboard.press("Shift+Tab");
    const project = dialog.getByRole("button", { name: /^Project/u }).or(dialog.getByRole("combobox", { name: /^Project/u }));
    await expectFocus(project, { message: "Shift+Tab goes to Project", timeout: 2000 });
    expect(creates.length).toBe(0);
    releaseProjects();
    await expect.poll(() => creates.length).toBe(1);
    await afterPress(page);
    console.log("FOCUS WHILE THE CREATE RUNS", await focusedAt(page));
    expect(await focusedAt(page), "STEP the focus does not go to the page's body").not.toBe("BODY");
    await creates[0]?.fulfill({ json: { code: "FORBIDDEN", error: "This project is not yours." }, status: 403 });
    await expect(dialog.getByText("This project is not yours.")).toBeVisible();
    await afterPress(page);
    console.log("FOCUS AFTER THE REFUSAL", await focusedAt(page));
    expect(await focusedAt(page), "STEP the focus does not go to the page's body after the refusal").not.toBe("BODY");
  } finally {
    await context.close();
  }
});
