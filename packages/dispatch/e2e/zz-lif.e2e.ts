/** @stack real reads the issue page's drawn sizes from records this file seeds through Dispatch */
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { setDefaultFont } from "./default-font";
import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue, openDetails, outlineControl } from "./issue-page";
import { nodeRow, seedRows } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const OUT = join(process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? "/tmp", "scale");
const VIEWS = ["spec", "conversation", "decisions", "plan", "verification", "threads"] as const;

const read = (page: Page) =>
  page.evaluate(() => {
    const words = (it: Element) =>
      `${it.tagName} ${(it.getAttribute("aria-label") ?? it.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40)}`;
    const seen = (it: Element) => it.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true });
    const scope = [...document.querySelectorAll("main, [role=dialog]")].filter(seen);
    const all = (selector: string) =>
      [...new Set(scope.flatMap((one) => [...one.querySelectorAll(selector)]))].filter(seen);
    const presses = all("button, a[href], label[for], [role=button]").flatMap((it) => {
      const at = it.getBoundingClientRect();
      if (at.width < 2 || at.height < 2) return [];
      let [width, height] = [at.width, at.height];
      for (const side of ["::before", "::after"]) {
        const css = getComputedStyle(it, side);
        if (css.position !== "absolute" || css.content === "none") continue;
        width = Math.max(width, Number.parseFloat(css.width) || 0);
        height = Math.max(height, Number.parseFloat(css.height) || 0);
      }
      const [x, y] = [at.left + at.width / 2, at.top + at.height / 2];
      return [
        {
          b: y + height / 2,
          inline: getComputedStyle(it).display === "inline",
          it,
          l: x - width / 2,
          r: x + width / 2,
          t: y - height / 2,
        },
      ];
    });
    const met: string[] = [];
    const blocks = presses.filter((one) => !one.inline);
    for (let i = 0; i < blocks.length; i += 1)
      for (let j = i + 1; j < blocks.length; j += 1) {
        const [one, two] = [blocks[i], blocks[j]];
        if (one === undefined || two === undefined) continue;
        const across = Math.min(one.r, two.r) - Math.max(one.l, two.l);
        const down = Math.min(one.b, two.b) - Math.max(one.t, two.t);
        if (across <= 0.5 || down <= 0.5) continue;
        if (one.it.contains(two.it) || two.it.contains(one.it)) continue;
        met.push(`${words(one.it)} | ${words(two.it)} | ${across.toFixed(1)}x${down.toFixed(1)}`);
      }
    const small = blocks
      .filter((one) => one.b - one.t < 43.5 || one.r - one.l < 43.5)
      .map((one) => `${words(one.it)} ${(one.r - one.l).toFixed(0)}x${(one.b - one.t).toFixed(0)}`);
    const types: Record<string, number> = {};
    const lines: { b: number; it: Element; l: number; r: number; t: number; text: string }[] = [];
    const out: string[] = [];
    for (const root of scope) {
      const walk = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      while (walk.nextNode()) {
        const text = walk.currentNode;
        const holder = text.parentElement;
        if (holder === null || (text.textContent ?? "").trim() === "" || !seen(holder)) continue;
        if (holder.closest("svg, select, .sr-only, textarea") !== null) continue;
        const css = getComputedStyle(holder);
        const range = document.createRange();
        range.selectNodeContents(text);
        const rects = [...range.getClientRects()].filter((at) => at.width > 1 && at.height > 1);
        if (rects.length === 0) continue;
        const key = `${css.fontSize}/${css.lineHeight}/${css.fontWeight}`;
        types[key] = (types[key] ?? 0) + rects.length;
        for (const at of rects) {
          lines.push({ b: at.bottom, it: holder, l: at.left, r: at.right, t: at.top, text: (text.textContent ?? "").trim().slice(0, 40) });
          if (at.right > innerWidth + 1) out.push(`${(text.textContent ?? "").trim().slice(0, 40)} to ${at.right.toFixed(0)}`);
        }
      }
    }
    const onto: string[] = [];
    for (let i = 0; i < lines.length; i += 1)
      for (let j = i + 1; j < Math.min(lines.length, i + 60); j += 1) {
        const [one, two] = [lines[i], lines[j]];
        if (one === undefined || two === undefined) continue;
        const across = Math.min(one.r, two.r) - Math.max(one.l, two.l);
        const down = Math.min(one.b, two.b) - Math.max(one.t, two.t);
        if (across > 1 && down > 3) onto.push(`${one.text} | ${two.text} | ${across.toFixed(1)}x${down.toFixed(1)}`);
      }
    const cut = all("*")
      .filter((it) => {
        const css = getComputedStyle(it);
        return (
          /hidden|clip/.test(css.overflowX) &&
          css.textOverflow !== "ellipsis" &&
          it.scrollWidth > it.clientWidth + 1 &&
          (it.textContent ?? "").trim() !== "" &&
          it.clientWidth > 2
        );
      })
      .map((it) => `${words(it)} ${it.scrollWidth}>${it.clientWidth}`);
    const rows = Object.fromEntries(
      all("[data-node-row]").map((it) => [
        it.getAttribute("data-node-id") ?? "",
        Math.round(it.getBoundingClientRect().height * 10) / 10,
      ])
    );
    const boxes: Record<string, string[]> = {};
    for (const [name, selector] of Object.entries({
      bar: "[data-issue-preset], [data-testid=issue-presets]",
      contents: "[data-contents-entry]",
      margin: "[data-node-margin]",
      more: "[data-node-more]",
      option: "[data-pick-option]",
      title: "[data-issue-title], h1",
    }))
      boxes[name] = all(selector).slice(0, 30).map((it) => {
        const at = it.getBoundingClientRect();
        return `${at.width.toFixed(1)}x${at.height.toFixed(1)}`;
      });
    const root = document.scrollingElement ?? document.documentElement;
    return {
      boxes,
      cut,
      height: root.scrollHeight,
      met,
      onto,
      out,
      over: root.scrollWidth - innerWidth,
      presses: presses.length,
      rows,
      small,
      types,
    };
  });

const CONFIGS = [
  { font: 16, hasTouch: false, width: 1280 },
  { font: 16, hasTouch: true, width: 1280 },
  { font: 16, hasTouch: false, width: 768 },
  { font: 16, hasTouch: true, width: 768 },
  { font: 16, hasTouch: true, width: 390 },
  { font: 16, hasTouch: true, width: 280 },
  { font: 32, hasTouch: true, width: 280 },
];

test("issue sizes: every view at every width", async ({ browser }) => {
  test.setTimeout(1_700_000);
  mkdirSync(OUT, { recursive: true });
  const whole = await seedWholeIssue();
  const rows = await seedRows();
  const all: Record<string, unknown> = {};
  const save = () => writeFileSync(join(OUT, "sizes.json"), JSON.stringify(all, null, 1));
  for (const { font, hasTouch, width } of CONFIGS) {
    const context = await asUser(browser, "alice", { hasTouch, viewport: { height: 900, width } });
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    const name = `${width}${hasTouch ? "t" : "m"}${font === 16 ? "" : `-${font}`}`;
    const step = async (at: string, run: () => Promise<void>, dark = false) => {
      try {
        await run();
        await page.waitForTimeout(600);
        all[at] = await read(page);
        await page.screenshot({ fullPage: true, path: join(OUT, `${at.replace(/ /g, "-")}.png`) });
        if (dark) {
          await page.emulateMedia({ colorScheme: "dark" });
          await page.waitForTimeout(200);
          await page.screenshot({ fullPage: true, path: join(OUT, `${at.replace(/ /g, "-")}-dark.png`) });
          await page.emulateMedia({ colorScheme: "light" });
        }
      } catch (error) {
        all[at] = `UNKNOWN: ${String(error).slice(0, 300)}`;
      }
      save();
    };
    const go = async (key: string, view: (typeof VIEWS)[number]) => {
      await gotoIssue(page, presetPath(key, view));
      if (font !== 16) await setDefaultFont(page, font);
      await page.waitForLoadState("networkidle").catch(() => undefined);
      await page.waitForTimeout(700);
    };
    const dark = font === 16 && (width === 1280 || width === 390);
    for (const view of VIEWS) await step(`${name} whole ${view}`, () => go(whole.key, view), dark);
    await step(`${name} rows conversation`, () => go(rows.key, "conversation"), dark);
    for (const [what, id] of Object.entries({
      answered: rows.answered,
      answeredlong: rows.answeredLong,
      long: rows.longMessage,
      open: rows.openQuestion,
      waitinglong: rows.waitingLong,
    }))
      await step(`${name} focus ${what}`, async () => {
        const row = nodeRow(page, id).first();
        await row.focus({ timeout: 8000 });
        await row.scrollIntoViewIfNeeded();
        if (what === "open") {
          const option = row.locator("[data-pick-option]").first();
          if ((await option.count()) > 0) await option.click({ timeout: 4000 });
        }
      }, dark && what === "open");
    await step(`${name} details`, async () => {
      await nodeRow(page, rows.openQuestion).first().focus({ timeout: 8000 });
      await openDetails(page).catch(() => undefined);
      for (const row of ["collaborators", "subscribers"]) {
        const opener = page.locator(`[data-details-row="${row}"] button[aria-expanded="false"]`).first();
        if ((await opener.count()) > 0) await opener.click({ timeout: 4000 }).catch(() => undefined);
      }
    }, dark);
    await step(`${name} contents`, async () => {
      await go(whole.key, "spec");
      const control = outlineControl(page);
      if ((await control.count()) > 0 && (await control.first().isVisible()))
        await control.first().click({ timeout: 4000 });
    });
    await context.close();
  }
  expect(Object.keys(all).length).toBeGreaterThan(60);
});
