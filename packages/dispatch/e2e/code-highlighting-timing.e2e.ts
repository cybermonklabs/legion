/** @stack real the server stores each spec as its first version and serves that version to a
 *  cold load of its page, which draws its code blocks from it */
import { type ChildProcess, spawn } from "node:child_process";

import { createIssue, createProject } from "./api";
import { expect, type Page, test } from "./test";

declare global {
  interface Window {
    codeFirstDraw?: Promise<number>;
  }
}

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

async function firstDraw(page: Page, issueKey: string, blocks: string): Promise<number> {
  await page.goto(`/issues/${issueKey}/artifact/spec?v=1`);
  const region = page.getByRole("region", { name: "Document version 1" });
  await expect(region.locator(blocks)).toHaveCount(DRAWN_BLOCKS);
  return page.evaluate(() => {
    if (window.codeFirstDraw === undefined) throw new Error("the page holds no first-draw watch");
    return window.codeFirstDraw;
  });
}

test("MEASURE the first draw", async ({ context, page }) => {
  test.setTimeout(840_000);
  await createProject({ key: "CORE", name: "Core" });
  const issues = {
    highlighted: await createIssue({ project: "CORE", spec: drawnBlocks("go"), title: "Highlighted" }),
    plain: await createIssue({ force: true, project: "CORE", spec: drawnBlocks(""), title: "Plain" }),
  };
  const held = Promise.withResolvers<void>();
  await context.route("**/assets/code-highlighting.worker-*.js", async (route) => {
    await held.promise;
    await route.abort().catch(() => {});
  });
  await page.addInitScript((count) => {
    const { promise, resolve } = Promise.withResolvers<number>();
    window.codeFirstDraw = promise;
    Reflect.set(window, "plantMs", Number(localStorage.getItem("plantMs") ?? 0));
    const watch = new MutationObserver(() => {
      if (document.querySelectorAll("pre > code").length < count) return;
      watch.disconnect();
      requestAnimationFrame(() => setTimeout(() => resolve(performance.now())));
    });
    watch.observe(document, { childList: true, subtree: true });
  }, DRAWN_BLOCKS);
  const cdp = await context.newCDPSession(page);
  await cdp.send("Performance.enable", { timeDomain: "threadTicks" });
  const read = async () => {
    const { metrics } = await cdp.send("Performance.getMetrics");
    const at = (name: string) => metrics.find((one) => one.name === name)?.value ?? null;
    return ["ThreadTime", "TaskDuration", "ScriptDuration", "LayoutDuration", "RecalcStyleDuration"].map(at);
  };
  await page.goto(`/issues/${issues.plain.key}/artifact/spec?v=1`);
  const busy: ChildProcess[] = [];
  try {
    for (const beside of [0, 8]) {
      for (let one = 0; one < beside; one += 1) busy.push(spawn("sh", ["-c", "while :; do :; done"]));
      for (let round = 0; round < 4; round += 1) {
        for (const plantMs of [0, 2, 15]) {
          await page.evaluate((ms) => localStorage.setItem("plantMs", String(ms)), plantMs);
          for (let load = 0; load < 7; load += 1) {
            for (const kind of ["plain", "highlighted"] as const) {
              const before = await read();
              await page.goto(`/issues/${issues[kind].key}/artifact/spec?v=1`, { waitUntil: "commit" });
              const wall = await page.evaluate(() => window.codeFirstDraw);
              const after = await read();
              await expect(page.getByRole("region", { name: "Document version 1" }).locator("pre > code")).toHaveCount(DRAWN_BLOCKS);
              console.log(`FIGURE ${JSON.stringify({ after, before, beside, kind, load, plantMs, round, wall })}`);
            }
          }
        }
      }
    }
  } finally {
    for (const child of busy) child.kill("SIGKILL");
    held.resolve();
  }
});
