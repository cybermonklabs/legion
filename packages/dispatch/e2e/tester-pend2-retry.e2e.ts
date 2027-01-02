/** @stack real The case refuses the first two writes itself; Dispatch takes them when they are sent again. */
import type { Page } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { afterPress } from "./held-press";
import { pendingWrites } from "./keyed-writes";
import { refuseStartNext } from "./foot-floats";
import { expect, test } from "./test";
import { asUser } from "./users";

const queued = async (title: string) => patchIssue((await createIssue({ project: "KW", title })).key, { labels: ["legion"], status: "todo" });

const focusOf = (page: Page) =>
  page.evaluate(() => {
    const node = document.activeElement;
    if (node === null || node === document.body) return "BODY";
    const row = node.closest("[data-pending-write]");
    return `${node.tagName} ${node.getAttribute("aria-label") ?? node.id ?? ""} ${node.textContent?.trim().slice(0, 40)}${row === null ? "" : " IN A ROW OF PENDING CHANGES"}`;
  });

async function twoRefused(page: Page) {
  await createProject({ key: "KW", name: "Keyed writes" });
  const children = [];
  await queued("First in the queue");
  for (const title of ["First write", "Second write"]) children.push(await queued(title));
  const at = { gate: Promise.resolve(), refuse: true, writes: 0 };
  await page.setViewportSize({ height: 800, width: 1280 });
  await page.route((url) => /^\/api\/v\d+\/issues\/KW-\d+$/u.test(url.pathname), async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    at.writes += 1;
    if (at.refuse) return route.fulfill({ json: { code: "FORBIDDEN", error: "Move refused" }, status: 403 });
    await at.gate;
    return route.fallback();
  });
  await page.goto("/projects/KW/issues");
  for (const child of children) {
    await refuseStartNext(page, child.key);
    await page.getByRole("checkbox", { exact: true, name: `Select ${child.key}` }).uncheck();
  }
  const retry = pendingWrites(page).getByRole("button", { exact: true, name: "Retry" });
  await expect(retry, "STEP both writes are refused").toHaveCount(2);
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await expect(retry, "STEP both rows are still there on the Inbox").toHaveCount(2);
  at.refuse = false;
  at.writes = 0;
  await page.waitForTimeout(1_200);
  return { at, retry };
}

for (const by of ["a click", "Enter"] as const) {
  // SLOW(>=2s): two page loads, and a second between two presses of the same place.
  test(`own Pending changes: Retry by ${by}, first with a second row beside it, then on the last row`, async ({ browser }) => {
    test.setTimeout(180_000);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const { at, retry } = await twoRefused(page);
      for (const left of [1, 0]) {
        let open: () => void = () => {};
        at.gate = new Promise<void>((resolve) => { open = resolve; });
        const before = at.writes;
        if (by === "Enter") {
          await retry.first().focus();
          await page.keyboard.press("Enter");
        } else {
          await retry.first().click();
        }
        await expect.poll(() => at.writes, { message: "STEP Retry sends the write" }).toBe(before + 1);
        await afterPress(page);
        console.log(`WHILE OUT, ${left} ROW LEFT`, await focusOf(page));
        expect.soft(await focusOf(page), `STEP the focus is on a control while the write is out, ${left} left`).not.toBe("BODY");
        open();
        await expect(pendingWrites(page).locator("[data-pending-write]"), "STEP the row goes").toHaveCount(left, { timeout: 30_000 });
        await afterPress(page);
        await page.waitForTimeout(500);
        console.log(`LANDED, ${left} ROW LEFT`, await focusOf(page));
        expect.soft(await focusOf(page), `STEP the focus is on a control that stays, ${left} left`).not.toBe("BODY");
        await page.waitForTimeout(1_200);
      }
      expect(at.writes, "STEP each write is sent once").toBe(2);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): two page loads and a held write.
test("own Pending changes: a reader who presses Retry and then an empty spot of the page gets no focus back when the row goes", async ({ browser }) => {
  test.setTimeout(180_000);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const { at, retry } = await twoRefused(page);
    let open: () => void = () => {};
    at.gate = new Promise<void>((resolve) => { open = resolve; });
    await retry.first().click();
    await expect.poll(() => at.writes).toBe(1);
    const spot = await page.evaluate(() => {
      const controls = "a, button, input, textarea, select, label, summary, [role], [data-pending-write]";
      for (const without of [`${controls}, [tabindex]`, `${controls}, [tabindex]:not(#main-content)`]) {
        for (let y = 60; y < window.innerHeight; y += 20) {
          for (let x = 10; x < window.innerWidth; x += 20) {
            const node = document.elementFromPoint(x, y);
            if (node !== null && node.closest(without) === null) return { x, y };
          }
        }
      }
      return null;
    });
    if (spot === null) throw new Error("the page has no empty spot");
    await page.mouse.click(spot.x, spot.y);
    await afterPress(page);
    const place = await focusOf(page);
    expect(place, "STEP the click takes the focus off every control").toMatch(/^(?:BODY$|MAIN )/u);
    open();
    await expect(pendingWrites(page).locator("[data-pending-write]")).toHaveCount(1, { timeout: 30_000 });
    await afterPress(page);
    await page.waitForTimeout(500);
    console.log("PLACE", place, "AFTER", await focusOf(page));
    expect(await focusOf(page), "STEP the page does not take the focus back from the reader").toBe(place);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two page loads.
test("own Pending changes: Discard by a click, first with a second row beside it, then on the last row", async ({ browser }) => {
  test.setTimeout(180_000);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const { at } = await twoRefused(page);
    for (const left of [1, 0]) {
      await pendingWrites(page).getByRole("button", { exact: true, name: "Discard" }).first().click();
      await expect(pendingWrites(page).locator("[data-pending-write]")).toHaveCount(left);
      await afterPress(page);
      await page.waitForTimeout(1_200);
      console.log(`DISCARDED, ${left} ROW LEFT`, await focusOf(page));
      expect.soft(await focusOf(page), `STEP the focus is on a control that stays, ${left} left`).not.toBe("BODY");
    }
    expect(at.writes, "STEP nothing is sent").toBe(0);
  } finally {
    await alice.close();
  }
});
