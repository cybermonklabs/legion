/** @stack real Dispatch serves the finished issues one to a page; the case holds or fails a read of them. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, type Page, test } from "./test";

test.use({ viewport: { height: 900, width: 1280 } });

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().slice(0, 50)}`;
  });

type Read = "answers" | "fails" | 403 | 404;

async function openFinished(page: Page, limit = 1, more = 0) {
  await createProject({ key: "HISTORY", name: "Finished work" });
  const first = await createIssue({ project: "HISTORY", title: "Earlier finished issue" });
  const second = await createIssue({ project: "HISTORY", title: "Newer finished issue" });
  const third = await createIssue({ project: "HISTORY", title: "Issue finished later" });
  await patchIssue(first.key, { status: "done" });
  await patchIssue(second.key, { status: "done" });
  const state = { hold: undefined as Promise<void> | undefined, read: "answers" as Read, reads: 0 };
  for (let at = 1; at <= more; at += 1) {
    const { key } = await createIssue({ project: "HISTORY", title: `Finished long ago ${at}` });
    await patchIssue(key, { status: "done" });
  }
  await page.route("**/api/v2/projects/HISTORY/plans?*", async (route) => {
    state.reads += 1;
    const { hold, read } = state;
    await hold;
    if (read === "fails") return route.fulfill({ json: { error: "unavailable" }, status: 503 });
    if (typeof read === "number") return route.fulfill({ json: { code: read === 404 ? "PROJECT_NOT_FOUND" : "FORBIDDEN", error: "no such project" }, status: read });
    const url = new URL(route.request().url());
    url.searchParams.set("limit", String(limit));
    await route.fulfill({ response: await route.fetch({ url: url.toString() }) });
  });
  await page.goto("/projects/HISTORY/finished");
  await expect(page.getByRole("table", { name: "Finished issues" })).toBeVisible();
  return { state, third };
}

const said = async (page: Page) => (await page.locator("main").first().innerText()).replaceAll("\n", " | ").slice(0, 200);

const press = async (page: Page, way: "key" | "mouse", place: { x: number; y: number }) => {
  if (way === "key") return page.keyboard.press("Enter");
  await page.mouse.move(place.x, place.y);
  await page.mouse.down();
  await page.mouse.up();
};
const onPressed = (page: Page) =>
  page.evaluate(() => document.activeElement === (window as unknown as { pressed: Element }).pressed);
const heading = (page: Page) => page.getByRole("heading", { exact: true, level: 1, name: "Finished work" });

for (const way of ["key", "mouse"] as const)
  for (const name of ["Next page", "Previous page"] as const) {
    // SLOW(>=2s): a page load of a list of forty finished issues.
    test(`own finished tab: ${name} by ${way} at the foot of a list longer than the screen puts the focus on the heading, in view`, async ({ page }) => {
      test.setTimeout(240_000);
      await openFinished(page, 40, 84);
      if (name === "Previous page") {
        await page.getByRole("button", { exact: true, name: "Next page" }).click();
        await expect(page.getByRole("button", { exact: true, name })).not.toHaveAttribute("aria-disabled", "true");
        await page.waitForTimeout(1300);
      }
      const button = page.getByRole("button", { exact: true, name });
      await button.scrollIntoViewIfNeeded();
      const where = () =>
        heading(page).evaluate((element) => {
          const own = element.getBoundingClientRect();
          const x = own.left + Math.min(own.width, 60) / 2;
          const top = document.elementFromPoint(x, own.top + own.height / 2);
          return { drawn: top !== null && (element.contains(top) || top.contains(element)) && own.top >= 0 && own.bottom <= innerHeight, top: Math.round(own.top) };
        });
      await page.waitForTimeout(300);
      const before = await where();
      await button.focus();
      const box = await button.boundingBox();
      if (box === null) throw new Error("the button is not drawn");
      await press(page, way, { x: box.x + box.width / 2, y: box.y + box.height / 2 });
      await expect(heading(page), "the heading takes the focus").toBeFocused();
      await page.waitForTimeout(800);
      const after = await where();
      console.log(`FINISHED long ${name}/${way}: heading before ${JSON.stringify(before)} | after ${JSON.stringify(after)} | focus ${await at(page)}`);
      expect(before.drawn, "the heading is out of view before the press").toBe(false);
      expect(after.drawn, "the heading is in view").toBe(true);
    });
  }
