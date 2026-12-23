import { expect, type Page } from "@playwright/test";
import { type AuditOptions, expectDesignAudits } from "./design-audits";
import { type NavWidth, navWidths } from "./nav-column";
import { stubbed } from "./stub/stub-test";

export type DesignRoute = {
  name: string;
  path: string;
  focusRoots: readonly string[];
  audits?: AuditOptions;
  seed?: () => Promise<{ path?: string }>;
  prepare?: (page: Page, width: NavWidth) => Promise<void>;
};

const editors = 'textarea, [contenteditable="true"]';

async function editingText(page: Page) {
  return page.locator(editors).evaluateAll((nodes) => nodes.flatMap((node, index) => {
    if (node instanceof HTMLTextAreaElement) return [{ index, text: node.value }];
    if (node.parentElement?.isContentEditable) return [];
    return [{ index, text: node.innerHTML }];
  }));
}

export async function sweepPageFocus(page: Page, route: Pick<DesignRoute, "name" | "focusRoots">) {
  await page.emulateMedia({ forcedColors: "active" });
  expect(await page.evaluate(() => matchMedia("(forced-colors: active)").matches),
    `${route.name}: UNKNOWN, forced colours did not activate`).toBe(true);
  const before = await editingText(page);
  const selected = route.focusRoots.join(", ");
  const memory = await page.evaluateHandle(() => {
    const focused = document.activeElement;
    const start = focused?.closest<HTMLElement>('[role="dialog"][aria-modal="true"]') ?? document.body;
    const addedTabIndex = !start.hasAttribute("tabindex");
    if (addedTabIndex) start.tabIndex = -1;
    start.focus({ preventScroll: true });
    return {
      start,
      addedTabIndex,
      previous: document.activeElement,
      visited: [] as Element[],
      checked: [] as { options: Element[]; name: string }[],
    };
  });
  const stops: { name: string; editor: boolean; escaped: boolean }[] = [];
  const problems: string[] = [];
  let checked = 0;
  let complete = false;
  try {
    for (let step = 0; step < 400; step++) {
      const editable = await page.evaluate(() => {
        const active = document.activeElement;
        return active instanceof HTMLTextAreaElement || (active instanceof HTMLElement && active.isContentEditable);
      });
      if (editable) await page.keyboard.press("Control+m");
      await page.keyboard.press("Tab");
      const reading = await page.evaluate(({ mem, roots }) => {
        const current = document.activeElement;
        const outlined = (node: Element) => {
          const style = getComputedStyle(node);
          return style.outlineStyle !== "none" && Number.parseFloat(style.outlineWidth) >= 2;
        };
        const stuckOutlines = [];
        mem.checked = mem.checked.filter(({ options, name }) => {
          const outside = options.filter((node) => !node.contains(current));
          if (outside.some((node) => !outlined(node))) return false;
          if (outside.length === options.length) {
            stuckOutlines.push(`${name}: outline remains after focus left`);
            return false;
          }
          return true;
        });
        if (current === null || current === document.body) return { kind: "end", stuckOutlines } as const;
        const selector = current.id ? `#${CSS.escape(current.id)}` : current.tagName.toLowerCase();
        const role = current.getAttribute("role") ?? current.tagName.toLowerCase();
        const labelledBy = current.getAttribute("aria-labelledby")?.split(/\s+/)
          .map((id) => document.getElementById(id)?.textContent?.trim() ?? "").join(" ");
        const label = current.getAttribute("aria-label") || labelledBy || current.textContent?.trim() ||
          current.getAttribute("name") || "";
        const name = `${role} ${label} (${selector})`;
        if (current === mem.previous) return { kind: "held", name, stuckOutlines } as const;
        if (current === mem.visited[0]) return { kind: "end", stuckOutlines } as const;
        if (mem.visited.includes(current)) return { kind: "cycle", name, stuckOutlines } as const;
        mem.previous = current;
        mem.visited.push(current);
        const inRoot = roots !== "" && current.closest(roots) !== null;
        const options: Element[] = [];
        if (inRoot) {
          let node: Element | null = current;
          for (let depth = 0; node !== null && depth <= 3; depth++, node = node.parentElement) {
            if (outlined(node)) options.push(node);
          }
          if (options.length > 0) mem.checked.push({ options, name });
        }
        return { kind: "stop", name, inRoot, outline: options.length > 0, stuckOutlines } as const;
      }, { mem: memory, roots: selected });
      problems.push(...reading.stuckOutlines);
      const last = stops.at(-1);
      if (editable && last !== undefined) {
        last.editor = true;
        last.escaped = reading.kind === "stop" || reading.kind === "end";
      }
      if (reading.kind === "end") { complete = true; break; }
      if (reading.kind === "held" || reading.kind === "cycle") {
        const accessible = await page.locator(":focus").ariaSnapshot();
        problems.push(`${reading.name} ${accessible}: ${reading.kind === "held" ? "kept Tab focus" : "Tab cycle"}`);
        break;
      }
      const isEditor = await page.evaluate(() => {
        const focused = document.activeElement;
        return focused instanceof HTMLTextAreaElement || (focused instanceof HTMLElement && focused.isContentEditable);
      });
      const name = isEditor ? await page.locator(":focus").ariaSnapshot() : reading.name;
      stops.push({ name, editor: isEditor, escaped: false });
      if (reading.inRoot) {
        checked++;
        if (!reading.outline) {
          const accessible = await page.locator(":focus").ariaSnapshot();
          problems.push(`${reading.name} ${accessible}: no 2 px focus outline in forced colours`);
        }
      }
    }
  } finally {
    await memory.evaluate(({ start, addedTabIndex }) => {
      if (addedTabIndex) start.removeAttribute("tabindex");
    });
    await memory.dispose();
  }
  if (!complete && problems.length === 0) problems.push("Tab walk reached 400 steps");
  const after = await editingText(page);
  for (const [index, control] of before.entries()) {
    if (JSON.stringify(control) !== JSON.stringify(after[index])) {
      problems.push(`editing surface ${control.index} changed text (${control.text} → ${after[index]?.text ?? "missing"})`);
    }
  }
  if (after.length > before.length) problems.push("editing surfaces appeared during the Tab walk");
  expect(problems, `${route.name}: ${page.viewportSize()?.width} px forced-colours sweep`).toEqual([]);
  return { checked, complete, stops };
}

export function designPageRows(routes: readonly DesignRoute[]): void {
  if (routes.length === 0 || new Set(routes.map(({ name }) => name)).size !== routes.length) {
    throw new Error("Design audit routes are empty or have duplicate names");
  }
  for (const route of routes) {
    const test = stubbed(async () => ({ path: route.path, ...await route.seed?.() }));
    test(`${route.name} keeps the sheet's sizes and type at 1440, 1024 and 390`, async ({ page, scene }) => {
      const touch = await page.context().newCDPSession(page);
      for (const width of navWidths) {
        await page.setViewportSize({ width, height: 900 });
        await touch.send("Emulation.setTouchEmulationEnabled", { enabled: width === 390 });
        await page.goto(scene.path);
        await route.prepare?.(page, width);
        await expectDesignAudits(page, route.focusRoots.join(", "), route.name, route.audits);
      }
    });
    test(`${route.name} shows keyboard focus under forced colours at 1440 and 390`, async ({ page, scene }) => {
      let checked = 0;
      for (const width of [1440, 390] as const) {
        await page.setViewportSize({ width, height: 900 });
        await page.goto(scene.path);
        await route.prepare?.(page, width);
        checked += (await sweepPageFocus(page, route)).checked;
      }
      expect(checked, `${route.name}: UNKNOWN, Tab reached no stop in ${route.focusRoots.join(", ")}`).toBeGreaterThan(0);
    });
  }
}
