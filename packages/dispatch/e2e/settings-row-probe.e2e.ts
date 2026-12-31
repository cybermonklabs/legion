import { setTimeout as sleep } from "node:timers/promises";
import type { BrowserContext, Locator, Page } from "@playwright/test";
import { createProject } from "./api";
import { withIssuePage } from "./issue-page-option";
import { settingsDrawn } from "./settings-drawn";
import { expect, test } from "./test";
import { asUser } from "./users";

const HOLD_MS = 1_000;
const LISTS = /projects|tokens|credential|signin|grant|architecture|delivery|github/;

const box = (page: Page) =>
  page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "New issue page" });

const top = (target: Locator) =>
  target.evaluate((node) => Math.round(node.getBoundingClientRect().top + window.scrollY));

async function readsOfSettings(context: BrowserContext): Promise<string[]> {
  const page = await context.newPage();
  const seen = new Set<string>();
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() === "GET" && path.startsWith("/api/")) seen.add(path);
  });
  await page.goto("/settings");
  await settingsDrawn(page);
  await sleep(1_500);
  await page.close();
  return [...seen].sort();
}

async function press(
  context: BrowserContext,
  options: { held: (path: string) => boolean; hold: number; how: "slow" | "uncheck"; wait: boolean }
) {
  const page = await context.newPage();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.route(
    (url) => url.pathname.startsWith("/api/") && options.held(url.pathname),
    async (route) => {
      if (route.request().method() === "GET") await sleep(options.hold);
      await route.fallback().catch(() => {});
    }
  );
  await page.goto("/settings");
  if (options.wait) await settingsDrawn(page);
  const choice = box(page);
  await expect(choice).toBeChecked();
  const before = await top(choice);
  let words = "";
  if (options.how === "slow") await choice.click({ delay: 1_500 });
  else await choice.uncheck().catch((error: Error) => (words = error.message.split("\n")[0] ?? ""));
  await sleep(1_500);
  const missed = await choice.isChecked();
  const moved = (await top(choice)) - before;
  await page.close();
  return { missed, moved, words };
}

for (const wait of [false, true]) {
  const name = wait ? "with the wait" : "without the wait";

  test(`probe: each answer of Settings held 1 s, a press of 1.5 s, ${name} @webkit`, async ({
    browser,
  }) => {
    test.setTimeout(300_000);
    await createProject({ key: "CORE", name: "Core" });
    const alice = await asUser(browser, "alice");
    await withIssuePage(alice, "alice");
    const reads = await readsOfSettings(alice);
    expect(reads.length, "the probe saw no read of Settings").toBeGreaterThan(4);
    const lines: string[] = [];
    const missed: string[] = [];
    const moved: string[] = [];
    for (const path of reads) {
      const result = await press(alice, {
        held: (read) => read === path,
        hold: HOLD_MS,
        how: "slow",
        wait,
      });
      lines.push(`PROBE ${name} | ${path} | missed ${result.missed} | moved ${result.moved} px`);
      if (result.missed) missed.push(path);
      if (result.moved !== 0) moved.push(path);
    }
    console.log(lines.join("\n"));
    expect.soft(moved, "answers that moved the box after the press began").toEqual([]);
    expect(missed, "answers whose arrival made the press miss").toEqual([]);
    await alice.close();
  });

  test(`probe: the lists of Settings held 0 to 1000 ms, the test's own uncheck, ${name} @webkit`, async ({
    browser,
  }) => {
    test.setTimeout(300_000);
    await createProject({ key: "CORE", name: "Core" });
    const alice = await asUser(browser, "alice");
    await withIssuePage(alice, "alice");
    const lines: string[] = [];
    const missed: number[] = [];
    for (let hold = 0; hold <= 1_000; hold += 40) {
      const result = await press(alice, {
        held: (read) => LISTS.test(read),
        hold,
        how: "uncheck",
        wait,
      });
      lines.push(
        `PROBE ${name} | held ${hold} ms | missed ${result.missed} | moved ${result.moved} px | ${result.words}`
      );
      if (result.missed) missed.push(hold);
    }
    console.log(lines.join("\n"));
    expect(missed, "holds at which uncheck() missed").toEqual([]);
    await alice.close();
  });
}
