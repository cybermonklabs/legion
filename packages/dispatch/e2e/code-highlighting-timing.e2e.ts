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

async function firstDraw(page: Page, issueKey: string, blocks: string): Promise<number> {
  await page.goto(`/issues/${issueKey}/artifact/spec?v=1`);
  const region = page.getByRole("region", { name: "Document version 1" });
  await expect(region.locator(blocks)).toHaveCount(DRAWN_BLOCKS);
  return page.evaluate(() => {
    if (window.codeFirstDraw === undefined) throw new Error("the page holds no first-draw watch");
    return window.codeFirstDraw;
  });
}

// SLOW(>=2s): loads a version of 20 highlighted code blocks and one of the same blocks plain, seven times each.
test("the first draw of 20 highlighted code blocks of 40 lines is at most 10% later than of the same blocks plain, fastest of 7 loads", async ({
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
    const { promise, resolve } = Promise.withResolvers<number>();
    window.codeFirstDraw = promise;
    const watch = new MutationObserver(() => {
      if (document.querySelectorAll("pre > code").length < count) return;
      watch.disconnect();
      requestAnimationFrame(() => setTimeout(() => resolve(performance.now())));
    });
    watch.observe(document, { childList: true, subtree: true });
  }, DRAWN_BLOCKS);
  const draws: Record<"highlighted" | "plain", number[]> = { highlighted: [], plain: [] };
  for (let load = 0; load < 7; load += 1) {
    draws.plain.push(
      await firstDraw(
        page,
        plain.key,
        'pre:not([data-language]) > code, pre[data-language=""] > code'
      )
    );
    draws.highlighted.push(
      await firstDraw(page, highlighted.key, 'pre[data-language="go"] > code')
    );
  }
  await expect(
    page.getByRole("region", { name: "Document version 1" }).locator(".proof-code-token").first()
  ).toBeAttached();
  const reading = JSON.stringify(draws);
  test.info().annotations.push({ description: reading, type: "first draws (ms)" });
  expect(Math.min(...draws.highlighted), reading).toBeLessThanOrEqual(
    Math.min(...draws.plain) * 1.1
  );
});
