/** @stack real the server stores each spec as its first version and serves that version to a
 *  cold load of its page, which draws its code blocks from it */
import { type ChildProcess, spawn } from "node:child_process";
import type { CDPSession } from "@playwright/test";
import { createIssue, createProject } from "./api";
import { expect, type Page, test } from "./test";

declare global {
  interface Window {
    codeFirstDraw?: Promise<void>;
  }
}

const busy: ChildProcess[] = [];
test.beforeAll(() => {
  for (let one = 0; one < 8; one += 1) busy.push(spawn("sh", ["-c", "while :; do :; done"]));
});
test.afterAll(() => {
  for (const child of busy.splice(0)) child.kill("SIGKILL");
});

const DRAWN_BLOCKS = 20;
const BLOCK_BODY = Array.from(
  { length: 38 },
  (_, line) => `\tvalue${line} := compute(${line}, "text") // ${line}`
).join("\n");

function drawnBlocks(info: string): string {
  return Array.from(
    { length: DRAWN_BLOCKS },
    (_, index) => `Block ${index}.\n\n\`\`\`${info}\nfunc f${index}() {\n${BLOCK_BODY}\n}\n\`\`\``
  ).join("\n\n");
}

async function firstDraw(page: Page, issueKey: string, blocks: string): Promise<void> {
  await page.goto(`/issues/${issueKey}/artifact/spec?v=1`);
  const region = page.getByRole("region", { name: "Document version 1" });
  await expect(region.locator(blocks)).toHaveCount(DRAWN_BLOCKS);
  await page.evaluate(() => {
    if (window.codeFirstDraw === undefined) throw new Error("the page holds no first-draw watch");
    return window.codeFirstDraw;
  });
}

async function mainThreadMs(cdp: CDPSession): Promise<number> {
  const { metrics } = await cdp.send("Performance.getMetrics");
  const spent = metrics.find(({ name }) => name === "ThreadTime");
  if (spent === undefined) throw new Error("Chromium reports no ThreadTime");
  return spent.value * 1000;
}

// SLOW(>=2s): loads a version of 20 highlighted code blocks and one of the same blocks plain, seven times each.
test("the first draw of 20 highlighted code blocks of 40 lines waits for no highlighter and takes the main thread at most 10% longer than of the same blocks plain, shortest of 7 loads", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const highlighted = await createIssue({
    project: "CORE",
    spec: drawnBlocks("go"),
    title: "Highlighted",
  });
  const plain = await createIssue({
    force: true,
    project: "CORE",
    spec: drawnBlocks(""),
    title: "Plain",
  });
  await page.addInitScript((count) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    window.codeFirstDraw = promise;
    const watch = new MutationObserver(() => {
      if (document.querySelectorAll("pre > code").length < count) return;
      watch.disconnect();
      requestAnimationFrame(() => setTimeout(resolve));
    });
    watch.observe(document, { childList: true, subtree: true });
  }, DRAWN_BLOCKS);
  const asked = Promise.withResolvers<void>();
  const drawn = Promise.withResolvers<void>();
  await context.route("**/assets/code-highlighting.worker-*.js", async (route) => {
    asked.resolve();
    await drawn.promise;
    await route.continue();
  });
  const cdp = await context.newCDPSession(page);
  await cdp.send("Performance.enable", { timeDomain: "threadTicks" });
  const draws: Record<"highlighted" | "plain", number[]> = { highlighted: [], plain: [] };
  for (let load = 0; load < 7; load += 1) {
    await firstDraw(
      page,
      plain.key,
      'pre:not([data-language]) > code, pre[data-language=""] > code'
    );
    draws.plain.push(await mainThreadMs(cdp));
    await firstDraw(page, highlighted.key, 'pre[data-language="go"] > code');
    draws.highlighted.push(await mainThreadMs(cdp));
  }
  const tokens = page
    .getByRole("region", { name: "Document version 1" })
    .locator(".proof-code-token");
  await asked.promise;
  await expect(tokens).toHaveCount(0);
  drawn.resolve();
  await expect(tokens.first()).toBeAttached();
  const reading = JSON.stringify(draws);
  test.info().annotations.push({
    description: reading,
    type: "main thread up to the first draw (ms)",
  });
  expect(Math.min(...draws.highlighted), reading).toBeLessThanOrEqual(
    Math.min(...draws.plain) * 1.1
  );
});
