/** @stack real a spec, a Verification and a plan document, each with a Mermaid diagram and no
 *  marked requirement, check or task, move nothing after their first paint: at 1440, 800 and
 *  390 px, in every frame from its first one until the diagram has drawn and the page has
 *  settled, each top-level block of the editor, the view's empty state and everything the panel
 *  draws below the document stand where their first frame drew them and keep their size, and
 *  Chromium's layout shifts of the load add up to 0.1 or less */

import { createIssue, createIssueArtifact, createProject } from "./api";
import { documentEditor } from "./editor";
import { expect, type Page, test } from "./test";

const WIDTHS = [1440, 800, 390] as const;

const VIEWS = [
  { artifact: undefined, emptyState: "Requirements empty state", name: "spec", path: "spec" },
  {
    artifact: "verification.md",
    emptyState: "Verification checks empty state",
    name: "Verification",
    path: "verification",
  },
  { artifact: "plan.md", emptyState: "Plan tasks empty state", name: "plan", path: "plan" },
] as const;

const SETTLED_AFTER_LAST_FIRST_FRAME_MS = 2_000;

const SETTLED_AFTER_DRAWING_MS = 1_000;

const LATE_READING_MS = 10_000;

const DRAWING_TIMEOUT_MS = 15_000;

const MOVE_PX = 0.5;

const LAYOUT_SHIFT_LIMIT = 0.1;

const FEWEST_BLOCKS = 10;

const EDITOR_ROOT =
  '[role="tabpanel"]:not([hidden]) [role="textbox"][aria-label="Document editor"]';

const DOCUMENT = [
  "# Garden plan",
  "",
  "Opening words about the plot.",
  "",
  "## Beds",
  "",
  "- North bed",
  "  - Carrots",
  "    - Early variety",
  "- South bed",
  "  1. Dig the soil",
  "  2. Rake it flat",
  "",
  "### Chores",
  "",
  "- [ ] Water the seedlings",
  "- [x] Buy compost",
  "",
  "| Plant | Water |",
  "| --- | --- |",
  "| Basil | Daily |",
  "| Sage | Weekly |",
  "",
  ":::callout{#frost-note}",
  "# Frost warning",
  "",
  "Cover the beds at night.",
  ":::",
  "",
  "```mermaid",
  "graph TD",
  "  A[Seed] --> B[Sprout]",
  "```",
  "",
  "Closing words.",
  "",
].join("\n");

interface Box {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

type Part = "editor" | "empty state" | "below";

interface Watched {
  readonly at: number;
  readonly box: Box;
  readonly editorBottom: number | null;
  readonly part: Part;
  farthest: number;
  farthestAt: number;
  farthestBox: Box;
  lastSeenAt: number;
}

interface Shift {
  readonly at: number;
  readonly hadRecentInput: boolean;
  readonly sources: readonly string[];
  readonly value: number;
}

interface FirstPaintWatch {
  readonly layoutShift: boolean;
  readonly shifts: Shift[];
  readonly watched: Record<string, Watched>;
  drawnAt: number | null;
  frames: number;
  largest: { at: number; element: string } | null;
  lastFrameAt: number;
}

declare global {
  interface Window {
    firstPaintWatch?: FirstPaintWatch;
  }
}

async function watchFromLoad(page: Page, emptyState: string): Promise<void> {
  await page.addInitScript(
    ({ editorRoot, emptyStateLabel }) => {
      const watch: FirstPaintWatch = {
        drawnAt: null,
        frames: 0,
        largest: null,
        lastFrameAt: 0,
        layoutShift: PerformanceObserver.supportedEntryTypes?.includes("layout-shift") ?? false,
        shifts: [],
        watched: {},
      };
      window.firstPaintWatch = watch;
      const named = (node: Node | null | undefined): string => {
        if (!(node instanceof Element)) return String(node?.nodeName ?? "null");
        const where = node.closest(editorRoot) === null ? "page" : "editor";
        const classes = String(node.getAttribute("class") ?? "")
          .split(/\s+/)
          .slice(0, 3)
          .join(".");
        return `${where}:${node.tagName.toLowerCase()}.${classes}:${(node.textContent ?? "").slice(0, 30)}`;
      };
      if (watch.layoutShift) {
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries() as (PerformanceEntry & {
            hadRecentInput: boolean;
            sources?: {
              node?: Node | null;
              previousRect: DOMRectReadOnly;
              currentRect: DOMRectReadOnly;
            }[];
            value: number;
          })[]) {
            watch.shifts.push({
              at: entry.startTime,
              hadRecentInput: entry.hadRecentInput,
              sources: (entry.sources ?? []).map(
                (source) =>
                  `${named(source.node)} from top ${source.previousRect.top.toFixed(0)} height ${source.previousRect.height.toFixed(0)} to top ${source.currentRect.top.toFixed(0)} height ${source.currentRect.height.toFixed(0)}`
              ),
              value: entry.value,
            });
          }
        }).observe({ buffered: true, type: "layout-shift" });
      }
      if (PerformanceObserver.supportedEntryTypes?.includes("largest-contentful-paint")) {
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries() as (PerformanceEntry & {
            element?: Element | null;
            renderTime?: number;
          })[]) {
            watch.largest = {
              at: entry.renderTime || entry.startTime,
              element: named(entry.element),
            };
          }
        }).observe({ buffered: true, type: "largest-contentful-paint" });
      }
      const emptyStateSelector = `[role="tabpanel"]:not([hidden]) section[aria-label="${emptyStateLabel}"]`;
      const frame = () => {
        const now = performance.now();
        watch.frames += 1;
        watch.lastFrameAt = now;
        const root = document.querySelector(editorRoot);
        const parts = new Map<Element, Part>();
        for (const block of Array.from(root?.children ?? [])) parts.set(block, "editor");
        for (const section of Array.from(document.querySelectorAll(emptyStateSelector))) {
          parts.set(section, "empty state");
        }
        const panel = root?.closest('[role="tabpanel"]');
        for (
          let branch = root ?? null;
          branch !== null && branch !== panel;
          branch = branch.parentElement
        ) {
          for (
            let next = branch.nextElementSibling;
            next !== null;
            next = next.nextElementSibling
          ) {
            if (!parts.has(next)) parts.set(next, "below");
          }
        }
        const editorBottom = root?.getBoundingClientRect().bottom ?? null;
        const seen: Record<string, number> = {};
        for (const [element, part] of parts) {
          const base = `${part}|${element.tagName.toLowerCase()}|${(element.textContent ?? "").replace(/\s+/g, " ").slice(0, 40)}`;
          seen[base] = (seen[base] ?? 0) + 1;
          const key = `${base}|${seen[base]}`;
          const { height, width, x, y } = element.getBoundingClientRect();
          const box = { height, width, x, y };
          const first = watch.watched[key];
          if (first === undefined) {
            watch.watched[key] = {
              at: now,
              box,
              editorBottom,
              farthest: 0,
              farthestAt: now,
              farthestBox: box,
              lastSeenAt: now,
              part,
            };
            continue;
          }
          first.lastSeenAt = now;
          const off = Math.max(
            Math.abs(box.x - first.box.x),
            Math.abs(box.y - first.box.y),
            Math.abs(box.width - first.box.width),
            Math.abs(box.height - first.box.height)
          );
          if (off > first.farthest) {
            first.farthest = off;
            first.farthestAt = now;
            first.farthestBox = box;
          }
        }
        if (watch.drawnAt === null) {
          const preview = root?.querySelector(".proof-mermaid-preview");
          if (preview?.shadowRoot?.querySelector("svg") && !(preview as HTMLElement).hidden) {
            watch.drawnAt = now;
          }
        }
        requestAnimationFrame(frame);
      };
      requestAnimationFrame(frame);
    },
    { editorRoot: EDITOR_ROOT, emptyStateLabel: emptyState }
  );
}

function reading(page: Page): Promise<FirstPaintWatch> {
  return page.evaluate(() => {
    const watch = window.firstPaintWatch;
    if (watch === undefined) throw new Error("the first-paint watch was not installed");
    return JSON.parse(JSON.stringify(watch)) as FirstPaintWatch;
  });
}

function rounded(box: Box): string {
  return `x=${box.x.toFixed(1)} y=${box.y.toFixed(1)} w=${box.width.toFixed(1)} h=${box.height.toFixed(1)}`;
}

for (const view of VIEWS) {
  for (const width of WIDTHS) {
    // SLOW(>=2s): reads every frame of a real document load from its first block until the Mermaid worker has drawn and the page has stood 10 s.
    test(`a ${view.name} document with a Mermaid diagram moves nothing after its first paint at ${width} px`, async ({
      page,
    }, testInfo) => {
      test.setTimeout(120_000);
      const viewport = page.viewportSize();
      if (viewport === null) throw new Error("the page has no viewport");
      await page.setViewportSize({ height: viewport.height, width });
      await watchFromLoad(page, view.emptyState);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({
        project: "CORE",
        title: "Garden plan",
        ...(view.artifact === undefined ? { spec: DOCUMENT } : {}),
      });
      if (view.artifact !== undefined) {
        await createIssueArtifact(issue.key, { content: DOCUMENT, name: view.artifact });
      }

      await page.goto(`/issues/${issue.key}/${view.path}`);
      const editor = documentEditor(page);
      await expect(editor).toContainText("Closing words.");
      await expect
        .poll(async () => (await reading(page)).drawnAt, {
          message: "the Mermaid diagram drew, so its move could be read",
          timeout: DRAWING_TIMEOUT_MS,
        })
        .not.toBeNull();
      const emptyState = page.getByRole("region", { name: view.emptyState });
      await expect(emptyState, `the ${view.name} view's empty state is drawn`).toBeVisible();

      const drawn = await reading(page);
      const blocks = Object.values(drawn.watched).filter((watched) => watched.part === "editor");
      const lastFirstFrame = Math.max(...blocks.map((watched) => watched.at));
      const settledAt = Math.max(
        lastFirstFrame + SETTLED_AFTER_LAST_FIRST_FRAME_MS,
        (drawn.drawnAt ?? 0) + SETTLED_AFTER_DRAWING_MS,
        LATE_READING_MS
      );
      const wait = settledAt - (await page.evaluate(() => performance.now()));
      if (wait > 0) await page.waitForTimeout(wait);
      const settled = await reading(page);

      const entries = Object.entries(settled.watched);
      const editorBlocks = entries.filter(([, watched]) => watched.part === "editor");
      const firstBlockAt = Math.min(...editorBlocks.map(([, watched]) => watched.at));
      const moved = entries
        .filter(([, watched]) => watched.farthest > MOVE_PX)
        .map(
          ([key, watched]) =>
            `${key}: first ${rounded(watched.box)} at ${watched.at.toFixed(0)} ms, then ${rounded(watched.farthestBox)} at ${watched.farthestAt.toFixed(0)} ms`
        );
      const gone = entries
        .filter(
          ([, watched]) => watched.part !== "below" && watched.lastSeenAt < settled.lastFrameAt
        )
        .map(([key, watched]) => `${key}: last drawn at ${watched.lastSeenAt.toFixed(0)} ms`);
      const counted = settled.shifts.filter((shift) => !shift.hadRecentInput);
      const layoutShift = counted.reduce((sum, shift) => sum + shift.value, 0);
      const firstLoads = await page.evaluate(() =>
        performance.getEntriesByName("dispatch.first-load").map((mark) => {
          const detail = (mark as PerformanceMark).detail as Record<string, unknown>;
          return {
            first_screen_ms: detail.first_screen_ms,
            lcp_ms: detail.lcp_ms,
            tab: detail.tab,
          };
        })
      );
      const record = {
        drawnAtMs: settled.drawnAt,
        firstBlockAtMs: firstBlockAt,
        firstLoads,
        firstFrames: entries.map(
          ([key, watched]) => `${key}: ${rounded(watched.box)} at ${watched.at.toFixed(0)} ms`
        ),
        frames: settled.frames,
        gone,
        largest: settled.largest,
        lastFirstFrameMs: lastFirstFrame,
        layoutShift: settled.layoutShift ? layoutShift : "not supported by this engine",
        moved,
        outsideEditor: entries
          .filter(([, watched]) => watched.part !== "editor")
          .map(
            ([key, watched]) =>
              `${key}: first drawn ${(watched.at - lastFirstFrame).toFixed(0)} ms after the last block's first frame, ${watched.editorBottom === null ? "with no editor" : `${(watched.box.y - watched.editorBottom).toFixed(1)} px below the editor's bottom`}`
          ),
        project: testInfo.project.name,
        readAtMs: settled.lastFrameAt,
        shifts: settled.shifts,
        view: view.name,
        watched: entries.length,
        width,
      };
      await testInfo.attach("first paint", {
        body: JSON.stringify(record, null, 1),
        contentType: "application/json",
      });

      expect(
        editorBlocks.length,
        "the editor's top-level blocks were read from their first frame"
      ).toBeGreaterThanOrEqual(FEWEST_BLOCKS);
      expect(
        editorBlocks.some(([key]) => key.includes("Mermaid source")),
        "the Mermaid block was read from its first frame"
      ).toBe(true);
      expect(
        entries.some(([, watched]) => watched.part === "empty state"),
        `the ${view.name} view's empty state was read from its first frame`
      ).toBe(true);
      expect(moved, "nothing moved or changed its size after its first frame").toEqual([]);
      expect(gone, "no block and no empty state was taken away after its first frame").toEqual([]);
      if (settled.layoutShift) {
        expect(
          layoutShift,
          `the load's layout shifts add up to ${LAYOUT_SHIFT_LIMIT} or less: ${JSON.stringify(counted)}`
        ).toBeLessThanOrEqual(LAYOUT_SHIFT_LIMIT);
      }
    });
  }
}
