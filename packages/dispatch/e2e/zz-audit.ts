import { appendFileSync, mkdirSync } from "node:fs";
import { basename, join } from "node:path";
import { test as base } from "@playwright/test";

const ROOT = process.env.AUDIT_OUT ?? process.env.TEST_UNDECLARED_OUTPUTS_DIR;
const seen = new Set<string>();
let patched = false;
let busy = false;

const NAMES =
  "^(Clear selection|Copy text|Apply to this document|Copy your text|Copied|Copy failed.*|Diff vs current|Show version|Name version|Naming…|Correct title|Delete|Not architectural…|Save reason|Reconsider|Discard|Retry|Restore draft|Stop trying|Stopping…|Check again|Unfollow|Unfollowing…|Unsubscribe|Show fewer|\\+\\d+.*|Activity|Open in panel|Stop|New document|Upload|Dismiss|Keep|Change|Request changes|Approve.*|Move to .*|Close .* pane|Open next agent to the side|Remove|Send change|Save|Cancel)$";

function namesOf(source: string): string[] {
  const wanted = new RegExp(source);
  const out = new Set<string>();
  for (const button of document.querySelectorAll("button")) {
    const name = (button.getAttribute("aria-label") ?? button.textContent ?? "").trim();
    const box = button.getBoundingClientRect();
    if (box.width > 0 && box.height > 0 && wanted.test(name)) out.add(name);
  }
  return [...out];
}

function read(source: string) {
  const wanted = new RegExp(source);
  const root = document.scrollingElement as HTMLElement;
  const clipOf = (from: Element) => {
    let right = Number.POSITIVE_INFINITY;
    let left = Number.NEGATIVE_INFINITY;
    for (let at: Element | null = from; at !== null && at !== root; at = at.parentElement) {
      const flow = getComputedStyle(at).overflowX;
      if (flow === "hidden" || flow === "clip") {
        const box = at.getBoundingClientRect();
        right = Math.min(right, box.right);
        left = Math.max(left, box.left);
      }
      if (flow === "auto" || flow === "scroll") break;
    }
    return { left, right };
  };
  const cut = new Set<string>();
  const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  const range = document.createRange();
  for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
    const words = (node.textContent ?? "").trim();
    const parent = node.parentElement;
    if (words === "" || parent === null) continue;
    if (parent.closest(".sr-only,script,style,[aria-hidden=true]") !== null) continue;
    range.selectNodeContents(node);
    const box = range.getBoundingClientRect();
    if (box.width <= 1 || box.height === 0) continue;
    const clip = clipOf(parent);
    if (box.right > clip.right + 1 || box.left < clip.left - 1) cut.add(words.slice(0, 80));
  }
  const buttons = [];
  for (const button of document.querySelectorAll("button")) {
    const name = (button.getAttribute("aria-label") ?? button.textContent ?? "").trim();
    const box = button.getBoundingClientRect();
    if (box.width === 0 || box.height === 0 || !wanted.test(name)) continue;
    const row = button.parentElement?.getBoundingClientRect();
    const text = button.textContent?.trim() ?? "";
    range.selectNodeContents(button);
    const words = range.getBoundingClientRect();
    buttons.push({
      name,
      w: Math.round(box.width),
      h: Math.round(box.height),
      x: Math.round(box.left),
      row: Math.round(row?.height ?? 0),
      font: getComputedStyle(button).fontSize,
      spills: text !== "" && (words.right > box.right + 1 || words.left < box.left - 1),
      out: box.right > innerWidth + 1 && getComputedStyle(root).overflowX !== "auto",
    });
  }
  const heads: Record<string, number> = {};
  for (const head of document.querySelectorAll("header,[role=toolbar],[data-testid$=header]")) {
    const key =
      head.getAttribute("data-testid") ?? head.getAttribute("aria-label") ?? head.tagName;
    const height = Math.round(head.getBoundingClientRect().height);
    if (height > 0 && heads[key] === undefined) heads[key] = height;
  }
  return {
    buttons,
    coarse: matchMedia("(any-pointer: coarse)").matches,
    cut: [...cut],
    heads,
    wider: root.scrollWidth - innerWidth,
  };
}

// biome-ignore lint/suspicious/noExplicitAny: scratch
async function audit(page: any): Promise<void> {
  if (ROOT === undefined || busy || page.isClosed()) return;
  busy = true;
  try {
    const info = base.info();
    const file = basename(info.file, ".e2e.ts");
    const fresh = ((await page.evaluate(namesOf, NAMES)) as string[])
      .map((name) => name.replace(/\d+/g, "N"))
      .filter((name) => !seen.has(`${file}|${name}`));
    if (fresh.length === 0) return;
    for (const name of fresh) seen.add(`${file}|${name}`);
    const before = page.viewportSize();
    const height = before?.height ?? 900;
    const out = join(ROOT, "audit");
    mkdirSync(out, { recursive: true });
    const cdp = await page.context().newCDPSession(page);
    const state = `${file}~${fresh[0]}`.replace(/[^A-Za-z0-9~+-]+/g, "_").slice(0, 90);
    for (const [width, font] of [
      [390, 16],
      [800, 16],
      [1280, 16],
      [280, 32],
    ] as const) {
      await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: font } });
      await page.setViewportSize({ height: width < 768 ? 844 : 900, width });
      await page.waitForTimeout(250);
      const facts = await page.evaluate(read, NAMES);
      appendFileSync(
        join(out, "read.jsonl"),
        `${JSON.stringify({ file, font, fresh, state, title: info.title, width, ...facts })}\n`
      );
      await page.evaluate(
        ([source, first]: string[]) => {
          const wanted = new RegExp(source);
          for (const button of document.querySelectorAll("button")) {
            const name = (button.getAttribute("aria-label") ?? button.textContent ?? "").trim();
            if (!wanted.test(name) || name.replace(/\d+/g, "N") !== first) continue;
            if (button.getBoundingClientRect().width === 0) continue;
            button.scrollIntoView({ block: "center" });
            return;
          }
        },
        [NAMES, fresh[0]]
      );
      await page.screenshot({
        path: join(out, `${state}~${width}.jpg`),
        quality: 60,
        type: "jpeg",
      });
    }
    await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: 16 } });
    await page.setViewportSize(before ?? { height, width: 1280 });
    await page.waitForTimeout(100);
    await cdp.detach();
  } catch (error) {
    appendFileSync(join(ROOT, "audit-errors.txt"), `${String(error).slice(0, 300)}\n`);
  } finally {
    busy = false;
  }
}

// biome-ignore lint/suspicious/noExplicitAny: scratch
export function arm(context: any): void {
  if (ROOT === undefined || context.browser()?.browserType().name() !== "chromium") return;
  // biome-ignore lint/suspicious/noExplicitAny: scratch
  context.on("page", (page: any) => {
    if (patched) return;
    patched = true;
    const proto = Object.getPrototypeOf(page.locator("html"));
    for (const act of ["click", "press", "focus", "hover"]) {
      const own = proto[act];
      proto[act] = async function acted(...args: unknown[]) {
        await audit(this.page());
        return own.apply(this, args);
      };
    }
    const expects = proto._expect;
    if (typeof expects === "function") {
      proto._expect = async function expected(...args: unknown[]) {
        const answer = await expects.apply(this, args);
        await audit(this.page());
        return answer;
      };
    }
  });
}
