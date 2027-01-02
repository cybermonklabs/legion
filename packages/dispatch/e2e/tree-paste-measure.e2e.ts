/** @stack real A paste of 300 rows into an empty line of the conversation, at 390 px by touch and
 *  at 1440 px: the time until all rows stand on the page, the time from a key press to its drawing
 *  while the rows are saved and after, the time until all are saved, and a reload in the middle.
 *  Each measurement is one line on stdout that starts with PASTE-MEASURE. */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { type BrowserContext, expect, type Page, type Response, test } from "./test";

declare global {
  interface Window {
    __pasteMeasure?: {
      allAt?: number;
      keys: number[];
      pasteAt?: number;
      want?: number;
    };
  }
}

const PREFIX = "PASTE-MEASURE";
const ROWS = 300;
const HEADINGS = 20;
const PARAGRAPHS_UNDER = 7;
const ITEMS_UNDER = 7;
const KEY_GAP_MS = 250;
const KEYS_WHILE_SAVING = 160;
const KEYS_AFTER = 40;
const RELOAD_AT = 100;
const TYPED = /^x*$/;

type Shape = "headings" | "paragraphs";

interface Source {
  readonly last: string;
  readonly markdown: string;
  readonly rows: readonly string[];
}

interface StoredRow {
  readonly id: string;
  readonly kind: string;
  readonly parent?: { readonly id: string; readonly kind: string } | null;
  readonly state: string;
  readonly text?: string;
}

interface Width {
  readonly name: string;
  readonly touch: boolean;
  readonly use: Parameters<typeof test.use>[0];
  readonly width: number;
}

const WIDTHS: readonly Width[] = [
  {
    name: "390 px by touch",
    touch: true,
    use: { hasTouch: true, isMobile: true, viewport: { height: 844, width: 390 } },
    width: 390,
  },
  { name: "1440 px", touch: false, use: { viewport: { height: 900, width: 1440 } }, width: 1440 },
];

function headingsSource(): Source {
  const blocks: string[] = [];
  const rows: string[] = [];
  let last = "";
  for (let heading = 1; heading <= HEADINGS; heading += 1) {
    const at = String(heading).padStart(2, "0");
    const title = `Heading ${at} of the photo log`;
    blocks.push(`## ${title}`);
    rows.push(`comment ${title}`);
    for (let paragraph = 1; paragraph <= PARAGRAPHS_UNDER; paragraph += 1) {
      const text = `Paragraph ${at}.${paragraph}: each photo of day ${heading} keeps the time it was taken and the place it shows.`;
      blocks.push(text);
      rows.push(`  comment ${text}`);
    }
    const items: string[] = [];
    for (let item = 1; item <= ITEMS_UNDER; item += 1) {
      const text = `Item ${at}.${item}: a photo of day ${heading} that the log keeps`;
      items.push(`- ${text}`);
      rows.push(`  comment ${text}`);
      last = text;
    }
    blocks.push(items.join("\n"));
  }
  return { last, markdown: `${blocks.join("\n\n")}\n`, rows };
}

function paragraphsSource(): Source {
  const blocks: string[] = [];
  for (let paragraph = 1; paragraph <= ROWS; paragraph += 1) {
    const at = String(paragraph).padStart(3, "0");
    blocks.push(
      `Paragraph ${at}: the log keeps photo ${paragraph} after the photo before it, in the order they were taken.`
    );
  }
  return {
    last: blocks.at(-1) ?? "",
    markdown: `${blocks.join("\n\n")}\n`,
    rows: blocks.map((text) => `comment ${text}`),
  };
}

async function storedRows(key: string): Promise<readonly string[]> {
  const headers = await userHeaders("alice");
  const byId = new Map<string, StoredRow>();
  let cursor: string | null = null;
  do {
    const address = new URL(`/api/v2/issues/${key}/tree`, baseUrl);
    address.searchParams.set("view", "conversation");
    if (cursor !== null) address.searchParams.set("cursor", cursor);
    const response = await fetch(address, { headers });
    expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
    const page = (await response.json()) as {
      readonly cursor?: string | null;
      readonly nodes: readonly StoredRow[];
    };
    for (const node of page.nodes) if (!byId.has(node.id)) byId.set(node.id, node);
    cursor = page.cursor ?? null;
  } while (cursor !== null);
  const nodes = [...byId.values()];
  const ids = new Set(byId.keys());
  const under = (parent: string | undefined, depth: number): readonly string[] =>
    nodes
      .filter((node) => {
        const above = node.parent?.id;
        return above !== undefined && ids.has(above) ? above === parent : parent === undefined;
      })
      .filter(({ state }) => state !== "deleted" && state !== "retracted")
      .filter(({ text }) => !TYPED.test((text ?? "").trim()))
      .flatMap((node) => [
        `${"  ".repeat(depth)}${node.kind} ${node.text ?? ""}`,
        ...under(node.id, depth + 1),
      ]);
  return under(undefined, 0);
}

function watchSaves(page: Page, key: string) {
  const path = `/api/v2/issues/${key}/comments`;
  const saves = { lastAt: 0, refused: 0, stored: new Set<string>() };
  page.on("response", (response: Response) => {
    const request = response.request();
    if (request.method() !== "POST" || new URL(request.url()).pathname !== path) return;
    let body = "";
    try {
      body = ((request.postDataJSON() as { readonly body?: string } | null)?.body ?? "").trim();
    } catch {
      body = "";
    }
    if (TYPED.test(body)) return;
    if (!response.ok()) {
      saves.refused += 1;
      return;
    }
    saves.stored.add(body);
    saves.lastAt = Date.now();
  });
  return saves;
}

async function installHooks(page: Page): Promise<void> {
  await page.evaluate((rows) => {
    const measure: NonNullable<Window["__pasteMeasure"]> = { keys: [] };
    window.__pasteMeasure = measure;
    const count = () =>
      document
        .querySelector('[role="tree"][aria-label="Conversation tree"]')
        ?.querySelectorAll('[role="treeitem"]').length ?? 0;
    window.addEventListener(
      "paste",
      (event) => {
        if (measure.pasteAt !== undefined) return;
        measure.pasteAt = event.timeStamp;
        const want = Math.max(rows, count() - 1 + rows);
        measure.want = want;
        const tick = () => {
          if (count() >= want) {
            setTimeout(() => {
              measure.allAt = performance.now();
            }, 0);
            return;
          }
          requestAnimationFrame(tick);
        };
        requestAnimationFrame(tick);
      },
      { capture: true }
    );
    let pressedAt: number | undefined;
    window.addEventListener(
      "keydown",
      (event) => {
        if (event.key === "x" && !event.ctrlKey && !event.metaKey) pressedAt = event.timeStamp;
      },
      { capture: true }
    );
    window.addEventListener(
      "input",
      () => {
        const at = pressedAt;
        if (at === undefined) return;
        pressedAt = undefined;
        requestAnimationFrame(() => setTimeout(() => measure.keys.push(performance.now() - at), 0));
      },
      { capture: true }
    );
  }, ROWS);
}

async function takeKeys(page: Page): Promise<number[]> {
  await page.waitForTimeout(100);
  return page.evaluate(() => window.__pasteMeasure?.keys.splice(0) ?? []);
}

function stats(samples: readonly number[]) {
  const sorted = [...samples].sort((one, two) => one - two);
  const at = (share: number) =>
    sorted[Math.min(sorted.length - 1, Math.floor(share * sorted.length))];
  const round = (value: number | undefined) =>
    value === undefined ? null : Math.round(value * 10) / 10;
  const middle = sorted.length / 2;
  const median =
    sorted.length === 0
      ? undefined
      : sorted.length % 2 === 1
        ? sorted[Math.floor(middle)]
        : ((sorted[middle - 1] ?? 0) + (sorted[middle] ?? 0)) / 2;
  return {
    max: round(sorted.at(-1)),
    median: round(median),
    n: sorted.length,
    p90: round(at(0.9)),
    samples: samples.map((value) => Math.round(value)),
  };
}

async function openIssue(page: Page, context: BrowserContext): Promise<string> {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "PM", name: "Pasted rows measured" });
  const { key } = await createIssue({ project: "PM", title: "Three hundred rows" });
  await page.goto(`/issues/${key}/conversation`);
  await expect(
    page
      .getByRole("button", { name: "Write a new line" })
      .or(page.getByRole("textbox", { name: "Row words" }))
      .first()
  ).toBeVisible({ timeout: 30_000 });
  return key;
}

async function putOnClipboard(page: Page, text: string): Promise<void> {
  await page.evaluate((words) => navigator.clipboard.writeText(words), text);
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(text);
}

async function openNewLine(page: Page, touch: boolean): Promise<void> {
  const button = page.getByRole("button", { name: "Write a new line" });
  const field = page.getByRole("textbox", { name: "Row words" });
  await expect(button.or(field).first()).toBeVisible({ timeout: 30_000 });
  const target = (await button.isVisible()) ? button : field;
  if (touch) await target.tap();
  else await target.click();
  await expect(field).toBeFocused();
}

async function pasteAndWaitForRows(page: Page, source: Source) {
  const pastedAt = Date.now();
  await page.keyboard.press("ControlOrMeta+v");
  await page.waitForFunction(() => window.__pasteMeasure?.allAt !== undefined, undefined, {
    timeout: 60_000,
  });
  const drawn = await page.evaluate(() => ({
    allAt: window.__pasteMeasure?.allAt ?? 0,
    pasteAt: window.__pasteMeasure?.pasteAt ?? 0,
    want: window.__pasteMeasure?.want ?? 0,
  }));
  await expect(
    page.getByRole("tree", { name: "Conversation tree" }).getByText(source.last, { exact: true })
  ).toBeAttached();
  return {
    allOnPageMs: Math.round((drawn.allAt - drawn.pasteAt) * 10) / 10,
    pastedAt,
    want: drawn.want,
  };
}

async function measureTyping(
  page: Page,
  context: BrowserContext,
  width: Width,
  shape: Shape,
  run: number
): Promise<void> {
  const result: Record<string, unknown> = { kind: "typing", run, shape, width: width.width };
  try {
    const key = await openIssue(page, context);
    result.key = key;
    const source = shape === "headings" ? headingsSource() : paragraphsSource();
    await putOnClipboard(page, source.markdown);
    const saves = watchSaves(page, key);
    await installHooks(page);
    await openNewLine(page, width.touch);
    const drawn = await pasteAndWaitForRows(page, source);
    result.allOnPageMs = drawn.allOnPageMs;
    result.treeitemsWanted = drawn.want;
    await takeKeys(page);
    await openNewLine(page, width.touch);
    result.storedWhenTypingStarted = saves.stored.size;
    let pressed = 0;
    while (saves.stored.size < ROWS && pressed < KEYS_WHILE_SAVING) {
      await page.keyboard.press("x");
      pressed += 1;
      await page.waitForTimeout(KEY_GAP_MS);
    }
    result.keysSaving = stats(await takeKeys(page));
    await expect
      .poll(() => saves.stored.size, { intervals: [100], timeout: 240_000 })
      .toBeGreaterThanOrEqual(ROWS);
    result.allSavedMs = saves.lastAt - drawn.pastedAt;
    for (let key = 0; key < KEYS_AFTER; key += 1) {
      await page.keyboard.press("x");
      await page.waitForTimeout(KEY_GAP_MS);
    }
    result.keysSaved = stats(await takeKeys(page));
    result.refused = saves.refused;
    const rows = await storedRows(key);
    result.stored = rows.length;
    result.inOrder = JSON.stringify(rows) === JSON.stringify(source.rows);
  } finally {
    console.log(`${PREFIX} ${JSON.stringify(result)}`);
  }
  expect(result.inOrder, "each pasted row is stored once in its place").toBe(true);
}

async function measureReload(
  page: Page,
  context: BrowserContext,
  width: Width,
  shape: Shape
): Promise<void> {
  const result: Record<string, unknown> = { kind: "reload", shape, width: width.width };
  try {
    const key = await openIssue(page, context);
    result.key = key;
    const source = shape === "headings" ? headingsSource() : paragraphsSource();
    await putOnClipboard(page, source.markdown);
    const saves = watchSaves(page, key);
    await installHooks(page);
    await openNewLine(page, width.touch);
    const drawn = await pasteAndWaitForRows(page, source);
    result.allOnPageMs = drawn.allOnPageMs;
    await expect
      .poll(() => saves.stored.size, { intervals: [20], timeout: 120_000 })
      .toBeGreaterThanOrEqual(RELOAD_AT);
    result.storedBeforeReload = saves.stored.size;
    const reloadAt = Date.now();
    result.reloadAfterPasteMs = reloadAt - drawn.pastedAt;
    await page.reload();
    await expect
      .poll(async () => (await storedRows(key)).length, { intervals: [500], timeout: 240_000 })
      .toBeGreaterThanOrEqual(ROWS);
    result.restSavedMs = Math.max(0, saves.lastAt - reloadAt);
    result.allSavedMs = saves.lastAt - drawn.pastedAt;
    result.refused = saves.refused;
    await page.waitForTimeout(3_000);
    const rows = await storedRows(key);
    result.stored = rows.length;
    result.unique = new Set(rows.map((row) => row.trim())).size;
    result.inOrder = JSON.stringify(rows) === JSON.stringify(source.rows);
    await expect(page.locator("[data-tree-line]")).toHaveCount(0, { timeout: 30_000 });
    result.unsavedLinesLeft = 0;
  } finally {
    console.log(`${PREFIX} ${JSON.stringify(result)}`);
  }
  expect(result.inOrder, "after the reload each row is stored once in its place").toBe(true);
}

test.use({ conversation: "rule" });

for (const width of WIDTHS) {
  test.describe(`at ${width.name}`, () => {
    test.use(width.use);

    for (const run of [1, 2, 3]) {
      // SLOW(>=2s): 300 rows pasted and saved one request each, with 200 key presses.
      test(`paste-measure: ${width.width} px, 20 headings, run ${run}`, async ({
        context,
        page,
      }) => {
        test.setTimeout(360_000);
        await measureTyping(page, context, width, "headings", run);
      });
    }

    // SLOW(>=2s): 300 paragraphs pasted and saved one after another, with 200 key presses.
    test(`paste-measure: ${width.width} px, 300 paragraphs`, async ({ context, page }) => {
      test.setTimeout(360_000);
      await measureTyping(page, context, width, "paragraphs", 1);
    });

    for (const shape of ["headings", "paragraphs"] as const) {
      // SLOW(>=2s): 300 rows pasted, the page loaded again after 100 are saved.
      test(`paste-measure: ${width.width} px, ${shape}, reload in the middle`, async ({
        context,
        page,
      }) => {
        test.setTimeout(360_000);
        await measureReload(page, context, width, shape);
      });
    }
  });
}
