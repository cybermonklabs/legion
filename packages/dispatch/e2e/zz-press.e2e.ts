/** @stack real reads the line heights of the issue page's views from records this file seeds through Dispatch */
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { setDefaultFont } from "./default-font";
import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { test } from "./test";
import { asUser } from "./users";

const OUT = join(process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? "/tmp", "scale");
const PARTS: Record<string, string> = {
  agents: "button[data-decisions-heading]",
  brief: "[data-brief-row]",
  briefBox: "span:has(> [data-brief-row])",
  briefWords: "[data-brief-row] [id$='-label']",
  checks: "[data-spec-checks]",
  conversation: "a[data-entry-link]",
  informs: "[data-decision-informs]",
  informsLink: "[data-decision-informs] a",
  legend: "[data-spec-legend]",
  parent: "[data-node-parent-line]",
  row: "[data-node-row]",
  statement: "[data-spec-statement]",
  trail: "[data-node-trail]",
  trailLink: "[data-node-trail] a",
  whole: "[data-spec-whole]",
  words: "[data-node-words]",
};

test("issue presses: every view while its reads arrive one at a time", async ({ browser }) => {
  test.setTimeout(900_000);
  mkdirSync(OUT, { recursive: true });
  const seeded = await seedWholeIssue();
  const all: Record<string, unknown> = {};
  for (const [name, width, hasTouch, font] of [
    ["1440-mouse", 1440, false, 16],
    ["1280-touch", 1280, true, 16],
    ["1279-touch", 1279, true, 16],
    ["820-touch", 820, true, 16],
    ["390-touch", 390, true, 16],
    ["280-touch-32px", 280, true, 32],
  ] as const) {
    const context = await asUser(browser, "alice", { hasTouch, viewport: { height: 900, width } });
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    if (font === 32) await setDefaultFont(page, 32);
    for (const view of ["spec", "decisions", "conversation", "verification"] as const) {
      const at = `${view} ${name}`;
      try {
        await gotoIssue(page, presetPath(seeded.key, view));
        await page.waitForTimeout(2500);
        all[at] = await page.evaluate((parts) => {
          const main = document.querySelector("main") ?? document.body;
          const read: Record<string, unknown> = { page: document.documentElement.scrollWidth };
          for (const [part, selector] of Object.entries(parts)) {
            const found = [...main.querySelectorAll(selector)].filter((it) => it.checkVisibility());
            read[part] = found.map((it) => {
              const box = it.getBoundingClientRect();
              const css = getComputedStyle(it);
              return [
                (it.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 24),
                Number(box.left.toFixed(1)),
                Number((box.top + window.scrollY).toFixed(1)),
                Number(box.width.toFixed(1)),
                Number(box.height.toFixed(1)),
                css.fontSize,
                css.lineHeight,
              ];
            });
          }
          const links = [...main.querySelectorAll("[data-node-row] a[href], [data-spec-cell] a[href]")].filter((it) => it.checkVisibility());
          const met: string[] = [];
          for (let i = 0; i < links.length; i += 1)
            for (let j = i + 1; j < links.length; j += 1) {
              const [one, two] = [links[i], links[j]];
              if (one === undefined || two === undefined) continue;
              const [a, b] = [one.getBoundingClientRect(), two.getBoundingClientRect()];
              const across = Math.min(a.right, b.right) - Math.max(a.left, b.left);
              const down = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
              if (across > 0.5 && down > 0.5) met.push(`${one.textContent?.slice(0, 24)} | ${two.textContent?.slice(0, 24)} | ${across.toFixed(1)}x${down.toFixed(1)}`);
            }
          read.links = links.length;
          read.met = met;
          return read;
        }, PARTS);
        await page.screenshot({ fullPage: true, path: join(OUT, `lines-${view}-${name}.png`) });
      } catch (error) {
        all[at] = `UNKNOWN: ${String(error).slice(0, 300)}`;
      }
      writeFileSync(join(OUT, "lines.json"), JSON.stringify(all, null, 1));
    }
    await context.close();
  }
});

