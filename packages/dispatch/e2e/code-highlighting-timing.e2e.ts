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
  await expect(
    region.locator(blocks),
    `${issueKey} draws its blocks while no timer fires and no request of its own is answered`
  ).toHaveCount(DRAWN_BLOCKS, { timeout: 0 });
  await page.evaluate(() => {
    if (window.codeFirstDraw === undefined) throw new Error("the page holds no first-draw watch");
    return window.codeFirstDraw;
  });
}

function withoutIds(url: string): string {
  return url
    .replace(/CORE-\d+/g, "CORE")
    .replace(/[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}/g, "id");
}

async function mainThreadMs(cdp: CDPSession): Promise<number> {
  const { metrics } = await cdp.send("Performance.getMetrics");
  const spent = metrics.find(({ name }) => name === "ThreadTime");
  if (spent === undefined) throw new Error("Chromium reports no ThreadTime");
  return spent.value * 1000;
}

// SLOW(>=2s): loads a version of 20 highlighted code blocks and one of the same blocks plain, seven times each.
test("the first draw of 20 highlighted code blocks of 40 lines waits for no timer and no request of its own, and takes the main thread at most 10% longer than of the same blocks plain, shortest of 7 loads", async ({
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
    const soon = window.setTimeout;
    Object.assign(window, {
      setInterval: () => 0,
      setTimeout: (run: TimerHandler, wait = 0, ...given: unknown[]) =>
        wait > 0 ? 0 : soon(run, 0, ...given),
    });
    const { promise, resolve } = Promise.withResolvers<void>();
    window.codeFirstDraw = promise;
    const seen = { fallback: 0, drawn: 0 };
    Object.assign(window, { probeSeen: seen });
    const probe = new MutationObserver(() => {
      if (seen.fallback === 0 && document.querySelector('#main-content > [aria-busy="true"]') !== null)
        seen.fallback = performance.now();
      if (
        seen.drawn === 0 &&
        document.querySelectorAll('[data-testid="version-view"] pre > code').length >= count
      ) {
        seen.drawn = performance.now();
        console.timeStamp("drawn");
        requestAnimationFrame(() => soon(() => console.timeStamp("painted"), 0));
      }
    });
    probe.observe(document, { childList: true, subtree: true });
    const watch = new MutationObserver(() => {
      if (document.querySelectorAll("pre > code").length < count) return;
      watch.disconnect();
      requestAnimationFrame(() => setTimeout(resolve));
    });
    watch.observe(document, { childList: true, subtree: true });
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
  await cdp.send("Performance.enable", { timeDomain: "threadTicks" });
  const marks: Record<string, number> = {};
  cdp.on("Performance.metrics", ({ title, metrics }) => {
    marks[title] = 1000 * (metrics.find(({ name }) => name === "ThreadTime")?.value ?? -1);
  });
  const probes: unknown[] = [];
  const note = async (kind: string, read: number) => {
    const seen = await page.evaluate(() => {
      const all = performance.getEntriesByType("resource") as PerformanceResourceTiming[];
      const end = (part: string) => all.find(({ name }) => name.includes(part))?.responseEnd ?? -1;
      const whoami = end("/auth/whoami");
      return {
        ...(window as unknown as { probeSeen: { fallback: number; drawn: number } }).probeSeen,
        issuePage: end("/assets/IssuePage-"),
        lastScript: Math.max(
          ...all
            .filter(({ name, startTime }) => /\.js$/.test(name) && startTime < whoami)
            .map(({ responseEnd }) => responseEnd)
        ),
        whoami,
      };
    });
    probes.push({ kind, read, ...marks, ...seen });
    for (const name of Object.keys(marks)) delete marks[name];
  };
  const draws: Record<"highlighted" | "plain", number[]> = { highlighted: [], plain: [] };
  for (let load = 0; load < 7; load += 1) {
    await firstDraw(
      page,
      plain.key,
      'pre:not([data-language]) > code, pre[data-language=""] > code'
    );
    plainAsks = false;
    draws.plain.push(await mainThreadMs(cdp));
    await note("plain", draws.plain.at(-1) ?? -1);
    await firstDraw(page, highlighted.key, 'pre[data-language="go"] > code');
    draws.highlighted.push(await mainThreadMs(cdp));
    await note("highlighted", draws.highlighted.at(-1) ?? -1);
  }
  const tokens = page
    .getByRole("region", { name: "Document version 1" })
    .locator(".proof-code-token");
  await expect
    .poll(() => held, { message: "the highlighter's file is among the requests held", timeout: 0 })
    .toContainEqual(expect.stringContaining("/assets/code-highlighting.worker-"));
  await expect(tokens).toHaveCount(0);
  drawn.resolve();
  await expect(tokens.first()).toBeAttached({ timeout: 0 });
  test.info().annotations.push({ description: JSON.stringify(probes), type: "probe" });
  console.log(`PROBE ${JSON.stringify(probes)}`);
  const reading = JSON.stringify(draws);
  test.info().annotations.push({
    description: reading,
    type: "main thread up to the first draw (ms)",
  });
  expect(Math.min(...draws.highlighted), reading).toBeLessThanOrEqual(
    Math.min(...draws.plain) * 1.1
  );
});
