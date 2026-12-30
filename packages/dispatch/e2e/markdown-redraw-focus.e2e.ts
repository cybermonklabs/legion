/** @stack real A link focused in the Inbox drawer keeps its focus when the row's Markdown draws again. */
import { mkdirSync, writeFileSync } from "node:fs";

import type { Page } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { asSession } from "./inbox-threads";
import { pressOnceTheShellListens } from "./keyboard";
import { expect, test } from "./test";

test.use({ trace: { mode: "on", screenshots: true, snapshots: true, sources: true } });

const AWAY = "https://example.com/a";

async function seed(origin: string) {
  await createProject({ key: "CORE", name: "Core" });
  const other = await createIssue({ project: "CORE", title: "Ledger handover" });
  const reference = `dispatch://${other.key}`;
  const links = `Read [a page elsewhere](${AWAY}), [the other issue](${reference}), its key ${other.key} and [the other issue's page](${origin}/issues/${other.key}).`;
  const host = await createIssue({
    project: "CORE",
    spec: `# Mirror replay\n\n${links}\n`,
    title: "Mirror replay",
  });
  const ask = await createAsk(host.key, { question: `Which page? ${links}` }, asSession());
  return { askId: ask.id };
}

async function record(page: Page, askId: string): Promise<void> {
  await page.evaluate((rowId) => {
    const w = window as unknown as Record<string, unknown>;
    const lines: string[] = [];
    w.__probe = lines;
    w.__swaps = 0;
    w.__focused = false;
    const t0 = performance.now();
    const describe = (n: unknown): string => {
      if (n === null || n === undefined) return "null";
      if (!(n instanceof Element)) return n instanceof Node ? n.nodeName : String(n);
      const name = (n.getAttribute("aria-label") ?? n.textContent ?? "")
        .trim()
        .replace(/\s+/g, " ")
        .slice(0, 40);
      const id = n.getAttribute("data-testid") ?? n.getAttribute("data-inbox-row") ?? "";
      return `<${n.tagName.toLowerCase()} name="${name}" id=${id} connected=${n.isConnected}>`;
    };
    const log = (s: string) => lines.push(`${(performance.now() - t0).toFixed(1)}ms ${s}`);
    w.__log = log;
    for (const type of ["focusin", "focusout"]) {
      document.addEventListener(
        type,
        (e) => {
          log(`${type} target=${describe(e.target)} related=${describe((e as FocusEvent).relatedTarget)}`);
        },
        true
      );
    }
    const drawerLink = (): HTMLAnchorElement | undefined =>
      Array.from(
        document.querySelectorAll<HTMLAnchorElement>(
          `[data-testid="inbox-drawer"] [data-inbox-row="${rowId}"] a`
        )
      ).find((a) => a.textContent?.trim() === "a page elsewhere");
    const holdsLink = (n: Node) =>
      n instanceof Element &&
      (n.matches("a") ? [n] : Array.from(n.querySelectorAll("a"))).some(
        (a) => a.textContent?.trim() === "a page elsewhere"
      );
    let focusedNode: Element | undefined;
    new MutationObserver((records) => {
      for (const r of records) {
        for (const n of r.removedNodes) {
          if (!holdsLink(n)) continue;
          log(`REMOVED ${describe(n)} from ${describe(r.target)}`);
          if (focusedNode !== undefined && !focusedNode.isConnected) {
            w.__swaps = (w.__swaps as number) + 1;
            log(`SWAP: the focused link is gone; active=${describe(document.activeElement)}`);
          }
        }
        for (const n of r.addedNodes) if (holdsLink(n)) log(`ADDED ${describe(n)} to ${describe(r.target)}`);
      }
      const link = drawerLink();
      if (!w.__focused && link !== undefined) {
        w.__focused = true;
        focusedNode = link;
        log(`TEST: plain .focus() on the drawer link at its first paint`);
        link.focus();
        log(`TEST: after .focus(): active=${describe(document.activeElement)}`);
      }
    }).observe(document.body, { childList: true, subtree: true });
    new PerformanceObserver((list) => {
      for (const e of list.getEntries()) {
        const timing = e as PerformanceResourceTiming;
        log(
          `RESOURCE ${timing.initiatorType} ${timing.name.replace(location.origin, "").slice(0, 120)} start=${(timing.startTime - t0).toFixed(1)}ms end=${(timing.responseEnd - t0).toFixed(1)}ms`
        );
      }
    }).observe({ type: "resource" });
    log(`recorder on; active=${describe(document.activeElement)}`);
  }, askId);
}

async function dump(page: Page, label: string): Promise<void> {
  const probe = await page.evaluate(() => (window as unknown as { __probe: string[] }).__probe);
  const text = [`FOCUSPROBE ${label} pid=${process.pid} at=${new Date().toISOString()}`, ...probe].join("\n");
  console.log(text);
  const outDir = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
  if (outDir) {
    mkdirSync(`${outDir}/focusprobe`, { recursive: true });
    writeFileSync(`${outDir}/focusprobe/${label}-${process.pid}-${Date.now()}.txt`, text);
  }
}

for (const round of [1, 2, 3, 4, 5]) {
  // SLOW(>=2s): seed an ask with links, open the drawer over a project and wait for the row's second paint.
  test(`redraw-focus ${round}: a link focused at the drawer row's first paint keeps its focus through the row's next paint`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto("/agents");
    const { askId } = await seed(new URL(page.url()).origin);
    await page.goto("/projects/CORE");
    await record(page, askId);
    await pressOnceTheShellListens(page, "i");
    const drawer = page.getByRole("dialog", { name: "Inbox" });
    const drawerLink = drawer
      .locator(`[data-inbox-row="${askId}"]`)
      .getByRole("link", { exact: true, name: "a page elsewhere" });
    await expect(drawerLink).toBeVisible();
    try {
      await expect
        .poll(() => page.evaluate(() => (window as unknown as { __swaps: number }).__swaps), {
          message: "the row's Markdown drew again after the link was focused",
          timeout: 10_000,
        })
        .toBeGreaterThan(0);
      await page.waitForTimeout(300);
      await page.evaluate(() => {
        const w = window as unknown as { __log: (s: string) => void };
        const active = document.activeElement;
        w.__log(
          `TEST: 300 ms after the swap: active=<${active?.tagName.toLowerCase()} text="${active?.textContent?.trim().slice(0, 40)}">`
        );
      });
    } finally {
      await dump(page, `round${round}`);
    }
    await expect(drawerLink).toBeFocused({ timeout: 1000 });
  });
}
