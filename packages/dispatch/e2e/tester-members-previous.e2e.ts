/** @stack real Dispatch serves the page; the case serves the members, since a pager needs more than a hundred. */
import { expect, type Page, test } from "./test";

test.use({ viewport: { height: 900, width: 1280 } });

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().slice(0, 50)} held ${own.getAttribute("aria-disabled")}`;
  });
const onPressed = (page: Page) =>
  page.evaluate(() => document.activeElement === (window as unknown as { pressed: Element }).pressed);

for (const [age, to, ends, way] of [
  ["fresh", 100, "answers", "key"],
  ["fresh", 100, "answers", "mouse"],
  ["fresh", 0, "answers", "key"],
  ["fresh", 0, "answers", "mouse"],
  ["old", 100, "answers", "key"],
  ["old", 100, "answers", "mouse"],
  ["old", 0, "answers", "key"],
  ["old", 100, "fails", "key"],
  ["old", 100, 403, "key"],
  ["old", 0, 403, "mouse"],
] as const)
  // SLOW(>=2s): a page load, and an old page waits until a page counts as out of date.
  test(`own members previous: Previous members by ${way} to a page read ${age === "old" ? "more than 30 s" : "just"} before${to === 0 ? ", the first one," : ""} whose new read ${ends === 403 ? "is refused" : ends} keeps the focus on the page`, async ({ page }) => {
    test.setTimeout(150_000);
    const state = { hold: undefined as Promise<void> | undefined, read: "answers" as "answers" | "fails" | 403, reads: 0 };
    await page.route(/\/api\/v\d\/me(\?.*)?$/u, async (route) => {
      const response = await route.fetch();
      return route.fulfill({ json: { ...(await response.json()), admin: true }, response });
    });
    await page.route(/\/api\/v2\/members\?/u, async (route) => {
      state.reads += 1;
      const { hold, read } = state;
      await hold;
      if (read === "fails") return route.fulfill({ json: { error: "unavailable" }, status: 503 });
      if (read === 403) return route.fulfill({ json: { code: "FORBIDDEN", error: "You cannot read this" }, status: 403 });
      const offset = Number(new URL(route.request().url()).searchParams.get("offset") ?? 0);
      return route.fulfill({ json: { items: [{ email: `member-${offset}@example.com`, member_kind: "full" }], limit: 100, offset, total: 350 } });
    });
    await page.goto("/settings");
    await expect(page.getByText("member-0@example.com")).toBeVisible();
    for (const next of [100, 200].filter((each) => each <= to + 100)) {
      await page.getByRole("button", { exact: true, name: "Next members" }).click();
      await expect(page.getByText(`member-${next}@example.com`)).toBeVisible();
      await page.waitForTimeout(1300);
    }
    if (age === "old") await page.waitForTimeout(32_000);
    const go = Promise.withResolvers<void>();
    state.hold = go.promise;
    state.read = ends;
    const before = state.reads;
    const button = page.getByRole("button", { exact: true, name: "Previous members" });
    await button.scrollIntoViewIfNeeded();
    await button.focus();
    await button.evaluate((element) => Object.assign(window, { pressed: element }));
    if (way === "key") await page.keyboard.press("Enter");
    else {
      const box = await button.boundingBox();
      if (box === null) throw new Error("the button is not drawn");
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
      await page.mouse.down();
      await page.mouse.up();
    }
    await expect(page.getByText(`member-${to}@example.com`), "STEP the page read before is drawn at once").toBeVisible({ timeout: 3000 });
    await page.waitForTimeout(700);
    const during = `${await onPressed(page)} ${await at(page)}`;
    const read = state.reads - before;
    if (age === "old") expect(read, "STEP the page is read again").toBeGreaterThan(0);
    go.resolve();
    await page.waitForTimeout(ends === "answers" ? 1500 : 12_000);
    const end = await at(page);
    const lines = (await page.getByRole("alert").allInnerTexts()).map((line) => line.replaceAll("\n", " "));
    console.log(
      `MEMBERS-PREVIOUS ${age}/${to}/${ends}/${way}: during ${during} | reads ${read} | end ${end} pressed ${await onPressed(page)} | members drawn ${await page.getByText(`member-${to}@example.com`).count()} | lines ${JSON.stringify(lines)}`
    );
    expect(during, "the pressed button keeps the focus").toMatch(/^true /u);
    expect(end, "the focus at the end").not.toBe("BODY");
    if (ends === "answers") expect(await onPressed(page), "the pressed button has the focus still").toBe(true);
  });
