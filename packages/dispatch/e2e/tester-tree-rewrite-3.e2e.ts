/** @stack real a question in the Conversation tree, its box for a rewrite with instructions closed by key or by its send. */
import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";

const PROJECT = "ASKS";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

async function send(path: string, body: object, as: "session" | string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, "alice");
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(
  key: string,
  under: string,
  question: string,
  options: readonly string[]
): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: options.map((label) => ({ label })), question, under },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}"`;
  });

const watch = (page: Page) =>
  page.evaluate(() => {
    const line: string[] = [];
    const body = { ms: 0, since: 0 };
    Object.assign(window, { body, line });
    const look = () => {
      const own = document.activeElement as HTMLElement | null;
      const now = own === null || own === document.body ? "BODY" : `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().slice(0, 24)}`;
      const time = performance.now();
      if (line.some((each) => each !== "BODY") && now === "BODY") {
        if (body.since === 0) body.since = time;
        body.ms = Math.max(body.ms, time - body.since);
      } else body.since = 0;
      if (line.at(-1) !== now) line.push(now);
      requestAnimationFrame(look);
    };
    requestAnimationFrame(look);
  });


for (const width of [1440, 390])
  for (const how of ["Escape at once", "Escape after typed words", "Enter, which sends the words"] as const)
    // SLOW(>=2s): one page load and a menu of a question.
    test(`own tree rewrite box: the box closed by ${how} at ${width} px gives the focus to More actions, never to the page body`, async ({ page }) => {
      test.setTimeout(90_000);
      await page.setViewportSize({ height: 900, width });
      await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
      await createProject({ key: PROJECT, name: "Questions answered in place" });
      const key = (await createIssue({ project: PROJECT, title: "Save a row when the writer leaves" })).key;
      const post = await comment(key, `dispatch://${key}`, "Rows save without a button.");
      const id = await ask(key, `dispatch://${key}/comment/${post}`, "When does a row save?", ["On leave", "After a pause"]);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const question = page.locator(`[data-tree-row="ask/${id}"]`);
      const menu = question.locator("[data-ask-menu-button]");
      await question.getByText("When does a row save?").click();
      await expect(question, "STEP the question is selected").toHaveAttribute("aria-selected", "true");
      await page.keyboard.press("Enter");
      await expect(question.locator("[data-ask-answer]"), "STEP the question is being answered").toBeFocused();
      await expect(menu, "STEP the menu is drawn").toBeVisible();
      await page.waitForTimeout(1300);
      await menu.focus();
      await page.keyboard.press("Enter");
      const item = page.locator('[data-ask-menu] [data-ask-menu-item="rewrite-with-instructions"]');
      await expect(item, "STEP the item is drawn").toBeVisible();
      await item.click();
      const field = page.locator("[data-rewrite-instructions-field]");
      await expect(field, "STEP the box has the caret").toBeFocused();
      await page.waitForTimeout(1300);
      if (how !== "Escape at once") await page.keyboard.type("Shorter, please");
      await page.waitForTimeout(300);
      await watch(page);
      await page.waitForTimeout(100);
      await page.keyboard.press(how.startsWith("Escape") ? "Escape" : "Enter");
      await expect(field, "STEP the box closes").toHaveCount(0);
      await page.waitForTimeout(1500);
      const way = await page.evaluate(() => Reflect.get(window, "line") as string[]);
      const ms = Math.round(await page.evaluate(() => (Reflect.get(window, "body") as { ms: number }).ms));
      console.log(`TREE REWRITE ${how}/${width}: body ${ms} ms | end ${await at(page)} | ${JSON.stringify(way)}`);
      await expect(menu, "the focus is on More actions").toBeFocused();
      expect(ms, "the longest time on the page body, in ms").toBeLessThanOrEqual(100);
    });
