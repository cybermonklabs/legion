/** @stack real the issue, its outline and each write are the server's; the case holds the outline's code and one write until after the press. */
import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { listOf, listTrigger } from "./filters";
import { expect, type Page, test } from "./test";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    const row = own.closest("[data-tree-row]") === own ? "ROW" : own.tagName;
    return `${row} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 50)}`;
  });

async function open(page: Page, path: string, rows: boolean) {
  await page.setViewportSize({ height: 900, width: 1280 });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
  if (rows) {
    const posted = await fetch(new URL(`/api/v2/issues/${issue.key}/comments`, baseUrl), {
      body: JSON.stringify({ body: "Hang them by the gate.", under: `dispatch://${issue.key}` }),
      headers: { ...(await userHeaders("bob")), "Content-Type": "application/json" },
      method: "POST",
    });
    expect(posted.ok, `STEP a post: ${await posted.clone().text()}`).toBe(true);
  }
  const code = Promise.withResolvers<void>();
  const write = Promise.withResolvers<void>();
  const state = { codes: 0, writes: 0 };
  await page.route(/\/assets\/ConversationTreeTab-[^/]+\.js$/u, async (route) => {
    state.codes += 1;
    await code.promise;
    await route.fallback();
  });
  await page.route("**/api/**", async (route) => {
    if (!/^(?:PUT|PATCH|POST)$/u.test(route.request().method())) return route.fallback();
    if (!/\/issues\/[^/]+(?:\/state)?$/u.test(new URL(route.request().url()).pathname))
      return route.fallback();
    state.writes += 1;
    await write.promise;
    return route.fallback();
  });
  await page.goto(`/issues/${issue.key}/${path}?conversation=tree`);
  return { code, key: issue.key, state, write };
}

const row = (page: Page, rows: boolean) =>
  rows
    ? page.locator("[data-tree-row]").first()
    : page.getByRole("textbox", { exact: true, name: "Row words" });

const IN_OUTLINE = { empty: /^TEXTAREA Row words/u, rows: /^ROW/u } as const;

for (const kind of ["rows", "empty"] as const) {
  const rows = kind === "rows";
  for (const answered of ["before", "after"] as const) {
    // SLOW(>=2s): one page whose outline's code is held until after a press in the header.
    test(`outline first 3, ${kind}: Pin of the old header keeps the focus when the outline's code comes ${answered === "before" ? "after the pin has landed" : "while the pin is out"}`, async ({
      page,
    }) => {
      const { code, state, write } = await open(page, "conversation", rows);
      await expect.poll(() => state.codes, { message: "STEP the code is held" }).toBeGreaterThan(0);
      const pin = page.getByRole("button", { exact: true, name: "Pin issue" });
      await pin.focus();
      await page.keyboard.press("Enter");
      await expect.poll(() => state.writes, { message: "STEP the pin is sent" }).toBe(1);
      if (answered === "before") write.resolve();
      await page.waitForTimeout(600);
      const pressed = await at(page);
      code.resolve();
      const start = rows ? row(page, true) : page.locator("[data-tree-blank]").or(row(page, false));
      await expect(start.first(), "STEP the outline is drawn").toBeVisible();
      await page.waitForTimeout(900);
      const drawn = await at(page);
      write.resolve();
      await page.waitForTimeout(700);
      const end = await at(page);
      let byHand = "";
      if (!rows) {
        const blank = page.locator("[data-tree-blank]");
        if ((await blank.count()) > 0) {
          await blank.focus();
          await page.keyboard.press("Enter");
        } else await row(page, false).focus();
        await expect(row(page, false), "a press opens the empty row").toBeFocused();
        byHand = ` | by hand ${await at(page)}`;
      }
      console.log(
        `SAID outline ${kind} pin-${answered}: pressed ${pressed} | drawn ${drawn} | end ${end}${byHand}`
      );
      if (answered === "after")
        expect(drawn, "the outline takes no focus from a control whose write is out").toMatch(
          / issue$/u
        );
      else expect(end).not.toBe("BODY");
    });

    // SLOW(>=2s): one page whose outline's code is held until after a pick in the header.
    test(`outline first 3, ${kind}: the Priority picked in the old header keeps the focus when the outline's code comes ${answered === "before" ? "after the pick has landed" : "while the pick is out"}`, async ({
      page,
    }) => {
      const { code, key, state, write } = await open(page, "conversation", rows);
      await expect.poll(() => state.codes, { message: "STEP the code is held" }).toBeGreaterThan(0);
      const priority = listTrigger(page, `Priority of ${key}`).first();
      await priority.focus();
      await page.keyboard.press("Enter");
      await expect(listOf(priority).getByRole("option").first()).toBeVisible();
      await page.keyboard.press("1");
      if (state.writes === 0) {
        await page.waitForTimeout(300);
        if (state.writes === 0) await page.keyboard.press("Enter");
      }
      await expect.poll(() => state.writes, { message: "STEP the pick is sent" }).toBe(1);
      if (answered === "before") write.resolve();
      await page.waitForTimeout(600);
      const pressed = await at(page);
      code.resolve();
      const start = rows ? row(page, true) : page.locator("[data-tree-blank]").or(row(page, false));
      await expect(start.first(), "STEP the outline is drawn").toBeVisible();
      await page.waitForTimeout(900);
      const drawn = await at(page);
      write.resolve();
      await page.waitForTimeout(700);
      const end = await at(page);
      let byHand = "";
      if (!rows) {
        const blank = page.locator("[data-tree-blank]");
        if ((await blank.count()) > 0) {
          await blank.focus();
          await page.keyboard.press("Enter");
        } else await row(page, false).focus();
        await expect(row(page, false), "a press opens the empty row").toBeFocused();
        byHand = ` | by hand ${await at(page)}`;
      }
      console.log(
        `SAID outline ${kind} priority-${answered}: pressed ${pressed} | drawn ${drawn} | end ${end}${byHand}`
      );
      if (answered === "after")
        expect(drawn, "the outline takes no focus from a control whose write is out").toBe(pressed);
      else expect(end).not.toBe("BODY");
    });
  }

  // SLOW(>=2s): a page opened on another tab, then the Conversation tab, whose code is held.
  test(`outline first 3, ${kind}: a tab that opens the outline still gives the focus to it`, async ({
    page,
  }) => {
    const { code, state } = await open(page, "artifacts", rows);
    const tab = page.getByRole("tab", { name: /^Conversation/u });
    await expect(tab).toBeVisible();
    await tab.focus();
    await page.keyboard.press("Enter");
    await expect.poll(() => state.codes, { message: "STEP the code is held" }).toBeGreaterThan(0);
    await page.waitForTimeout(500);
    const pressed = await at(page);
    code.resolve();
    await expect(row(page, rows)).toBeVisible();
    await page.waitForTimeout(900);
    const drawn = await at(page);
    console.log(`SAID outline ${kind} tab: pressed ${pressed} | drawn ${drawn}`);
    expect(drawn).toMatch(IN_OUTLINE[kind]);
  });

  // SLOW(>=2s): a page opened by its address, whose outline's code is held.
  test(`outline first 3, ${kind}: a page opened by its address gives the focus to it`, async ({
    page,
  }) => {
    const { code, state } = await open(page, "conversation", rows);
    await expect.poll(() => state.codes, { message: "STEP the code is held" }).toBeGreaterThan(0);
    await page.waitForTimeout(500);
    const before = await at(page);
    code.resolve();
    await expect(row(page, rows)).toBeVisible();
    await page.waitForTimeout(900);
    console.log(`SAID outline ${kind} address: before ${before} | drawn ${await at(page)}`);
    expect(await at(page)).toMatch(IN_OUTLINE[kind]);
  });
}
