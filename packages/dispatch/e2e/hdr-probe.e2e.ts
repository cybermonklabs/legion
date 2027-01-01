/** @stack real probe of the new head's geometry */
import { patchIssue } from "./api";
import { gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { MEASURED_TITLE, seedHeader, TWENTY_LABELS, viewportAt } from "./issue-page-p";
import { writePullRequestHead } from "./pull-request-heads";
import { test } from "./test";
import { asUser } from "./users";

test("probe labels room", async ({ browser }) => {
  test.setTimeout(600_000);
  const seeded = await seedHeader();
  await patchIssue(seeded.key, { labels: [...TWENTY_LABELS] });
  const context = await asUser(browser, "alice");
  await withIssuePage(context, "alice");
  const page = await context.newPage();
  const rows: unknown[] = [];
  for (const width of [990, 1024, 1080, 1120, 1160, 1200, 1240, 1280, 1320, 1360, 1400, 1440]) {
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, `/issues/${seeded.key}`);
    await page.waitForTimeout(2_500);
    rows.push(
      await page.evaluate((width) => {
        const box = document.querySelector('[data-testid="issue-header-labels"]');
        const line = document.querySelector('[data-testid="issue-state-actions"]');
        return {
          box: box?.getBoundingClientRect().width,
          chips: box?.querySelectorAll("[data-header-label]").length,
          details: document.querySelector("aside[data-details]") !== null,
          line: line?.getBoundingClientRect().width,
          width,
        };
      }, width)
    );
  }
  console.log(`PROBE-LABELS ${JSON.stringify(rows)}`);
  await context.close();
});

test("probe head parts", async ({ browser }) => {
  test.setTimeout(600_000);
  const seeded = await seedHeader();
  await patchIssue(seeded.parentKey, {
    title:
      "The parent of the header's issue, whose title is long enough that the path above the head has to cut it",
  });
  await patchIssue(seeded.key, { labels: ["dispatch", "layout", "redesign"], title: MEASURED_TITLE });
  await writePullRequestHead({
    event: "2026-11-10T10:00:00Z",
    issue: seeded.key,
    number: 101,
    state: "open",
    url: "https://github.com/acme/widgets/pull/101",
  });
  const context = await asUser(browser, "alice");
  await withIssuePage(context, "alice");
  const page = await context.newPage();
  for (const width of [1440, 1280, 1279, 1024, 767, 761, 760, 390]) {
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await page.waitForTimeout(2_500);
    const read = await page.evaluate(() => {
      const header = document.querySelector("[data-issue-page] header[data-issue-header]");
      const at = (selector: string) => {
        const node = header?.querySelector(selector) ?? null;
        if (node === null) return null;
        const box = node.getBoundingClientRect();
        return {
          h: Math.round(box.height),
          shown: (node as HTMLElement).checkVisibility(),
          text: (node.textContent ?? "").trim().slice(0, 50),
          top: Math.round(box.top),
          w: Math.round(box.width),
          x: Math.round(box.left),
        };
      };
      const line = header?.querySelector('[data-testid="issue-state-actions"]');
      const items: string[] = [];
      const walk = (node: Element) => {
        for (const child of node.children) {
          const style = getComputedStyle(child);
          if (style.display === "contents") walk(child);
          else if (style.display !== "none" && (child as HTMLElement).checkVisibility()) {
            const box = child.getBoundingClientRect();
            if (box.width === 0 && box.height === 0) continue;
            items.push(
              `${Math.round(box.left)}-${Math.round(box.right)}@${Math.round(box.top)}:${(child.getAttribute("data-testid") ?? child.textContent ?? "").trim().slice(0, 24)}`
            );
          }
        }
      };
      if (line) walk(line);
      return {
        block: at("[data-identity-block]"),
        close: at('[data-issue-action="close"]'),
        details: at('[data-testid="issue-details-control"]'),
        gap: line ? getComputedStyle(line).columnGap : null,
        h1: at("h1"),
        identity: at('[data-testid="issue-identity"]'),
        items,
        menu: at('button[aria-label="Issue actions"]'),
        nav: at('button[aria-label="Open navigation"]'),
        parentTitle: at("[data-path-title]"),
        path: at('[data-testid="issue-path"]'),
        pin: at('[data-issue-action="pin"]'),
        project: at('[data-testid="issue-path"] > span'),
        properties: at('[data-testid="issue-state-actions"]'),
        published: getComputedStyle(document.documentElement).getPropertyValue(
          "--issue-identity-height"
        ),
        scrollHeight: document.scrollingElement?.scrollHeight,
        state: at('[data-testid="issue-head-state"]'),
        status: at('[data-list-part="status"]'),
        tabs: (() => {
          const tabs = document.querySelector('[role="tablist"]');
          return tabs ? Math.round(tabs.getBoundingClientRect().top) : null;
        })(),
        viewRow: (() => {
          const row = document.querySelector("[data-filter-row]");
          return row ? Math.round(row.getBoundingClientRect().top) : null;
        })(),
        waiting: at('[data-testid="issue-whose-turn"]'),
      };
    });
    console.log(`PROBE-PARTS ${width} ${JSON.stringify(read)}`);
    await page.mouse.move(width / 2, 500);
    await page.mouse.wheel(0, 800);
    await page.waitForTimeout(800);
    const after = await page.evaluate(() => ({
      block: document.querySelector("[data-identity-block]")?.getBoundingClientRect().top,
      scrolled: document.querySelector("[data-scrolled-title]")?.getAttribute("data-scrolled-title"),
      scrollers: [document.scrollingElement, ...document.querySelectorAll("*")]
        .filter((node): node is Element => node !== null && node.scrollTop > 0)
        .map((node) => `${node.tagName}.${String(node.className).slice(0, 40)}:${node.scrollTop}`),
      viewRow: document.querySelector("[data-filter-row]")?.getBoundingClientRect().top,
      y: window.scrollY,
    }));
    console.log(`PROBE-SCROLL ${width} ${JSON.stringify(after)}`);
  }
  await context.close();
});
