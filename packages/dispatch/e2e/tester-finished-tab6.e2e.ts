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
const table = (page: Page) => page.getByRole("table", { name: "Finished issues" });
const heading = (page: Page) => page.getByRole("heading", { exact: true, level: 1, name: "Finished work" });
const line = (page: Page) => page.getByText(/^Could not refresh .*Showing what was last loaded\.$/u);
const retry = (page: Page) => page.getByRole("button", { name: /^Retry/u }).first();

for (const way of ["key", "mouse"] as const)
  for (const name of ["Next page", "Previous page"] as const)
    for (const ends of ["answers", "fails", 403, 404] as const) {
      if (way === "mouse" && typeof ends === "number") continue;
      // SLOW(>=2s): a page load, and a page of the list held, then failed with its tries.
      test(`own finished tab: ${name} by ${way} keeps the focus while its page is read, and that read ${typeof ends === "number" ? `is refused with ${ends}` : ends}`, async ({ page }) => {
        test.setTimeout(90_000);
        const { state } = await openFinished(page);
        if (name === "Previous page") {
          await page.getByRole("button", { exact: true, name: "Next page" }).click();
          await expect(page.getByRole("button", { exact: true, name })).not.toHaveAttribute("aria-disabled", "true");
          await page.waitForTimeout(1300);
        }
        const go = Promise.withResolvers<void>();
        state.hold = go.promise;
        state.read = ends;
        const before = state.reads;
        const button = page.getByRole("button", { exact: true, name });
        await button.focus();
        await button.evaluate((element) => Object.assign(window, { pressed: element }));
        const box = await button.boundingBox();
        if (box === null) throw new Error("the button is not drawn");
        const place = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
        await press(page, way, place);
        await expect.poll(() => state.reads).toBeGreaterThan(before);
        await page.waitForTimeout(500);
        const during = await at(page);
        const kept = await onPressed(page);
        const busy = await page.evaluate(() => document.activeElement?.getAttribute("aria-disabled") ?? null);
        const drawn = await table(page).count();
        const shown = await said(page);
        const sent = state.reads;
        await press(page, way, place);
        await page.waitForTimeout(300);
        const twice = state.reads - sent;
        go.resolve();
        if (ends === "fails") await expect(retry(page)).toBeVisible({ timeout: 40_000 });
        if (typeof ends === "number") await expect(table(page)).toHaveCount(0, { timeout: 40_000 });
        await page.waitForTimeout(1500);
        const end = await at(page);
        console.log(`FINISHED ${name}/${way}/${ends}: during ${during} pressed ${kept} held ${busy} table ${drawn} | then: ${shown} | second press reads ${twice} | end ${end} pressed ${await onPressed(page)} table ${await table(page).count()} lines ${await line(page).count()} | the page: ${await said(page)}`);
        expect.soft(kept, "the pressed button has the focus while its page is read").toBe(true);
        expect.soft(busy, "it is held").toBe("true");
        expect.soft(during, "it says that it is busy").toBe(`BUTTON Loading ${name === "Next page" ? "next" : "previous"} page…`);
        expect.soft(drawn, "the last page stays drawn").toBe(1);
        expect.soft(twice, "a second press reads nothing").toBe(0);
        if (ends === "answers") await expect(heading(page), "the heading takes the focus").toBeFocused();
        else if (ends === "fails") {
          await expect.soft(table(page), "the last page stays").toBeVisible();
          await expect.soft(line(page), "one line").toHaveCount(1);
          expect(await onPressed(page), "the pressed button keeps the focus").toBe(true);
          state.read = "answers";
          state.hold = undefined;
          const again = state.reads;
          await page.waitForTimeout(1300);
          await page.keyboard.press("Enter");
          await expect.poll(() => state.reads).toBeGreaterThan(again);
          await expect(heading(page), "pressed again, its page comes").toBeFocused();
          await expect(line(page)).toHaveCount(0);
        } else {
          await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
          expect(end, "the focus after the refusal").not.toBe("BODY");
        }
      });
    }

for (const read of ["fails", 403, 404] as const) {
  // SLOW(>=2s): a page load, and a later read that fails with its tries.
  test(`own finished tab: a later read of the list that ${read === "fails" ? "gets a 503 keeps the page under one line with Retry" : `is refused with ${read} takes the page away`}`, async ({ page }) => {
    test.setTimeout(90_000);
    const { state, third } = await openFinished(page);
    await page.getByRole("button", { exact: true, name: "Next page" }).focus();
    const before = await at(page);
    const reads = state.reads;
    state.read = read;
    await patchIssue(third.key, { status: "done" });
    await expect.poll(() => state.reads, { timeout: 30_000 }).toBeGreaterThan(reads);
    if (read === "fails") await expect(retry(page)).toBeVisible({ timeout: 40_000 });
    else await expect(table(page)).toHaveCount(0, { timeout: 40_000 });
    await page.waitForTimeout(1500);
    const end = await at(page);
    console.log(`FINISHED later read ${read}: before ${before} | end ${end} | table ${await table(page).count()} lines ${await line(page).count()} | the page: ${await said(page)}`);
    if (read !== "fails") {
      await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
      return;
    }
    await expect(table(page), "the page stays").toBeVisible();
    await expect(heading(page), "with its heading").toBeVisible();
    await expect(page.getByRole("tab", { name: "Finished" }), "with its tabs").toBeVisible();
    await expect(line(page), "one line").toHaveCount(1);
    expect(end, "the focus stays").toBe(before);
    state.read = "answers";
    await retry(page).focus();
    await page.keyboard.press("Enter");
    await expect(line(page)).toHaveCount(0);
    await expect(table(page).getByRole("link", { name: /finished later/u })).toBeVisible();
    await page.waitForTimeout(800);
    expect(await at(page), "the focus once Retry has read").not.toBe("BODY");
  });
}

for (const [name, seconds] of [["Next page", 40], ["Next page", 90], ["Previous page", 90]] as const) {
  // SLOW(>=2s): a read of a page is held for longer than a press of a write lasts.
  test(`own finished tab: ${name} by key, refused with 403 after ${seconds} s, gives the focus to Back to inbox`, async ({ page }) => {
    test.setTimeout(240_000);
    const { state } = await openFinished(page);
    if (name === "Previous page") {
      await page.getByRole("button", { exact: true, name: "Next page" }).click();
      await expect(page.getByRole("button", { exact: true, name })).not.toHaveAttribute("aria-disabled", "true");
      await page.waitForTimeout(1300);
    }
    const go = Promise.withResolvers<void>();
    state.hold = go.promise;
    state.read = 403;
    const button = page.getByRole("button", { exact: true, name });
    await button.focus();
    await button.evaluate((element) => Object.assign(window, { pressed: element }));
    await page.keyboard.press("Enter");
    const seen: string[] = [];
    for (let second = 0; second < seconds; second += 5) {
      await page.waitForTimeout(5000);
      const now = `${await onPressed(page)} ${await at(page)} lines ${await line(page).count()}`;
      if (seen.at(-1)?.slice(4) !== now) seen.push(`${String(second + 5).padStart(2)}s ${now}`);
    }
    go.resolve();
    await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible({ timeout: 40_000 });
    await page.waitForTimeout(1500);
    const end = await at(page);
    console.log(`FINISHED slow ${name}/${seconds}: while out ${seen.join(" ; ")} | reads ${state.reads} | end ${end}`);
    expect.soft(seen.every((one) => one.includes("true BUTTON Loading")), "the pressed button keeps the focus and its words").toBe(true);
    expect(end, "the focus after the refusal").toContain("Back to inbox");
  });
}

