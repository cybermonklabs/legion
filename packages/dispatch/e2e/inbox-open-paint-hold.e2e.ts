import { writeFileSync } from "node:fs";

import { type Page, test } from "@playwright/test";

/**
 * Diagnostic fixture: does Chromium hand the page a text block's Element Timing entry promptly
 * when nothing draws after the frame that painted it, and does each step of the Inbox open's
 * renewal (`renewInboxOpenContent`, `lib/inbox-open-paint.tsx`) produce an entry?
 *
 * Each iteration makes one change in one task, leaves the page idle for `IDLE_MS` (no animation
 * frame request, no DOM change, no driver call that draws), reads the entries the page received,
 * then changes one element outside the timed content so that the page draws one more frame, and
 * reads them again. An entry that arrives only after that frame was held with its frame's
 * presentation; one that never arrives was never made.
 */

const ITERATIONS = Number(process.env.PAINT_HOLD_ITERATIONS ?? "60");
const IDLE_MS = 1_600;
const AFTER_FRAME_MS = 400;

const KINDS = [
  // A new block carrying its identifier from the start.
  "new",
  // An untimed block renewed in the task that inserted it, as `renew` does it: a shallow clone
  // carrying the identifier takes the block's children and its place.
  "renew-same-task",
  // Two untimed bodies renewed in a microtask after the task that inserted them, as the open's
  // batch does after React's commit.
  "renew-microtask",
  // An untimed block renewed after it has painted once.
  "renew-after-paint",
  // A timed block replaced by its renewal after its frame painted, before that frame presents.
  "replace-before-presentation",
  // A timed block whose entry arrived, then its text changed in place.
  "text-change-after-report",
] as const;
type Kind = (typeof KINDS)[number];

const PAGE = `<!doctype html><html><head><style>
body { font: 14px/20px sans-serif; margin: 0; }
#root { padding: 16px; }
#outside { position: fixed; right: 0; bottom: 0; width: 4px; height: 4px; background: #fff; }
</style></head><body><main id="root"></main><div id="outside"></div><script>
window.__entries = [];
new PerformanceObserver((list) => {
  const at = performance.now();
  for (const entry of list.getEntries()) {
    window.__entries.push({
      at,
      connected: entry.element === null ? null : entry.element.isConnected,
      id: entry.identifier,
      paintTime: entry.paintTime ?? null,
      presentationTime: entry.presentationTime ?? null,
      renderTime: entry.renderTime,
    });
  }
}).observe({ buffered: true, type: "element" });
</script></body></html>`;

interface Seen {
  readonly at: number;
  readonly connected: boolean | null;
  readonly id: string;
  readonly paintTime: number | null;
  readonly presentationTime: number | null;
  readonly renderTime: number;
}

/** Runs one change of `kind` in the page and returns when it was made and the identifiers it
 *  timed, in the order they were applied. Async kinds settle before their change is made. */
async function change(page: Page, kind: Kind, index: number) {
  return page.evaluate(
    async ({ kind, index }) => {
      const root = document.getElementById("root") as HTMLElement;
      const words = (n: number) => `Reply ${n}: ${"words of the reply ".repeat(30)}`;
      const block = (identifier?: string) => {
        const p = document.createElement("p");
        if (identifier !== undefined) p.setAttribute("elementtiming", identifier);
        p.textContent = words(index);
        return p;
      };
      const renew = (target: HTMLElement, identifier: string) => {
        const fresh = target.cloneNode(false) as HTMLElement;
        fresh.setAttribute("elementtiming", identifier);
        fresh.append(...target.childNodes);
        target.replaceWith(fresh);
        return fresh;
      };
      const frame = () => new Promise((resolve) => requestAnimationFrame(resolve));
      const entries = () => (window as unknown as { __entries: { id: string }[] }).__entries;
      const id = (suffix: string) => `${kind}-${index}${suffix}`;
      root.replaceChildren();
      await frame();
      await frame();
      await new Promise((resolve) => setTimeout(resolve, 100));
      if (kind === "new") {
        const start = performance.now();
        root.replaceChildren(block(id("")));
        return { ids: [id("")], start };
      }
      if (kind === "renew-same-task") {
        const start = performance.now();
        const p = block();
        root.replaceChildren(p);
        renew(p, id(""));
        return { ids: [id("")], start };
      }
      if (kind === "renew-microtask") {
        const start = performance.now();
        const pane = document.createElement("section");
        const bodies = [0, 1].map(() => {
          const body = document.createElement("div");
          body.append(block());
          pane.append(body);
          return body;
        });
        root.replaceChildren(pane);
        queueMicrotask(() => {
          bodies.forEach((body, n) => renew(body.firstElementChild as HTMLElement, id(`-${n}`)));
        });
        return { ids: [id("-0"), id("-1")], start };
      }
      if (kind === "renew-after-paint") {
        const p = block();
        root.replaceChildren(p);
        await frame();
        await frame();
        await new Promise((resolve) => setTimeout(resolve, 100));
        const start = performance.now();
        renew(p, id(""));
        return { ids: [id("")], start };
      }
      if (kind === "replace-before-presentation") {
        const start = performance.now();
        const p = block(id("-first"));
        root.replaceChildren(p);
        // A task posted from the frame's callbacks runs after that frame's paint and, at the
        // page's frame rate, before its presentation is reported.
        requestAnimationFrame(() => setTimeout(() => renew(p, id("-second")), 0));
        return { ids: [id("-first"), id("-second")], start };
      }
      const p = block(id(""));
      root.replaceChildren(p);
      const deadline = performance.now() + 1_000;
      while (!entries().some((entry) => entry.id === id("")) && performance.now() < deadline) {
        await new Promise((resolve) => setTimeout(resolve, 20));
      }
      const start = performance.now();
      p.textContent = `${words(index)} changed`;
      return { ids: [id("")], start };
    },
    { index, kind }
  );
}

async function seen(page: Page): Promise<Seen[]> {
  return page.evaluate(() => (window as unknown as { __entries: Seen[] }).__entries);
}

test("an idle page's Element Timing entries for each renewal step", async ({ page }, testInfo) => {
  test.setTimeout(ITERATIONS * KINDS.length * (IDLE_MS + AFTER_FRAME_MS + 1_500) + 60_000);
  await page.setContent(PAGE);
  const records: Record<string, unknown>[] = [];
  for (let index = 0; index < ITERATIONS; index++) {
    for (const kind of KINDS) {
      const { ids, start } = await change(page, kind, index);
      await page.waitForTimeout(IDLE_MS);
      const forcedAt = await page.evaluate((index) => {
        const outside = document.getElementById("outside") as HTMLElement;
        outside.style.background = index % 2 === 0 ? "#000" : "#fff";
        return performance.now();
      }, index);
      await page.waitForTimeout(AFTER_FRAME_MS);
      const entries = await seen(page);
      for (const id of ids) {
        const own = entries.filter((entry) => entry.id === id);
        const relative = (value: number | null) => (value === null ? null : value - start);
        records.push({
          entries: own.map((entry) => ({
            arrived: entry.at - start,
            connected: entry.connected,
            paintTime: relative(entry.paintTime),
            presentationTime: relative(entry.presentationTime),
            renderTime: relative(entry.renderTime),
          })),
          forced: forcedAt - start,
          id,
          index,
          kind,
          // For a text change, the entry of the first paint arrived before `start`.
          outcome:
            own.length === 0
              ? "none"
              : own.some((entry) => entry.at >= start && entry.at < forcedAt)
                ? "before the forced frame"
                : own.some((entry) => entry.at >= forcedAt)
                  ? "only after the forced frame"
                  : "only before the change",
        });
      }
    }
  }
  const summary: Record<string, Record<string, number>> = {};
  for (const record of records) {
    const key = `${record.kind} ${String(record.id).replace(/^.*?-\d+/, "") || "(one)"}`;
    summary[key] ??= {};
    const outcome = String(record.outcome);
    summary[key][outcome] = (summary[key][outcome] ?? 0) + 1;
  }
  const path = testInfo.outputPath("paint-hold.json");
  writeFileSync(path, JSON.stringify({ iterations: ITERATIONS, records, summary }, null, 1));
  await testInfo.attach("paint-hold", { contentType: "application/json", path });
  console.log(`paint-hold summary: ${JSON.stringify(summary)}`);
});
