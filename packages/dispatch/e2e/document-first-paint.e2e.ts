/** @stack real a spec document with Mermaid diagrams and a table moves none of its blocks after
 *  their first paint, at 1440, 800 and 390 px, with its fonts on time or late: in every frame
 *  until its diagrams have drawn or been refused and the page has settled, each top-level block
 *  of the editor stands where its first frame drew it and keeps its size. A diagram taller than
 *  its box opens to full height and closes again only on the reader's press, the browser's find
 *  shows a word inside a closed box, and a block link below the diagrams lands on its block once
 *  and stays there */

import { setTimeout as sleep } from "node:timers/promises";
import type { Route } from "@playwright/test";
import { type FirstLoadRecord, TIMING_MARK } from "../web/src/lib/timing-contract";
import { createIssue, createProject } from "./api";
import { blockId, documentEditor, editorDocument, installEditorHandles } from "./editor";
import { expect, type Page, test } from "./test";

const WIDTHS = [1440, 800, 390] as const;

const FONTS_LATE_MS = 3_000;

const SETTLED_AFTER_LAST_FIRST_FRAME_MS = 2_000;

const SETTLED_AFTER_DRAWING_MS = 2_000;

const LATE_READING_MS = 10_000;

const DRAWING_TIMEOUT_MS = 20_000;

const MOVE_PX = 0.5;

const ACT_MS = 200;

const FEWEST_BLOCKS = 12;

const EDITOR_ROOT =
  '[role="tabpanel"]:not([hidden]) [role="textbox"][aria-label="Document editor"]';

const TALL_DIAGRAM = [
  "```mermaid",
  "flowchart TD",
  ...Array.from({ length: 18 }, (_, index) => `  N${index}[Bench ${index}] --> N${index + 1}`),
  "```",
];

const WIDE_DIAGRAM = [
  "```mermaid",
  "flowchart LR",
  ...Array.from({ length: 21 }, (_, index) => `  W${index}[Bed ${index}] --> W${index + 1}`),
  "```",
];

const SEQUENCE_DIAGRAM = [
  "```mermaid",
  "sequenceDiagram",
  ...Array.from({ length: 16 }, (_, index) =>
    index % 2 === 0 ? `  Gardener->>Shed: Fetch tool ${index}` : `  Shed-->>Gardener: Tool ${index}`
  ),
  "```",
];

const BEDS_DIAGRAM = [
  "```mermaid",
  "flowchart TD",
  ...Array.from({ length: 8 }, (_, bed) =>
    Array.from(
      { length: 5 },
      (_, row) => `  G${bed}_${row}[Bed ${bed} row ${row}] --> G${bed}_${row + 1}`
    )
  ).flat(),
  "```",
];

const CREW = [
  "Gardener",
  "Shed",
  "Greenhouse",
  "Pond",
  "Orchard",
  "Compost",
  "Well",
  "Hives",
  "Gate",
];

const CREW_DIAGRAM = [
  "```mermaid",
  "sequenceDiagram",
  ...CREW.map((name) => `  participant ${name}`),
  ...CREW.slice(1).map((name, index) => `  ${CREW[index]}->>${name}: Pass the rake ${index}`),
  ...CREW.slice(1).map((name, index) => `  ${name}-->>${CREW[index]}: Rake back ${index}`),
  "```",
];

const DOCUMENT = [
  "# Garden plan",
  "",
  "Opening words about the plot.",
  "",
  ...TALL_DIAGRAM,
  "",
  "Words below the tall diagram.",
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
  "Words below the small diagram.",
  "",
  ...WIDE_DIAGRAM,
  "",
  "Words below the wide diagram.",
  "",
  ...SEQUENCE_DIAGRAM,
  "",
  "Words below the long sequence.",
  "",
  ...BEDS_DIAGRAM,
  "",
  "Words below the beds.",
  "",
  ...CREW_DIAGRAM,
  "",
  "Words below the crew.",
  "",
  "```mermaid",
  "graph TD",
  "  A -->",
  "```",
  "",
  "Closing words.",
  "",
].join("\n");

const DIAGRAMS = 7;

const SEQUENCE = 3;

const TALL_DOCUMENT = [
  "# Greenhouse",
  "",
  "Opening words about the plot.",
  "",
  ...TALL_DIAGRAM,
  "",
  "Words below the tall diagram.",
  "",
  ...Array.from({ length: 30 }, (_, index) => `A row of garden tools ${index + 1}.`),
  "",
].join("\n");

interface Box {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

interface Watched {
  readonly at: number;
  readonly box: Box;
  farthest: number;
  farthestAt: number;
  farthestBox: Box;
  lastSeenAt: number;
}

interface Diagram {
  readonly blockHeight: number;
  readonly drawn: boolean;
  readonly drawingHeight: number;
  readonly opener: "none" | "inside" | "outside";
  readonly previewHeight: number;
  readonly refusal: string | null;
}

interface Moment {
  readonly at: number;
  readonly value: number;
}

interface Shift extends Moment {
  readonly inEditor: boolean;
  readonly nodes: string[];
}

interface LayoutShiftEntry extends PerformanceEntry {
  readonly hadRecentInput: boolean;
  readonly sources: readonly { readonly node: Node | null }[];
  readonly value: number;
}

interface FirstPaintWatch {
  readonly firstStates: string[];
  readonly layoutShift: boolean;
  readonly shifts: Shift[];
  readonly targetTops: Moment[];
  readonly watched: Record<string, Watched>;
  diagrams: Diagram[];
  diagramsDoneAt: number | null;
  frames: number;
  lastFrameAt: number;
  shiftTotal: number;
}

interface DiagramPresses {
  readonly acts: { fromClick: number; fromInput: number }[];
  readonly moves: { at: number; y: number }[];
  readonly presses: { at: number; kind: string }[];
}

interface FoundWord {
  readonly diagram: number;
  readonly found: boolean | "none";
  readonly hiddenBefore: boolean | null;
  readonly inSource: boolean;
  readonly selected: string;
  readonly text: string;
}

interface FindReading extends FoundWord {
  readonly bottom: number | null;
  readonly inRoom: boolean;
  readonly inViewport: boolean;
  readonly innerHeight: number;
  readonly pageY: number;
  readonly top: number | null;
}

interface WatchOptions {
  readonly relative?: boolean;
  readonly target?: string;
}

declare global {
  interface Window {
    diagramPresses?: DiagramPresses;
    find?(text: string, caseSensitive?: boolean): boolean;
    foundRange?: Range;
    firstPaintWatch?: FirstPaintWatch;
  }
}

async function watchFromLoad(page: Page, options: WatchOptions = {}): Promise<void> {
  await page.addInitScript(
    ({ editorRoot, relative, target }) => {
      const watch: FirstPaintWatch = {
        diagrams: [],
        diagramsDoneAt: null,
        firstStates: [],
        frames: 0,
        lastFrameAt: 0,
        layoutShift: PerformanceObserver.supportedEntryTypes?.includes("layout-shift") ?? false,
        shiftTotal: 0,
        shifts: [],
        targetTops: [],
        watched: {},
      };
      const keys = new WeakMap<Element, string>();
      const seen: Record<string, number> = {};
      const seenDiagrams = new WeakSet<Element>();
      window.firstPaintWatch = watch;
      if (watch.layoutShift) {
        const elementOf = (node: Node | null) =>
          node instanceof Element ? node : (node?.parentElement ?? null);
        const named = (node: Node | null) => {
          const element = elementOf(node);
          if (!element) return "(gone)";
          const name = element.getAttribute("aria-label") ?? element.className.toString();
          return `${element.tagName.toLowerCase()}.${name.slice(0, 40)}|${(element.textContent ?? "").replace(/\s+/g, " ").slice(0, 30)}`;
        };
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries() as LayoutShiftEntry[]) {
            if (entry.hadRecentInput) continue;
            watch.shiftTotal += entry.value;
            watch.shifts.push({
              at: entry.startTime,
              inEditor: entry.sources.some(
                (source) => elementOf(source.node)?.closest(editorRoot) != null
              ),
              nodes: entry.sources.map((source) => named(source.node)),
              value: entry.value,
            });
          }
        }).observe({ buffered: true, type: "layout-shift" });
      }
      const frame = () => {
        const now = performance.now();
        watch.frames += 1;
        watch.lastFrameAt = now;
        const root = document.querySelector(editorRoot);
        const origin = relative ? root?.getBoundingClientRect() : undefined;
        for (const block of Array.from(root?.children ?? [])) {
          let key = keys.get(block);
          if (key === undefined) {
            const base = `${block.tagName.toLowerCase()}|${(block.textContent ?? "").replace(/\s+/g, " ").slice(0, 40)}`;
            seen[base] = (seen[base] ?? 0) + 1;
            key = `${base}|${seen[base]}`;
            keys.set(block, key);
          }
          const rect = block.getBoundingClientRect();
          const box = {
            height: rect.height,
            width: rect.width,
            x: rect.x - (origin?.x ?? 0),
            y: rect.y - (origin?.y ?? 0),
          };
          const first = watch.watched[key];
          if (first === undefined) {
            watch.watched[key] = {
              at: now,
              box,
              farthest: 0,
              farthestAt: now,
              farthestBox: box,
              lastSeenAt: now,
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
        if (target !== undefined) {
          const element = Array.from(root?.children ?? []).find(
            (block) => block.textContent?.trim() === target
          );
          const top = element?.getBoundingClientRect().top;
          const last = watch.targetTops.at(-1);
          if (top !== undefined && (last === undefined || Math.abs(last.value - top) > 0.5)) {
            watch.targetTops.push({ at: now, value: top });
          }
        }
        watch.diagrams = Array.from(
          root?.querySelectorAll(".proof-mermaid-block") ?? [],
          (block): Diagram => {
            if (!seenDiagrams.has(block)) {
              seenDiagrams.add(block);
              watch.firstStates.push(
                block.querySelector(".proof-mermaid-frame")?.getAttribute("data-state") ?? "none"
              );
            }
            const frameBox = block.querySelector(".proof-mermaid-frame")?.getBoundingClientRect();
            const preview = block.querySelector<HTMLElement>(".proof-mermaid-preview");
            const status = block.querySelector<HTMLElement>(".proof-mermaid-status");
            const opener = block.querySelector<HTMLElement>(".proof-mermaid-open");
            const svg = preview?.shadowRoot?.querySelector("svg");
            const openerBox = opener?.hidden === false ? opener.getBoundingClientRect() : undefined;
            const inside =
              openerBox !== undefined &&
              frameBox !== undefined &&
              openerBox.top >= frameBox.top &&
              openerBox.bottom <= frameBox.bottom &&
              openerBox.left >= frameBox.left &&
              openerBox.right <= frameBox.right;
            return {
              blockHeight: block.getBoundingClientRect().height,
              drawn: preview?.hidden === false && svg != null,
              drawingHeight: svg?.getBoundingClientRect().height ?? 0,
              opener: openerBox === undefined ? "none" : inside ? "inside" : "outside",
              previewHeight: preview?.clientHeight ?? 0,
              refusal: status?.hidden === false && status.textContent ? status.textContent : null,
            };
          }
        );
        if (
          watch.diagramsDoneAt === null &&
          watch.diagrams.length > 0 &&
          watch.diagrams.every((diagram) => diagram.drawn || diagram.refusal !== null)
        ) {
          watch.diagramsDoneAt = now;
        }
        requestAnimationFrame(frame);
      };
      requestAnimationFrame(frame);
    },
    { editorRoot: EDITOR_ROOT, relative: options.relative ?? false, target: options.target }
  );
}

function reading(page: Page): Promise<FirstPaintWatch> {
  return page.evaluate(() => {
    const watch = window.firstPaintWatch;
    if (watch === undefined) throw new Error("the first-paint watch was not installed");
    return watch;
  });
}

function rounded(box: Box): string {
  return `x=${box.x.toFixed(1)} y=${box.y.toFixed(1)} w=${box.width.toFixed(1)} h=${box.height.toFixed(1)}`;
}

async function fontsLate(page: Page): Promise<() => number> {
  let held = 0;
  await page.route(/\.woff2$/, async (route: Route) => {
    held += 1;
    await sleep(FONTS_LATE_MS);
    await route.continue();
  });
  return () => held;
}

async function settledReading(page: Page, diagrams: number): Promise<FirstPaintWatch> {
  await expect
    .poll(
      async () => {
        const watch = await reading(page);
        return watch.diagramsDoneAt !== null && watch.diagrams.length === diagrams;
      },
      {
        message: "the Mermaid worker drew or refused each diagram, so their moves could be read",
        timeout: DRAWING_TIMEOUT_MS,
      }
    )
    .toBe(true);
  const drawn = await reading(page);
  const lastFirstFrame = Math.max(...Object.values(drawn.watched).map((watched) => watched.at));
  const settledAt = Math.max(
    lastFirstFrame + SETTLED_AFTER_LAST_FIRST_FRAME_MS,
    (drawn.diagramsDoneAt ?? 0) + SETTLED_AFTER_DRAWING_MS,
    LATE_READING_MS
  );
  const wait = settledAt - (await page.evaluate(() => performance.now()));
  if (wait > 0) await page.waitForTimeout(wait);
  return reading(page);
}

function movesOf(settled: FirstPaintWatch): { gone: string[]; moved: string[] } {
  const blocks = Object.entries(settled.watched);
  return {
    gone: blocks
      .filter(([, watched]) => watched.lastSeenAt < settled.lastFrameAt)
      .map(([key, watched]) => `${key}: last drawn at ${watched.lastSeenAt.toFixed(0)} ms`),
    moved: blocks
      .filter(([, watched]) => watched.farthest > MOVE_PX)
      .map(
        ([key, watched]) =>
          `${key}: first ${rounded(watched.box)} at ${watched.at.toFixed(0)} ms, then ${rounded(watched.farthestBox)} at ${watched.farthestAt.toFixed(0)} ms`
      ),
  };
}

function coveredByControl(page: Page): Promise<string[]> {
  return page.evaluate((editorRoot) => {
    const covered: string[] = [];
    const frames = document.querySelectorAll(`${editorRoot} .proof-mermaid-frame`);
    for (const [index, frame] of Array.from(frames).entries()) {
      const opener = frame.querySelector<HTMLElement>(".proof-mermaid-open");
      const preview = frame.querySelector<HTMLElement>(".proof-mermaid-preview");
      if (!opener || opener.hidden || !preview?.shadowRoot) continue;
      const shadow = preview.shadowRoot;
      const control = opener.getBoundingClientRect();
      const area = preview.getBoundingClientRect();
      if (
        control.left < area.right &&
        control.right > area.left &&
        control.top < area.bottom &&
        control.bottom > area.top
      ) {
        covered.push(`diagram ${index}: the control lies over the box's drawing area`);
      }
      const kept = preview.scrollTop;
      const farthest = preview.scrollHeight - preview.clientHeight;
      for (const scrolled of new Set([0, Math.round(farthest / 2), Math.max(0, farthest)])) {
        preview.scrollTop = scrolled;
        const box = opener.getBoundingClientRect();
        const room = preview.getBoundingClientRect();
        const parts = shadow.querySelectorAll(
          "text, tspan, span, p, rect, polygon, polyline, circle, ellipse, path, line"
        );
        let shown = 0;
        for (const part of parts) {
          const drawn = part.getBoundingClientRect();
          const rect = {
            bottom: Math.min(drawn.bottom, room.top + preview.clientTop + preview.clientHeight),
            left: Math.max(drawn.left, room.left + preview.clientLeft),
            right: Math.min(drawn.right, room.left + preview.clientLeft + preview.clientWidth),
            top: Math.max(drawn.top, room.top + preview.clientTop),
          };
          if (
            drawn.width <= 0 ||
            drawn.height <= 0 ||
            rect.right <= rect.left ||
            rect.bottom <= rect.top
          ) {
            continue;
          }
          shown += 1;
          if (
            rect.left < box.right &&
            rect.right > box.left &&
            rect.top < box.bottom &&
            rect.bottom > box.top
          ) {
            covered.push(
              `diagram ${index} scrolled ${scrolled}: ${part.tagName.toLowerCase()} "${(part.textContent ?? "").trim().slice(0, 30)}" shown at ${rect.left.toFixed(0)},${rect.top.toFixed(0)} under the control at ${box.left.toFixed(0)},${box.top.toFixed(0)}`
            );
          }
        }
        if (shown === 0) {
          covered.push(
            `diagram ${index} scrolled ${scrolled}: no part of the drawing shows in the box, so nothing was checked`
          );
        }
      }
      preview.scrollTop = kept;
    }
    return covered;
  }, EDITOR_ROOT);
}

function tableRoom(page: Page): Promise<{ given: boolean; needed: boolean }> {
  return page.evaluate((editorRoot) => {
    const editor = document.querySelector<HTMLElement>(editorRoot);
    return {
      given: editor?.querySelector('[style*="--proof-table-menu-inset"]') != null,
      needed:
        editor?.isContentEditable === true &&
        matchMedia("(width < 48rem) and (any-pointer: coarse)").matches,
    };
  }, EDITOR_ROOT);
}

async function atWidth(page: Page, width: number): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport");
  await page.setViewportSize({ height: viewport.height, width });
}

for (const width of WIDTHS) {
  for (const late of [false, true]) {
    // SLOW(>=2s): reads every frame of a real document load from its first block until the Mermaid worker has drawn or refused each diagram and the page has stood 10 s.
    test(`a spec document with Mermaid diagrams and a table moves none of its blocks after their first paint at ${width} px${late ? ", its fonts 3 s late" : ""} @webkit @phone`, async ({
      page,
    }, testInfo) => {
      test.setTimeout(120_000);
      await atWidth(page, width);
      const heldFonts = late ? await fontsLate(page) : () => 0;
      await watchFromLoad(page);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", spec: DOCUMENT, title: "Garden plan" });

      await page.goto(`/issues/${issue.key}/spec`);
      await expect(documentEditor(page)).toContainText("Closing words.");
      const settled = await settledReading(page, DIAGRAMS);
      const blocks = Object.entries(settled.watched);
      const { gone, moved } = movesOf(settled);
      const firstLoads = await page.evaluate(
        (name) =>
          (performance.getEntriesByName(name, "mark") as PerformanceMark[]).map(({ detail }) => {
            const load: FirstLoadRecord = detail;
            return { first_screen_ms: load.first_screen_ms, lcp_ms: load.lcp_ms, tab: load.tab };
          }),
        TIMING_MARK.firstLoad
      );
      await testInfo.attach("first paint", {
        body: JSON.stringify(
          {
            diagrams: settled.diagrams,
            diagramsDoneAtMs: settled.diagramsDoneAt,
            firstBlockAtMs: Math.min(...blocks.map(([, watched]) => watched.at)),
            firstFrames: blocks.map(
              ([key, watched]) => `${key}: ${rounded(watched.box)} at ${watched.at.toFixed(0)} ms`
            ),
            firstLoads,
            fontsHeld: heldFonts(),
            frames: settled.frames,
            gone,
            lastFirstFrameMs: Math.max(...blocks.map(([, watched]) => watched.at)),
            layoutShift: settled.layoutShift ? settled.shiftTotal : "not supported by this engine",
            moved,
            project: testInfo.project.name,
            readAtMs: settled.lastFrameAt,
            shifts: settled.shifts,
            view: "spec",
            watched: blocks.length,
            width,
          },
          null,
          1
        ),
        contentType: "application/json",
      });

      expect(
        blocks.length,
        "the editor's top-level blocks were read from their first frame"
      ).toBeGreaterThanOrEqual(FEWEST_BLOCKS);
      expect(
        blocks.filter(([key]) => key.includes("Mermaid source")),
        "every Mermaid block was read from its first frame"
      ).toHaveLength(DIAGRAMS);
      expect(
        blocks.some(([key]) => key.includes("PlantWater")),
        "the table was read from its first frame"
      ).toBe(true);
      if (late)
        expect(heldFonts(), "the page asked for a font, and it came late").toBeGreaterThan(0);
      expect(moved, "no block moved or changed its size after its first frame").toEqual([]);
      expect(gone, "no block was taken away after its first frame").toEqual([]);
      expect(
        settled.shifts.filter((shift) => shift.inEditor),
        "no layout shift came from the document's own blocks"
      ).toEqual([]);
      expect(
        settled.firstStates,
        "each diagram's box stood in the page before its drawing or refusal came"
      ).toEqual(Array.from({ length: DIAGRAMS }, () => "drawing"));
      const room = await tableRoom(page);
      if (testInfo.project.use.hasTouch === true && width < 768) {
        expect(
          room.needed,
          "a touch phone's spec document is editable, so its table needs the button's room"
        ).toBe(true);
      }
      expect(
        room.given,
        "a table leaves room for its Edit table button exactly where the button shows"
      ).toBe(room.needed);
      const [tall, small, wide, sequence, beds, crew, broken] = settled.diagrams;
      expect(tall?.drawn, "the tall diagram drew").toBe(true);
      expect(
        tall?.drawingHeight,
        "the tall diagram is taller than the room it was given, so it scrolls in it"
      ).toBeGreaterThan(tall?.previewHeight ?? Number.POSITIVE_INFINITY);
      expect(tall?.opener, "the tall diagram's control stands inside its box").toBe("inside");
      expect(sequence?.drawn, "the long sequence drew").toBe(true);
      expect(sequence?.opener, "the long sequence's control stands inside its box").toBe("inside");
      expect(beds?.drawn, "the wide and tall diagram drew").toBe(true);
      expect(beds?.opener, "the wide and tall diagram's control stands inside its box").toBe(
        "inside"
      );
      expect(crew?.drawn, "the sequence of nine drew").toBe(true);
      expect(crew?.opener, "the sequence of nine has its control inside its box").toBe("inside");
      expect(wide?.drawn, "the wide diagram drew").toBe(true);
      expect(small?.drawn, "the small diagram drew").toBe(true);
      expect(small?.opener, "a diagram that fits its box has no control").toBe("none");
      expect(broken?.refusal, "the broken diagram was refused in its room").toContain(
        "Unable to render Mermaid diagram"
      );
      expect(broken?.opener, "a refused diagram has no control").toBe("none");
      expect(
        await coveredByControl(page),
        "a control covers no part of its drawing, so the reader can see all of it"
      ).toEqual([]);
    });
  }

  // SLOW(>=2s): presses the control of a drawn diagram five ways and reads the row below in every frame for 2 s after each press.
  test(`a tall diagram opens to its full height and closes again only on the reader's press, by pointer, touch or keys, at ${width} px @webkit @phone`, async ({
    page,
  }, testInfo) => {
    test.setTimeout(120_000);
    await atWidth(page, width);
    await page.addInitScript((editorRoot) => {
      const record: DiagramPresses = { acts: [], moves: [], presses: [] };
      const { acts, moves, presses } = record;
      let inputAt = 0;
      window.diagramPresses = record;
      const onControl = (event: Event) =>
        event.target instanceof Element && event.target.closest(".proof-mermaid-open") !== null;
      for (const kind of ["pointerdown", "keydown"]) {
        document.addEventListener(
          kind,
          (event) => {
            if (!onControl(event)) return;
            inputAt = event.timeStamp;
            presses.push({ at: performance.now(), kind });
          },
          true
        );
      }
      document.addEventListener(
        "click",
        (event) => {
          if (!onControl(event) || !(event.target instanceof Element)) return;
          const box = event.target.closest(".proof-mermaid-frame");
          const before = box?.getBoundingClientRect().height ?? 0;
          const clickAt = event.timeStamp;
          const start = inputAt || clickAt;
          const answered = () =>
            requestAnimationFrame(() => {
              const height = box?.getBoundingClientRect().height ?? before;
              if (Math.abs(height - before) <= 0.5 && performance.now() - clickAt < 2_000) {
                answered();
                return;
              }
              setTimeout(() => {
                const now = performance.now();
                acts.push({ fromClick: now - clickAt, fromInput: now - start });
              });
            });
          answered();
        },
        true
      );
      const frame = () => {
        const root = document.querySelector(editorRoot);
        const below = Array.from(root?.children ?? []).find(
          (block) => block.textContent?.trim() === "Words below the tall diagram."
        );
        if (root && below) {
          const y = below.getBoundingClientRect().y - root.getBoundingClientRect().y;
          const last = moves.at(-1);
          if (last === undefined || Math.abs(last.y - y) > 0.5)
            moves.push({ at: performance.now(), y });
        }
        requestAnimationFrame(frame);
      };
      requestAnimationFrame(frame);
    }, EDITOR_ROOT);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: TALL_DOCUMENT, title: "Greenhouse" });
    await page.goto(`/issues/${issue.key}/spec`);
    const editor = documentEditor(page);
    const block = editor.locator(".proof-mermaid-block");
    const frame = block.locator(".proof-mermaid-frame");
    const control = frame.getByRole("button", { name: "Show whole diagram" });
    await expect(frame).toHaveAttribute("data-state", "drawn", { timeout: DRAWING_TIMEOUT_MS });
    await expect(control).toBeVisible();
    await expect(control).toHaveAttribute("aria-expanded", "false");
    const closedHeight = await frame.evaluate((element) => element.getBoundingClientRect().height);
    const blockCount = await editor.evaluate((element) => element.children.length);
    const source = await block.locator("pre code").textContent();
    await page.waitForTimeout(2_000);

    const touch = testInfo.project.use.hasTouch === true;
    const press = async (how: "pointer" | "Enter" | " ", expanded: boolean) => {
      const button = frame.locator("button.proof-mermaid-open");
      if (how === "pointer") {
        if (touch) await button.tap();
        else await button.click();
      } else {
        if (how === "Enter") {
          await editor.getByText("Opening words about the plot.").click();
          await page.keyboard.press("Control+M");
          await page.keyboard.press("Tab");
          await expect(
            button,
            "Control+M and Tab lead from the words above to the control"
          ).toBeFocused();
        }
        await page.keyboard.press(how);
      }
      await expect(button).toHaveAttribute("aria-expanded", String(expanded));
      await page.waitForTimeout(2_000);
      return frame.evaluate((element) => {
        const preview = element.querySelector<HTMLElement>(".proof-mermaid-preview");
        return {
          frame: element.getBoundingClientRect().height,
          hiddenBelow: (preview?.scrollHeight ?? 0) - (preview?.clientHeight ?? 0),
          label: element.querySelector(".proof-mermaid-open")?.textContent ?? "",
          open: element.hasAttribute("data-open"),
        };
      });
    };
    const opened = await press("pointer", true);
    const coveredOpened = await coveredByControl(page);
    const closed = await press("pointer", false);
    const openedByKey = await press("Enter", true);
    const closedByKey = await press(" ", false);
    const focused = await frame
      .locator("button.proof-mermaid-open")
      .evaluate((button) => document.activeElement === button && button.tabIndex === 0);
    const record = await page.evaluate(() => {
      const presses = window.diagramPresses;
      if (presses === undefined) throw new Error("the press record was not installed");
      return presses;
    });
    const [firstMove, ...laterMoves] = record.moves;
    const unprompted = laterMoves.filter(
      (move) =>
        !record.presses.some((pressed) => move.at >= pressed.at && move.at - pressed.at < 1_000)
    );
    await testInfo.attach("presses", {
      body: JSON.stringify(
        {
          closed,
          closedByKey,
          closedHeight,
          coveredOpened,
          opened,
          openedByKey,
          project: testInfo.project.name,
          record,
          touch,
          width,
        },
        null,
        1
      ),
      contentType: "application/json",
    });

    expect(opened.open, "a press opens the diagram").toBe(true);
    expect(opened.label).toBe("Show less");
    expect(opened.frame, "the opened box is taller than the closed one").toBeGreaterThan(
      closedHeight
    );
    expect(opened.hiddenBelow, "the opened box shows the whole drawing").toBeLessThanOrEqual(1);
    expect(coveredOpened, "the control of an opened box covers no part of its drawing").toEqual([]);
    expect(closed.open, "a second press closes it").toBe(false);
    expect(closed.frame, "the closed box has its first height again").toBeCloseTo(closedHeight, 0);
    expect(openedByKey.open, "Enter on the control opens it").toBe(true);
    expect(closedByKey.open, "Space on the control closes it").toBe(false);
    expect(closedByKey.label).toBe("Show whole diagram");
    expect(focused, "the control keeps the keyboard's focus and is in the Tab order").toBe(true);
    expect(
      await editor.evaluate((element) => element.children.length),
      "pressing the control changed no block of the document"
    ).toBe(blockCount);
    expect(await block.locator("pre code").textContent()).toBe(source);
    expect(firstMove, "the row below was read from its first frame").toBeDefined();
    expect(unprompted, "the row below moved only within 1 s after a press").toEqual([]);
    expect(laterMoves.length, "the row below moved on the presses").toBeGreaterThanOrEqual(4);
    expect(record.moves.at(-1)?.y, "the row below is back where it was first drawn").toBeCloseTo(
      firstMove?.y ?? Number.NaN,
      0
    );
    expect(record.acts, "each press was answered").toHaveLength(4);
    for (const act of record.acts) {
      expect(
        act.fromInput,
        `a press answered within ${ACT_MS} ms of the reader's pointer, touch or key`
      ).toBeLessThanOrEqual(ACT_MS);
    }
  });

  test(`a reader's press or selection inside a closed diagram moves neither the page nor any box, at ${width} px @webkit`, async ({
    page,
  }, testInfo) => {
    test.setTimeout(120_000);
    await atWidth(page, width);
    await watchFromLoad(page);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: DOCUMENT, title: "Garden plan" });
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Closing words.");
    await expect
      .poll(async () => (await reading(page)).diagramsDoneAt !== null, {
        message: "the Mermaid worker drew or refused each diagram",
        timeout: DRAWING_TIMEOUT_MS,
      })
      .toBe(true);
    const box = (scrollTop: number) =>
      page.evaluate(
        ({ editorRoot, index, scrollTop }) => {
          const preview = document.querySelectorAll<HTMLElement>(
            `${editorRoot} .proof-mermaid-preview`
          )[index];
          if (!preview) throw new Error("the long sequence has no box");
          preview.scrollTop = scrollTop;
          preview.scrollIntoView({ block: "center" });
        },
        { editorRoot: EDITOR_ROOT, index: SEQUENCE, scrollTop }
      );
    const word = (text: string) =>
      page.evaluate(
        ({ editorRoot, index, text }) => {
          const preview = document.querySelectorAll<HTMLElement>(
            `${editorRoot} .proof-mermaid-preview`
          )[index];
          const label = Array.from(preview?.shadowRoot?.querySelectorAll("text") ?? []).find(
            (element) => element.textContent?.trim() === text
          );
          const room = preview?.getBoundingClientRect();
          const rect = label?.getBoundingClientRect();
          if (!rect || !room || !preview) throw new Error(`the long sequence has no label ${text}`);
          return {
            bottom: rect.bottom,
            height: rect.height,
            left: rect.left,
            right: rect.right,
            roomBottom: room.top + preview.clientHeight,
            roomTop: room.top,
            scrollTop: preview.scrollTop,
            top: rect.top,
          };
        },
        { editorRoot: EDITOR_ROOT, index: SEQUENCE, text }
      );
    const stillWhile = async (act: () => Promise<void>) => {
      const seen = page.evaluate(
        (editorRoot) =>
          new Promise<string[]>((resolve) => {
            const states = new Set<string>();
            const read = () =>
              `page ${window.scrollX},${window.scrollY}; boxes ${Array.from(
                document.querySelectorAll<HTMLElement>(`${editorRoot} .proof-mermaid-preview`),
                (preview) => `${preview.scrollLeft},${preview.scrollTop}`
              ).join(" ")}`;
            const end = performance.now() + 1_000;
            const frame = () => {
              states.add(read());
              if (performance.now() < end) requestAnimationFrame(frame);
              else resolve([...states]);
            };
            frame();
          }),
        EDITOR_ROOT
      );
      await page.waitForTimeout(100);
      await act();
      const states = await seen;
      const chosen = await page.evaluate((editorRoot) => {
        const previews = Array.from(
          document.querySelectorAll<HTMLElement>(`${editorRoot} .proof-mermaid-preview`)
        );
        const shadowRoots = previews.flatMap((preview) =>
          preview.shadowRoot ? [preview.shadowRoot] : []
        );
        const range = document.getSelection()?.getComposedRanges({ shadowRoots })[0];
        if (!range) return { diagram: -1, text: "" };
        const live = document.createRange();
        live.setStart(range.startContainer, range.startOffset);
        live.setEnd(range.endContainer, range.endOffset);
        return {
          diagram: previews.findIndex((preview) =>
            preview.shadowRoot?.contains(range.endContainer)
          ),
          text: live.toString(),
        };
      }, EDITOR_ROOT);
      return { chosen, states };
    };

    await box(0);
    await page.waitForTimeout(300);
    const seen = await word("Tool 1");
    const inView = await stillWhile(() =>
      page.mouse.dblclick((seen.left + seen.right) / 2, (seen.top + seen.bottom) / 2)
    );

    const cut = await word("Tool 9");
    await box(cut.scrollTop + cut.bottom - cut.roomBottom - cut.height / 2);
    await page.waitForTimeout(300);
    const halfCut = await word("Tool 9");
    const atEdge = await stillWhile(() =>
      page.mouse.dblclick((halfCut.left + halfCut.right) / 2, halfCut.roomBottom - 3)
    );

    await box(0);
    await page.waitForTimeout(300);
    const from = await word("Fetch tool 2");
    const to = await word("Tool 3");
    const dragged = await stillWhile(async () => {
      await page.mouse.move(from.left + 1, (from.top + from.bottom) / 2);
      await page.mouse.down();
      await page.mouse.move(to.right - 1, (to.top + to.bottom) / 2, { steps: 8 });
      await page.mouse.up();
    });

    const hiddenWord = await word("Tool 1");
    await box(hiddenWord.scrollTop + hiddenWord.bottom - hiddenWord.roomTop + 40);
    await page.waitForTimeout(300);
    const handled = await stillWhile(() =>
      page.evaluate(
        ({ editorRoot, index }) => {
          const preview = document.querySelectorAll<HTMLElement>(
            `${editorRoot} .proof-mermaid-preview`
          )[index];
          const room = preview?.getBoundingClientRect();
          const labels = Array.from(preview?.shadowRoot?.querySelectorAll("text") ?? []);
          const from = labels.findIndex((element) => element.textContent?.trim() === "Tool 1");
          const shown = labels.slice(from + 1).find((element) => {
            const rect = element.getBoundingClientRect();
            return (
              preview !== undefined &&
              room !== undefined &&
              rect.height > 0 &&
              rect.top >= room.top + preview.clientTop &&
              rect.bottom <= room.top + preview.clientTop + preview.clientHeight &&
              rect.left >= room.left + preview.clientLeft &&
              rect.right <= room.left + preview.clientLeft + preview.clientWidth
            );
          });
          const start = labels[from]?.firstChild;
          const end = shown?.firstChild;
          if (from < 0 || !start || !end?.textContent) {
            throw new Error("the long sequence shows no label after Tool 1 in its box");
          }
          document.getSelection()?.setBaseAndExtent(start, 0, end, end.textContent.length);
        },
        { editorRoot: EDITOR_ROOT, index: SEQUENCE }
      )
    );
    const selectHidden = () =>
      page.evaluate(
        ({ editorRoot, index }) => {
          const preview = document.querySelectorAll<HTMLElement>(
            `${editorRoot} .proof-mermaid-preview`
          )[index];
          const labels = Array.from(preview?.shadowRoot?.querySelectorAll("text") ?? []);
          const from = labels.find((element) => element.textContent?.trim() === "Tool 3");
          const to = labels.find((element) => element.textContent?.trim() === "Tool 15");
          const start = from?.firstChild;
          const end = to?.firstChild;
          if (!start || !end?.textContent) throw new Error("the long sequence has no Tool 15");
          document.getSelection()?.setBaseAndExtent(start, 0, end, end.textContent.length);
        },
        { editorRoot: EDITOR_ROOT, index: SEQUENCE }
      );
    await box(0);
    await page.waitForTimeout(300);
    const handle = await word("Tool 3");
    const heldDrag = await stillWhile(async () => {
      await page.mouse.move((handle.left + handle.right) / 2, (handle.top + handle.bottom) / 2);
      await page.mouse.down();
      await selectHidden();
      await page.waitForTimeout(700);
      await page.mouse.up();
    });
    await box(0);
    await page.waitForTimeout(700);
    const keyed = await stillWhile(async () => {
      await page.keyboard.press("Control+A");
      await selectHidden();
    });
    const acts = { atEdge, dragged, handled, heldDrag, inView, keyed };
    const engine = page.context().browser()?.browserType().name();
    await testInfo.attach("own selection", {
      body: JSON.stringify({ acts, engine, project: testInfo.project.name, width }, null, 1),
      contentType: "application/json",
    });

    if (engine === "chromium") {
      expect(
        handled.chosen.diagram,
        "a selection begun on a word out of view and ended on one in view lies in the long sequence"
      ).toBe(SEQUENCE);
      expect(handled.chosen.text).not.toBe("");
      for (const [name, act] of Object.entries({ heldDrag, keyed })) {
        expect(
          act.chosen,
          `${name}: the reader's selection ended on a word out of view in the long sequence's drawing`
        ).toMatchObject({ diagram: SEQUENCE });
        expect(act.chosen.text).toContain("Tool 15");
      }
    }
    for (const [name, act] of Object.entries(acts)) {
      expect(act.states, `${name}: neither the page nor any box moved`).toHaveLength(1);
    }
  });

  test(`the browser's find shows words inside and below the diagrams, a closed box scrolling to its word, at ${width} px @webkit`, async ({
    page,
  }, testInfo) => {
    test.setTimeout(120_000);
    await atWidth(page, width);
    await watchFromLoad(page);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: DOCUMENT, title: "Garden plan" });
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Closing words.");
    await expect
      .poll(async () => (await reading(page)).diagramsDoneAt !== null, {
        message: "the Mermaid worker drew or refused each diagram",
        timeout: DRAWING_TIMEOUT_MS,
      })
      .toBe(true);
    const finds: FindReading[] = [];
    for (const word of [
      "Words below the tall diagram.",
      "Tool 15",
      "Words below the beds.",
      "Bench 99",
    ]) {
      const chosen = await page.evaluate(
        ({ editorRoot, text }): FoundWord => {
          window.scrollTo(0, 0);
          const previews = Array.from(
            document.querySelectorAll<HTMLElement>(`${editorRoot} .proof-mermaid-preview`)
          );
          for (const preview of previews) preview.scrollTop = 0;
          document.getSelection()?.removeAllRanges();
          const drawn = previews.flatMap((preview) =>
            Array.from(preview.shadowRoot?.querySelectorAll("text") ?? [])
              .filter((label) => label.textContent?.trim() === text)
              .map((label) => ({ label, preview }))
          )[0];
          const hiddenBefore =
            drawn === undefined
              ? null
              : (() => {
                  const rect = drawn.label.getBoundingClientRect();
                  const room = drawn.preview.getBoundingClientRect();
                  const top = room.top + drawn.preview.clientTop;
                  const left = room.left + drawn.preview.clientLeft;
                  return (
                    rect.bottom <= top ||
                    rect.top >= top + drawn.preview.clientHeight ||
                    rect.right <= left ||
                    rect.left >= left + drawn.preview.clientWidth
                  );
                })();
          const found = window.find?.(text, true) ?? "none";
          const shadowRoots = previews.flatMap((preview) =>
            preview.shadowRoot ? [preview.shadowRoot] : []
          );
          const range = document.getSelection()?.getComposedRanges({ shadowRoots })[0];
          if (range === undefined) {
            window.foundRange = undefined;
            return { diagram: -1, found, hiddenBefore, inSource: false, selected: "", text };
          }
          const live = document.createRange();
          live.setStart(range.startContainer, range.startOffset);
          live.setEnd(range.endContainer, range.endOffset);
          window.foundRange = live;
          return {
            diagram: previews.findIndex((preview) =>
              preview.shadowRoot?.contains(range.startContainer)
            ),
            found,
            hiddenBefore,
            inSource:
              range.startContainer.parentElement?.closest(".proof-mermaid-block pre code") != null,
            selected: live.toString(),
            text,
          };
        },
        { editorRoot: EDITOR_ROOT, text: word }
      );
      await page.waitForTimeout(500);
      const shown = await page.evaluate(
        ({ diagram, editorRoot }) => {
          const rect = window.foundRange?.getBoundingClientRect();
          const preview = document.querySelectorAll<HTMLElement>(
            `${editorRoot} .proof-mermaid-preview`
          )[diagram];
          const room = preview?.getBoundingClientRect();
          return {
            bottom: rect?.bottom ?? null,
            inRoom:
              room === undefined ||
              (rect !== undefined &&
                rect.top >= room.top - 1 &&
                rect.bottom <= room.bottom + 1 &&
                rect.left >= room.left - 1 &&
                rect.right <= room.right + 1),
            inViewport:
              rect !== undefined &&
              rect.height > 0 &&
              rect.top >= -1 &&
              rect.bottom <= window.innerHeight + 1 &&
              rect.left >= -1 &&
              rect.right <= window.innerWidth + 1,
            innerHeight: window.innerHeight,
            pageY: window.scrollY,
            top: rect?.top ?? null,
          };
        },
        { diagram: chosen.diagram, editorRoot: EDITOR_ROOT }
      );
      finds.push({ ...chosen, ...shown });
    }
    await testInfo.attach("find", {
      body: JSON.stringify({ finds, project: testInfo.project.name, width }, null, 1),
      contentType: "application/json",
    });

    const [below, inside, belowBeds, absent] = finds;
    expect(below?.found, "the browser's find is there to use").toBe(true);
    expect(below?.inViewport, "find shows the words below the tall diagram").toBe(true);
    expect(inside?.found, "find finds a word that a diagram draws").toBe(true);
    expect(inside?.selected).toBe("Tool 15");
    expect(
      inside?.hiddenBefore,
      "the word lay outside its closed box's visible room before the find"
    ).toBe(true);
    if (page.context().browser()?.browserType().name() === "chromium") {
      expect(
        inside?.diagram,
        "Chromium's find chooses the word in the long sequence's drawing"
      ).toBe(SEQUENCE);
    }
    expect(
      inside?.diagram === SEQUENCE || inside?.inSource === true,
      "find chose the word in the long sequence's drawing or, in an engine whose find skips the drawing, in its Mermaid source"
    ).toBe(true);
    expect(inside?.inViewport, "find brings the word into the window").toBe(true);
    if (inside?.diagram === SEQUENCE) {
      expect(inside.inRoom, "a closed box scrolls to show the word find chose").toBe(true);
    }
    expect(belowBeds?.inViewport, "find shows the words below the wide and tall diagram").toBe(
      true
    );
    expect(absent?.found, "find finds no word the document does not hold").toBe(false);
  });

  // SLOW(>=2s): opens a block link below four diagrams and reads the target in every frame until the page has stood 10 s.
  test(`a block link below the diagrams lands on its block once and the block stays there at ${width} px @webkit`, async ({
    page,
  }, testInfo) => {
    test.setTimeout(120_000);
    await atWidth(page, width);
    const target = "Words below the long sequence.";
    await watchFromLoad(page, { relative: true, target });
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: DOCUMENT, title: "Garden plan" });
    const id = await blockId(issue.primary_artifact_id, target);

    await page.goto(`/issues/${issue.key}/spec#b-${id}`);
    const paragraph = documentEditor(page).getByText(target, { exact: true });
    await expect(paragraph).toBeInViewport({ timeout: DRAWING_TIMEOUT_MS });
    const settled = await settledReading(page, DIAGRAMS);
    const { gone, moved } = movesOf(settled);
    const viewport = page.viewportSize();
    const height = viewport?.height ?? 0;
    const landed = settled.targetTops.findIndex(
      (moment) => moment.value >= 0 && moment.value < height
    );
    const afterLanding = landed < 0 ? [] : settled.targetTops.slice(landed + 1);
    await testInfo.attach("block link", {
      body: JSON.stringify(
        {
          gone,
          height,
          moved,
          project: testInfo.project.name,
          targetTops: settled.targetTops,
          width,
        },
        null,
        1
      ),
      contentType: "application/json",
    });

    expect(landed, "the block came into view").toBeGreaterThanOrEqual(0);
    expect(afterLanding, "the block did not move after it came into view").toEqual([]);
    await expect(paragraph).toBeInViewport();
    expect(moved, "no block moved in the document after its first frame").toEqual([]);
    expect(gone, "no block was taken away after its first frame").toEqual([]);
  });
}

test("a reader's click or double-click on a diagram's words, then typing, Enter, Backspace, Delete, a cut or a paste, changes no text, while the same acts in a paragraph do, at 1440 px @webkit", async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  await atWidth(page, 1440);
  await installEditorHandles(page);
  await watchFromLoad(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: DOCUMENT, title: "Garden plan" });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  await expect(editor).toContainText("Closing words.");
  await expect
    .poll(async () => (await reading(page)).diagramsDoneAt !== null, {
      message: "the Mermaid worker drew or refused each diagram",
      timeout: DRAWING_TIMEOUT_MS,
    })
    .toBe(true);
  const paragraph = editor.getByText("Words below the wide diagram.", { exact: true });
  const onDrawing = () =>
    page.evaluate(
      ({ editorRoot, index }) => {
        const preview = document.querySelectorAll<HTMLElement>(
          `${editorRoot} .proof-mermaid-preview`
        )[index];
        if (!preview) throw new Error("the long sequence has no box");
        preview.scrollTop = 0;
        preview.scrollIntoView({ block: "center" });
        const label = Array.from(preview.shadowRoot?.querySelectorAll("text") ?? []).find(
          (element) => element.textContent?.trim() === "Tool 1"
        );
        const rect = label?.getBoundingClientRect();
        if (!rect || rect.height === 0) throw new Error("the long sequence shows no Tool 1");
        const x = rect.left + rect.width / 2;
        const y = rect.top + rect.height / 2;
        return { onPreview: document.elementFromPoint(x, y) === preview, x, y };
      },
      { editorRoot: EDITOR_ROOT, index: SEQUENCE }
    );
  const acts: [string, () => Promise<void>][] = [
    ["typing", () => page.keyboard.type("Ink")],
    ["Enter", () => page.keyboard.press("Enter")],
    ["Backspace", () => page.keyboard.press("Backspace")],
    ["Delete", () => page.keyboard.press("Delete")],
    ["a cut", () => page.keyboard.press("ControlOrMeta+x")],
    ["a paste", () => page.keyboard.press("ControlOrMeta+v")],
  ];
  await paragraph.dblclick();
  await page.keyboard.press("ControlOrMeta+c");
  const before = (await editorDocument(editor)).markdown;
  const onWords: { act: string; changed: boolean; onPreview: boolean }[] = [];
  for (const [act, keys] of acts) {
    await paragraph.click();
    const point = await onDrawing();
    if (act === "a cut") await page.mouse.dblclick(point.x, point.y);
    else await page.mouse.click(point.x, point.y);
    await keys();
    await page.waitForTimeout(300);
    const after = (await editorDocument(editor)).markdown;
    onWords.push({ act, changed: after !== before, onPreview: point.onPreview });
  }
  const closing = editor.locator(":scope > p").last();
  const inParagraph: { act: string; changed: boolean }[] = [];
  for (const [act, keys] of acts) {
    const start = (await editorDocument(editor)).markdown;
    if (act === "a cut") await closing.dblclick();
    else await closing.click();
    await keys();
    await page.waitForTimeout(300);
    inParagraph.push({ act, changed: (await editorDocument(editor)).markdown !== start });
  }
  await testInfo.attach("acts on a drawing's words", {
    body: JSON.stringify({ inParagraph, onWords, project: testInfo.project.name }, null, 1),
    contentType: "application/json",
  });

  for (const { act, onPreview } of onWords) {
    expect(onPreview, `${act}: the press lands on the long sequence's drawing`).toBe(true);
  }
  expect(
    inParagraph.filter(({ changed }) => !changed).map(({ act }) => act),
    "each act changes a paragraph it is made in"
  ).toEqual([]);
  expect(
    onWords.filter(({ changed }) => changed).map(({ act }) => act),
    "no act after a press on a drawing's words changes the text"
  ).toEqual([]);
});
