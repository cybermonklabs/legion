/** @stack real the server stores each spec as its first version and serves that version to a
 *  cold load of its page, which draws its code blocks from it */
import { type ChildProcess, spawn } from "node:child_process";
import type { CDPSession } from "@playwright/test";
import { createIssue, createProject } from "./api";
import { expect, type Page, test } from "./test";

type Metric = { name: string; value: number };

const busy: ChildProcess[] = [];
test.beforeAll(() => {
  for (let one = 0; one < 8; one += 1) busy.push(spawn("sh", ["-c", "while :; do :; done"]));
});
test.afterAll(() => {
  for (const child of busy.splice(0)) child.kill("SIGKILL");
});

const DRAWN_BLOCKS = 20;
const probes: unknown[] = [];
type Seen = { first: string; firstAt: number; live: number; version: number };
const COUNTED_DRAWS = 3;
const DRAWN = "the blocks are drawn";
const DOCUMENT = "Document version 1";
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

function meanOfShortest(draws: readonly number[]): number {
  const shortest = [...draws].sort((a, b) => a - b).slice(0, COUNTED_DRAWS);
  return shortest.reduce((sum, draw) => sum + draw, 0) / shortest.length;
}

async function firstDrawMs(
  page: Page,
  cdp: CDPSession,
  issueKey: string,
  blocks: string
): Promise<number> {
  let spent = 0;
  let versionSpent = 0;
  const readVersion = ({ metrics, title }: { metrics: Metric[]; title: string }) => {
    if (title === "version drawn")
      versionSpent = 1000 * (metrics.find(({ name }) => name === "ThreadTime")?.value ?? 0);
  };
  cdp.on("Performance.metrics", readVersion);
  const read = ({ metrics, title }: { metrics: Metric[]; title: string }) => {
    if (title !== DRAWN) return;
    spent = 1000 * (metrics.find(({ name }) => name === "ThreadTime")?.value ?? 0);
  };
  cdp.on("Performance.metrics", read);
  try {
    await page.goto(`/issues/${issueKey}/artifact/spec?v=1`);
    await expect(
      page.getByRole("region", { name: DOCUMENT }).locator(blocks),
      `${issueKey} draws its blocks with no delayed timer after the document is on the page and no answer to a request of its own`
    ).toHaveCount(DRAWN_BLOCKS, { timeout: 0 });
    await expect
      .poll(() => spent, {
        message: `Chromium reports ${issueKey}'s ThreadTime at the draw`,
        timeout: 0,
      })
      .toBeGreaterThan(0);
    await expect.poll(() => versionSpent, { timeout: 0 }).toBeGreaterThan(0);
    const seen = await page.evaluate(() => (window as unknown as { probe: Seen }).probe);
    probes.push({ issueKey, spent, versionSpent, ...seen });
    return spent;
  } finally {
    cdp.off("Performance.metrics", read);
    cdp.off("Performance.metrics", readVersion);
  }
}

function withoutIds(url: string): string {
  return url
    .replace(/CORE-\d+/g, "CORE")
    .replace(/[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}/g, "id");
}

// SLOW(>=2s): loads a version of 20 highlighted code blocks and one of the same blocks plain, seven times each.
test("the first draw of 20 highlighted code blocks of 40 lines waits for no delayed timer after the document is on the page and no request of its own, and takes the main thread at most 10% longer than of the same blocks plain, by the mean of the 3 shortest of 7 loads", async ({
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
  await page.addInitScript(
    ({ count, document: label, drawn: title }) => {
      const { setInterval: every, setTimeout: soon } = window;
      const onPage = () => document.querySelector(`section[aria-label="${label}"]`) !== null;
      Object.assign(window, {
        setInterval: (run: TimerHandler, wait?: number, ...given: unknown[]) =>
          onPage() ? 0 : every(run, wait, ...given),
        setTimeout: (run: TimerHandler, wait = 0, ...given: unknown[]) =>
          wait > 0 && onPage() ? 0 : soon(run, wait, ...given),
      });
      const watch = new MutationObserver(() => {
        if (document.querySelectorAll("pre > code").length < count) return;
        watch.disconnect();
        requestAnimationFrame(() => soon(() => console.timeStamp(title)));
      });
      watch.observe(document, { childList: true, subtree: true });
    },
    { count: DRAWN_BLOCKS, document: DOCUMENT, drawn: DRAWN }
  );
  await page.addInitScript((count) => {
    const seen = { first: "", firstAt: 0, live: 0, version: 0 };
    Object.assign(window, { probe: seen });
    const look = new MutationObserver(() => {
      const version = document.querySelectorAll('[data-testid="version-view"] pre > code').length;
      const live = document.querySelectorAll("pre > code").length - version;
      if (seen.firstAt === 0 && version + live >= count) {
        seen.firstAt = performance.now();
        seen.first = `version ${version} live ${live}`;
      }
      if (seen.live === 0 && live >= count) seen.live = performance.now();
      if (seen.version === 0 && version >= count) {
        seen.version = performance.now();
        requestAnimationFrame(() => setTimeout(() => console.timeStamp("version drawn"), 0));
      }
    });
    look.observe(document, { childList: true, subtree: true });
  }, DRAWN_BLOCKS);
  let plainAsks = true;
  const plainRequests = new Set<string>();
  const held: string[] = [];
  const drawn = Promise.withResolvers<void>();
  await context.route("**/*", async (route) => {
    const request = withoutIds(route.request().url());
    if (plainAsks) plainRequests.add(request);
    else if (!plainRequests.has(request)) {
      held.push(request);
      await drawn.promise;
    }
    await route.continue();
  });
  const cdp = await context.newCDPSession(page);
  await cdp.send("Performance.enable");
  const draws: Record<"highlighted" | "plain", number[]> = { highlighted: [], plain: [] };
  for (let load = 0; load < 7; load += 1) {
    draws.plain.push(
      await firstDrawMs(
        page,
        cdp,
        plain.key,
        'pre:not([data-language]) > code, pre[data-language=""] > code'
      )
    );
    plainAsks = false;
    draws.highlighted.push(
      await firstDrawMs(page, cdp, highlighted.key, 'pre[data-language="go"] > code')
    );
  }
  const tokens = page.getByRole("region", { name: DOCUMENT }).locator(".proof-code-token");
  await expect
    .poll(() => held, { message: "the highlighter's file is among the requests held", timeout: 0 })
    .toContainEqual(expect.stringContaining("/assets/code-highlighting.worker-"));
  expect(await tokens.count()).toBe(0);
  drawn.resolve();
  await expect(tokens.first()).toBeAttached({ timeout: 0 });
  console.log(`PROBE ${JSON.stringify(probes.splice(0))}`);
  const reading = JSON.stringify(draws);
  test.info().annotations.push({
    description: reading,
    type: "main thread up to the first draw (ms)",
  });
  expect(meanOfShortest(draws.highlighted), reading).toBeLessThanOrEqual(
    meanOfShortest(draws.plain) * 1.1
  );
});
