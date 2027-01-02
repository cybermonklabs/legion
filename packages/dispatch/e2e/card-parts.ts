import { expect, type Page } from "./test";

export const CARD_PARTS = {
  button: "[data-held-foot-box] button",
  card: ":is(article[data-ask-card], [data-ask-record], article[data-inbox-thread-card])",
  foot: "[data-held-foot-box]",
  head: "[data-pane-head-line], [data-ask-card-head]",
  kind: "[data-ask-kind]",
  line: "[data-held-foot] :is([data-foot-line], [data-foot-line-room])",
  options: "[data-ask-card] fieldset",
  question: "[data-ask-question]",
  reply: "[data-held-foot-box] textarea",
  state: "[data-inbox-approval-state], [data-ask-state]",
} as const;

export type Drawn = Record<
  string,
  { readonly at: number[]; readonly boxes: { x: number; y: number }[] }
>;

const QUIET_MS = 1000;
type QuietWaiters = Map<number, (elapsed: number) => void>;
const quietWaiters = new WeakMap<Page, QuietWaiters>();
let nextQuietRequest = 0;

export async function watchParts(
  page: Page,
  parts: Readonly<Record<string, string>>
): Promise<void> {
  if (!quietWaiters.has(page)) {
    const waiters: QuietWaiters = new Map();
    await page.exposeFunction("reportCardPartsQuiet", (request: number, elapsed: number) => {
      waiters.get(request)?.(elapsed);
    });
    quietWaiters.set(page, waiters);
  }
  const observe = ({ selectors, quietMs }: { selectors: typeof parts; quietMs: number }) => {
    const drawn: Record<string, { at: number[]; boxes: { x: number; y: number }[] }> = {};
    let changed = 0;
    Reflect.set(window, "cardParts", () => ({ changed, drawn, now: performance.now() }));
    const awaitingQuiet = new Set<number>();
    Reflect.set(window, "requestCardPartsQuiet", (request: number) => {
      const elapsed = performance.now() - changed;
      if (elapsed <= quietMs) awaitingQuiet.add(request);
      return elapsed;
    });
    const read = () => {
      const root =
        document.querySelector('[data-testid="inbox-reading-view"]') ??
        document.querySelector('[data-testid="inbox-pane"]');
      if (root !== null) {
        for (const [part, css] of Object.entries(selectors)) {
          const seen = new Map<string, number>();
          for (const node of root.querySelectorAll<HTMLElement>(css)) {
            const box = node.getBoundingClientRect();
            if (box.height === 0 || !node.checkVisibility()) continue;
            const name =
              part === "button"
                ? `button ${(node.getAttribute("aria-label") ?? node.textContent ?? "").trim()}`
                : part;
            const count = (seen.get(name) ?? 0) + 1;
            seen.set(name, count);
            const key = count === 1 ? name : `${name} ${count}`;
            const place = { x: Math.round(box.left), y: Math.round(box.top) };
            const entry = drawn[key];
            const last = entry?.boxes.at(-1);
            if (entry === undefined) {
              drawn[key] = { at: [performance.now()], boxes: [place] };
              changed = performance.now();
            } else if (last === undefined || last.x !== place.x || last.y !== place.y) {
              entry.boxes.push(place);
              entry.at.push(performance.now());
              changed = performance.now();
            }
          }
        }
      }
      if (awaitingQuiet.size > 0) {
        const elapsed = performance.now() - changed;
        if (elapsed > quietMs) {
          const report = Reflect.get(window, "reportCardPartsQuiet") as (
            request: number,
            age: number
          ) => Promise<void>;
          for (const request of awaitingQuiet) void report(request, elapsed).catch(() => {});
          awaitingQuiet.clear();
        }
      }
      requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
  };
  await page.addInitScript(observe, { selectors: parts, quietMs: QUIET_MS });
}

export function drawnParts(page: Page): Promise<Drawn> {
  return page.evaluate(() => {
    const read = Reflect.get(window, "cardParts") as () => { drawn: Drawn };
    return read().drawn;
  });
}

export async function settledParts(page: Page, what: string): Promise<Drawn> {
  await page.waitForLoadState("networkidle");
  const waiters = quietWaiters.get(page);
  if (!waiters) throw new Error("Start the card parts recorder before waiting for it to settle.");
  const request = nextQuietRequest++;
  const settled = new Promise<number>((resolve) => waiters.set(request, resolve));
  let sampled = false;
  try {
    await expect
      .poll(
        () => {
          if (sampled) return settled;
          sampled = true;
          return page.evaluate((id) => {
            const sample = Reflect.get(window, "requestCardPartsQuiet") as (
              request: number
            ) => number;
            return sample(id);
          }, request);
        },
        { message: `${what}: a second with nothing redrawn`, timeout: 20_000 }
      )
      .toBeGreaterThan(QUIET_MS);
  } finally {
    waiters.delete(request);
  }
  return drawnParts(page);
}

export function expectOnePlaceEach(drawn: Drawn, at: string): Record<string, number> {
  const moves: Record<string, number> = {};
  for (const [part, { boxes }] of Object.entries(drawn)) {
    const settled = boxes.at(-1);
    if (settled === undefined) continue;
    const moved = Math.max(
      ...boxes.map((box) => Math.max(Math.abs(box.x - settled.x), Math.abs(box.y - settled.y)))
    );
    moves[part] = moved;
    expect
      .soft(boxes, `${at}: ${part} from its first drawing to the settled one, moved ${moved} px`)
      .toHaveLength(1);
  }
  return moves;
}
