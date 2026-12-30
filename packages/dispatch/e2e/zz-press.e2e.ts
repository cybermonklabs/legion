/** @stack real reads the press areas of the issue page's views from records this file seeds through Dispatch */
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const OUT = join(process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? "/tmp", "scale");
const VIEWS = ["spec", "conversation", "decisions", "plan", "verification", "threads"] as const;

async function watch(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const seen = new Map<string, { at: number; frames: number; most: string }>();
    const state = { read: 0, scans: 0, seen };
    Reflect.set(window, "pressWatch", state);
    const name = (it: Element) =>
      `${it.tagName}${it.hasAttribute("data-design-focus") ? "*" : ""} ${(it.getAttribute("aria-label") ?? it.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 34)}`;
    const scan = () => {
      const all = [
        ...document.querySelectorAll("main button, main a[href], main label[for], main [role=button]"),
      ].flatMap((it) => {
        const at = it.getBoundingClientRect();
        if (at.width < 2 || at.height < 2 || getComputedStyle(it).display === "inline" || !it.checkVisibility()) return [];
        let [width, height] = [at.width, at.height];
        for (const side of ["::before", "::after"]) {
          const css = getComputedStyle(it, side);
          if (css.position !== "absolute" || css.content === "none") continue;
          width = Math.max(width, Number.parseFloat(css.width) || 0);
          height = Math.max(height, Number.parseFloat(css.height) || 0);
        }
        const [x, y] = [at.left + at.width / 2, at.top + at.height / 2];
        return [{ b: y + height / 2, it, l: x - width / 2, r: x + width / 2, t: y - height / 2 }];
      });
      state.scans += 1;
      state.read = Math.max(state.read, all.length);
      for (let i = 0; i < all.length; i += 1) {
        for (let j = i + 1; j < all.length; j += 1) {
          const [one, two] = [all[i], all[j]];
          if (one === undefined || two === undefined) continue;
          const across = Math.min(one.r, two.r) - Math.max(one.l, two.l);
          const down = Math.min(one.b, two.b) - Math.max(one.t, two.t);
          if (across <= 0.5 || down <= 0.5) continue;
          if (one.it.contains(two.it) || two.it.contains(one.it)) continue;
          const key = `${name(one.it)} | ${name(two.it)}`;
          const before = seen.get(key);
          if (before === undefined) seen.set(key, { at: Math.round(performance.now()), frames: 1, most: `${across.toFixed(1)}x${down.toFixed(1)}` });
          else before.frames += 1;
        }
      }
    };
    setInterval(() => { if (document.querySelector("main") !== null) scan(); }, 40);
  });
}

const taken = (page: Page) =>
  page.evaluate(() => {
    const state = Reflect.get(window, "pressWatch") as { read: number; scans: number; seen: Map<string, { at: number; frames: number; most: string }> };
    const met = [...state.seen].map(([pair, it]) => `${pair} | ${it.most} px | first ${it.at} ms, ${it.frames} reads`);
    const shared = [...document.querySelectorAll("main button[data-design-focus]")].filter((it) => it.checkVisibility());
    const wrong: string[] = [];
    let tried = 0;
    for (const it of shared) {
      it.scrollIntoView({ block: "center" });
      const at = it.getBoundingClientRect();
      const x = at.left + Math.min(at.width / 2, 20);
      const y = at.top + at.height / 2;
      const label = it.closest("label");
      for (const by of [-21, 0, 21]) {
        tried += 1;
        const hit = document.elementFromPoint(x, y + by);
        if (hit === null || !(it.contains(hit) || label?.contains(hit) === true))
          wrong.push(`${(it.textContent ?? "").slice(0, 30)} at ${by}: ${hit?.tagName} ${(hit?.textContent ?? "").slice(0, 30)}`);
      }
    }
    return { met, read: state.read, scans: state.scans, shared: shared.length, tried, wrong };
  });

test("issue presses: every view while its reads arrive one at a time", async ({ browser }) => {
  test.setTimeout(1_500_000);
  mkdirSync(OUT, { recursive: true });
  const seeded = await seedWholeIssue();
  const all: Record<string, unknown> = {};
  for (const width of [1280, 1440]) {
    const context = await asUser(browser, "alice", { hasTouch: true, viewport: { height: 900, width } });
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await watch(page);
    let turn = Promise.resolve();
    let reads = 0;
    await page.route(
      (url) => url.pathname.startsWith("/api/") && !/stream|events|whoami/.test(url.pathname),
      async (route) => {
        if (route.request().method() !== "GET") return route.continue();
        reads += 1;
        turn = turn.then(() => new Promise((done) => setTimeout(done, 130)));
        await turn;
        await route.continue().catch(() => undefined);
      }
    );
    for (const view of VIEWS) {
      const at = `${view} ${width}-touch`;
      try {
        reads = 0;
        await gotoIssue(page, presetPath(seeded.key, view));
        let still = -1;
        while (still !== reads) {
          still = reads;
          await turn;
          await page.waitForTimeout(900);
        }
        all[at] = { ...(await taken(page)), reads };
        await page.screenshot({ path: join(OUT, `presses-${view}-${width}.png`) });
        const foot = page.locator("button[data-decisions-heading]");
        if (view === "decisions" && (await foot.count()) > 0) {
          await foot.first().tap();
          await page.waitForTimeout(500);
          all[`${at} opened`] = await taken(page);
        }
      } catch (error) {
        all[at] = `UNKNOWN: ${String(error).slice(0, 300)}`;
      }
      writeFileSync(join(OUT, "presses.json"), JSON.stringify(all, null, 1));
    }
    await context.close();
  }
  for (const width of [1280, 820]) {
    const context = await asUser(browser, "alice", { viewport: { height: 900, width } });
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    const looks: Record<string, string> = {
      agents: "button[data-decisions-heading]",
      brief: "[data-brief-row]",
      chooser: '[data-testid="issue-presets"] button',
    };
    for (const [part, selector] of Object.entries(looks)) {
      for (const view of ["spec", "decisions"]) {
        await gotoIssue(page, presetPath(seeded.key, view));
        await page.waitForTimeout(1200);
        const one = page.locator(selector).first();
        if ((await one.count()) === 0) continue;
        await page.keyboard.press("Shift");
        for (const scheme of ["light", "dark"] as const) {
          await page.emulateMedia({ colorScheme: scheme });
          await one.focus();
          await page.waitForTimeout(250);
          all[`focus ${part} ${view} ${width} ${scheme}`] = await one.evaluate((it) => {
            const css = getComputedStyle(it);
            const root = getComputedStyle(document.documentElement);
            return `visible ${it.matches(":focus-visible")}; outline ${css.outlineStyle} ${css.outlineWidth} ${css.outlineColor} offset ${css.outlineOffset}; shadow ${css.boxShadow.slice(0, 200)}; focus ${root.getPropertyValue("--color-focus")}; ink ${root.getPropertyValue("--color-page-ink")}`;
          });
        }
        await page.emulateMedia({ colorScheme: "light" });
      }
    }
    writeFileSync(join(OUT, "presses.json"), JSON.stringify(all, null, 1));
    await context.close();
  }
  expect(Object.keys(all).length).toBeGreaterThan(12);
});
