/** @stack real on the one page: an issue whose spec holds five Mermaid diagrams and a table and
 *  marks no requirement, a parent whose Verification document is the same and whose child holds a
 *  check, and an issue with a spec, a Verification document, a plan and a comment, all written
 *  through the API; Chromium's layout shifts and element paints are read from the first frame */

import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  getIssueResults,
} from "./api";
import { specBlockRef } from "./issue-layout-seed-text";
import { viewportAt } from "./issue-page";
import { expect, type Page, test } from "./test";

const PROJECT = "CORE";

const WIDTHS = [1440, 800, 390] as const;

const NOTE_MOVE_LIMIT_PX = 4;

const DIAGRAMS = 5;

const DRAWING_TIMEOUT_MS = 30_000;

const SETTLED_AFTER_DRAWING_MS = 1_500;

const EARLIEST_READING_MS = 6_000;

const FIRST_LOAD_WAIT_MS = 12_000;

const SECOND_LOAD_WAIT_MS = 2_000;

const FIRST_LOAD = "dispatch.first-load";

const ACTIVE_PANEL = '[role="tabpanel"]:not([hidden])';

const DIAGRAM = (index: number) =>
  ["```mermaid", "graph TD", `  A${index}[Seed] --> B${index}[Sprout]`, "```"].join("\n");

const DOCUMENT = [
  "# Garden plan",
  "",
  "Opening words about the plot.",
  "",
  ...[1, 2, 3, 4, 5].flatMap((index) => [
    `## Bed ${index}`,
    "",
    `Words about bed ${index} and what grows in it.`,
    "",
    DIAGRAM(index),
    "",
  ]),
  "| Plant | Water |",
  "| --- | --- |",
  "| Basil | Daily |",
  "| Sage | Weekly |",
  "",
  "Closing words.",
  "",
].join("\n");

const NOTE_VIEWS = [
  {
    name: "Spec",
    note: "Requirements empty state",
    notes: ['[aria-label="Requirements empty state"]'],
    path: "spec",
  },
  {
    name: "Verification",
    note: "Verification checks empty state",
    notes: ['[aria-label="Verification checks empty state"]', '[data-testid="verification-child"]'],
    path: "verification",
  },
] as const;

const CHILD_CHECK_WORDS = "The child's own check passes.";

type SourcePlace = "document" | "note" | "page";

interface Moved {
  readonly at: number;
  readonly sources: readonly { readonly place: SourcePlace; readonly words: string }[];
  readonly value: number;
}

interface NoteTrack {
  first: number;
  firstAt: number;
  last: number;
  most: number;
}

interface ShiftWatch {
  readonly notes: Record<string, NoteTrack>;
  readonly shifts: Moved[];
  readonly supported: boolean;
  drawn: number;
  drawnAt: number | null;
}

interface Paint {
  readonly at: number;
  readonly identifier: string;
  readonly inPanel: boolean;
  readonly words: string;
}

declare global {
  interface Window {
    firstFrameShifts?: ShiftWatch;
    firstFramePaints?: Paint[];
  }
}

async function watchShifts(page: Page, notes: readonly string[]): Promise<void> {
  await page.addInitScript(
    ({ activePanel, diagrams, notes }) => {
      const watch: ShiftWatch = {
        drawn: 0,
        drawnAt: null,
        notes: {},
        shifts: [],
        supported: PerformanceObserver.supportedEntryTypes?.includes("layout-shift") ?? false,
      };
      window.firstFrameShifts = watch;
      const placeOf = (node: Node | null | undefined): SourcePlace => {
        const panel = document.querySelector(activePanel);
        if (!(node instanceof Element) || panel === null || !panel.contains(node)) return "page";
        const article = panel.querySelector('article[aria-label="Document"]');
        if (article === null) return "note";
        if (article.contains(node) || node.contains(article)) return "document";
        return article.compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING
          ? "note"
          : "page";
      };
      const wordsOf = (node: Node | null | undefined): string => {
        if (!(node instanceof Element)) return String(node?.nodeName ?? "a removed node");
        const label = node.getAttribute("aria-label") ?? node.getAttribute("data-testid") ?? "";
        const words = (node.textContent ?? "").replace(/\s+/g, " ").slice(0, 40);
        return `${node.tagName.toLowerCase()}${label === "" ? "" : `[${label}]`} "${words}"`;
      };
      if (watch.supported) {
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries() as (PerformanceEntry & {
            hadRecentInput: boolean;
            sources?: { node?: Node | null }[];
            value: number;
          })[]) {
            if (entry.hadRecentInput) continue;
            watch.shifts.push({
              at: entry.startTime,
              sources: (entry.sources ?? []).map((source) => ({
                place: placeOf(source.node),
                words: wordsOf(source.node),
              })),
              value: entry.value,
            });
          }
        }).observe({ buffered: true, type: "layout-shift" });
      }
      const frame = () => {
        const panel = document.querySelector(activePanel);
        const article = panel?.querySelector('article[aria-label="Document"]');
        if (panel != null && article != null) {
          const top = article.getBoundingClientRect().top;
          for (const selector of notes) {
            const note = panel.querySelector(selector);
            if (!(note instanceof HTMLElement) || note.offsetHeight === 0) continue;
            const offset = note.getBoundingClientRect().top - top;
            const seen = watch.notes[selector];
            if (seen === undefined) {
              watch.notes[selector] = {
                first: offset,
                firstAt: performance.now(),
                last: offset,
                most: 0,
              };
            } else {
              seen.last = offset;
              seen.most = Math.max(seen.most, Math.abs(offset - seen.first));
            }
          }
        }
        const drawn = Array.from(
          document.querySelectorAll(`${activePanel} .proof-mermaid-preview`)
        ).filter(
          (preview) =>
            preview instanceof HTMLElement &&
            !preview.hidden &&
            preview.shadowRoot?.querySelector("svg") != null
        ).length;
        if (drawn !== watch.drawn) {
          watch.drawn = drawn;
          if (drawn >= diagrams && watch.drawnAt === null) watch.drawnAt = performance.now();
        }
        requestAnimationFrame(frame);
      };
      requestAnimationFrame(frame);
    },
    { activePanel: ACTIVE_PANEL, diagrams: DIAGRAMS, notes }
  );
}

function readShifts(page: Page): Promise<ShiftWatch> {
  return page.evaluate(() => {
    const watch = window.firstFrameShifts;
    if (watch === undefined) throw new Error("the layout-shift watch was not installed");
    return JSON.parse(JSON.stringify(watch)) as ShiftWatch;
  });
}

async function seedNotes(view: (typeof NOTE_VIEWS)[number]): Promise<string> {
  await createProject({ key: PROJECT, name: "Core" });
  if (view.path === "spec") {
    return (
      await createIssue({ force: true, project: PROJECT, spec: DOCUMENT, title: "Garden plan" })
    ).key;
  }
  const { key } = await createIssue({ force: true, project: PROJECT, title: "Garden plan" });
  await createIssueArtifact(key, { content: DOCUMENT, name: "verification.md" });
  const child = await createIssue({
    force: true,
    parent: key,
    project: PROJECT,
    spec: ":::requirement{#r-own}\nThe child's own statement.\n:::\n",
    title: "A child with a check",
  });
  await createIssueArtifact(child.key, {
    content:
      "How the child is proved.\n\n" +
      `:::check{#c-own serves="${specBlockRef(child.key, "r-own")}" surface="cli" run="bun test"` +
      ` when="before_merge"}\n${CHILD_CHECK_WORDS}\n:::\n`,
    name: "verification.md",
  });
  await expect
    .poll(async () => ((await getIssueResults(child.key)).checks ?? []).length, {
      message: `${child.key}'s results read does not list its one check`,
    })
    .toBe(1);
  return key;
}

function placed(shift: Moved): string {
  return `${shift.value.toFixed(3)} at ${shift.at.toFixed(0)} ms from ${shift.sources
    .map((source) => `${source.place} ${source.words}`)
    .join(", ")}`;
}

for (const view of NOTE_VIEWS) {
  for (const width of WIDTHS) {
    // SLOW(>=2s): a document of five Mermaid diagrams seeded, loaded, and read until every diagram has drawn and the page has stood still.
    test(`the notes below a ${view.name} document move nothing when the document arrives, on the one page at ${width} px`, async ({
      page,
    }, testInfo) => {
      test.setTimeout(60_000);
      await page.setViewportSize(viewportAt(width));
      await watchShifts(page, view.notes);
      const key = await seedNotes(view);

      await page.goto(`/issues/${key}/${view.path}?conversation=tree&issue_page=new`);
      const panel = page.locator(`#issue-${view.path}-panel`);
      await expect(panel.getByRole("textbox", { name: "Document editor" })).toContainText(
        "Closing words."
      );
      await expect(
        panel.getByRole("region", { name: view.note }),
        `the ${view.name} view's note is drawn below its document`
      ).toBeVisible();
      if (view.path === "verification") {
        await expect(
          panel.getByTestId("verification-child"),
          "the child's checks are drawn below the Verification document"
        ).toContainText(CHILD_CHECK_WORDS);
      }
      await expect
        .poll(async () => (await readShifts(page)).drawnAt, {
          message: `the ${DIAGRAMS} Mermaid diagrams drew, so the moves they cause could be read`,
          timeout: DRAWING_TIMEOUT_MS,
        })
        .not.toBeNull();
      const drawn = await readShifts(page);
      const readAt = Math.max((drawn.drawnAt ?? 0) + SETTLED_AFTER_DRAWING_MS, EARLIEST_READING_MS);
      const wait = readAt - (await page.evaluate(() => performance.now()));
      if (wait > 0) await page.waitForTimeout(wait);
      const settled = await readShifts(page);

      const tracked = (selector: string): string => {
        const note = settled.notes[selector];
        return note === undefined
          ? `${selector} never drawn`
          : `${selector} first drawn at ${note.firstAt.toFixed(0)} ms ${note.first.toFixed(0)} px below the document's top, last ${note.last.toFixed(0)} px, moved up to ${note.most.toFixed(0)} px; the diagrams drew at ${settled.drawnAt?.toFixed(0)} ms`;
      };
      await testInfo.attach("note places", {
        body: JSON.stringify(
          {
            drawnAt: settled.drawnAt,
            notes: settled.notes,
            shifts: settled.shifts.map(placed),
            view: view.name,
            width,
          },
          null,
          1
        ),
        contentType: "application/json",
      });
      for (const selector of view.notes) {
        expect(
          settled.notes[selector]?.most ?? Number.POSITIVE_INFINITY,
          `the ${view.name} document pushes a note below it at ${width} px: ${tracked(selector)}`
        ).toBeLessThanOrEqual(NOTE_MOVE_LIMIT_PX);
      }
    });
  }
}

const FIRST_LOAD_VIEWS = [
  "dashboard",
  "conversation",
  "spec",
  "verification",
  "plan",
  "decisions",
  "threads",
  "artifacts",
] as const;

interface FirstLoad {
  readonly ended: unknown;
  readonly first_screen_missing: unknown;
  readonly first_screen_ms: unknown;
  readonly first_screen_readable: unknown;
  readonly tab: unknown;
}

async function watchPaints(page: Page): Promise<void> {
  await page.addInitScript((activePanel) => {
    const paints: Paint[] = [];
    window.firstFramePaints = paints;
    if (!PerformanceObserver.supportedEntryTypes?.includes("element")) return;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as (PerformanceEntry & {
        element?: Element | null;
        identifier?: string;
        loadTime?: number;
        renderTime?: number;
      })[]) {
        const element = entry.element ?? null;
        paints.push({
          at: entry.renderTime || entry.loadTime || entry.startTime,
          identifier: entry.identifier ?? "",
          inPanel: element?.closest(activePanel) != null,
          words: (element?.textContent ?? "").replace(/\s+/g, " ").slice(0, 30),
        });
      }
    }).observe({ buffered: true, type: "element" });
  }, ACTIVE_PANEL);
}

function readLoads(page: Page): Promise<{ loads: FirstLoad[]; paints: Paint[]; panel: string }> {
  return page.evaluate(
    ({ activePanel, name }) => {
      const loads = performance.getEntriesByName(name).map((mark) => {
        const detail = (mark as PerformanceMark).detail as Record<string, unknown>;
        return {
          ended: detail.ended,
          first_screen_missing: detail.first_screen_missing,
          first_screen_ms: detail.first_screen_ms,
          first_screen_readable: detail.first_screen_readable,
          tab: detail.tab,
        };
      });
      const shown = document.querySelector<HTMLElement>(activePanel);
      const marked = Array.from(shown?.querySelectorAll("[elementtiming]") ?? [])
        .slice(0, 6)
        .map((element) => {
          const box = element.getBoundingClientRect();
          const words = (element.textContent ?? "").replace(/\s+/g, " ").slice(0, 30);
          return `${element.tagName.toLowerCase()}[${element.getAttribute("elementtiming")}] ${box.width.toFixed(0)}x${box.height.toFixed(0)} opacity ${getComputedStyle(element).opacity} "${words}"`;
        });
      const words = (shown?.innerText ?? "").replace(/\s+/g, " ").slice(0, 160);
      const panel =
        shown === null
          ? "no view is shown"
          : `view ${shown.id}: marked ${marked.length === 0 ? "nothing" : marked.join("; ")}; words "${words}"`;
      return { loads, paints: window.firstFramePaints ?? [], panel };
    },
    { activePanel: ACTIVE_PANEL, name: FIRST_LOAD }
  );
}

async function seedWholeIssue(): Promise<string> {
  await createProject({ key: PROJECT, name: "Core" });
  const { key } = await createIssue({
    force: true,
    project: PROJECT,
    spec: ":::requirement{#r-own}\nThe page records its first load.\n:::\n",
    title: "A page that records its first load",
  });
  await createIssueArtifact(key, {
    content:
      "How the issue is proved.\n\n" +
      `:::check{#c-own serves="${specBlockRef(key, "r-own")}" surface="cli" run="bun test"` +
      ' when="before_merge"}\nThe first load is recorded.\n:::\n',
    name: "verification.md",
  });
  await createIssueArtifact(key, {
    content: `The plan.\n\n:::plan_task{#t1 serves="${specBlockRef(key, "r-own")}"}\nRecord the first load.\n:::\n`,
    name: "plan.md",
  });
  await createComment(key, { body: "A first word about the first load." });
  return key;
}

function painted(paints: readonly Paint[]): string {
  return paints
    .map(
      (paint) =>
        `${paint.identifier} ${paint.inPanel ? "in the view" : "outside the view"} at ${paint.at.toFixed(0)} ms "${paint.words}"`
    )
    .join("; ");
}

for (const view of FIRST_LOAD_VIEWS) {
  // SLOW(>=2s): an issue with three documents and a comment seeded, and one load read until its reads have been quiet for the first-load record.
  test(`the one page records one first load of its ${view} view, with the time its first screen was drawn`, async ({
    page,
  }, testInfo) => {
    test.setTimeout(60_000);
    await watchPaints(page);
    const key = await seedWholeIssue();

    await page.goto(`/issues/${key}/${view}?conversation=tree&issue_page=new`);
    await expect(page.locator(`#issue-${view}-panel`)).toBeVisible();
    await page
      .waitForFunction((name) => performance.getEntriesByName(name).length > 0, FIRST_LOAD, {
        timeout: FIRST_LOAD_WAIT_MS,
      })
      .then(
        () => undefined,
        () => undefined
      );
    await page.waitForTimeout(SECOND_LOAD_WAIT_MS);
    const { loads, paints, panel } = await readLoads(page);
    await testInfo.attach("first loads", {
      body: JSON.stringify({ loads, paints, panel, view }, null, 1),
      contentType: "application/json",
    });
    expect(
      loads,
      `the ${view} view records one first load; the marked paints were: ${painted(paints)}; ${panel}`
    ).toHaveLength(1);
    const [load] = loads;
    expect(
      load,
      `the ${view} view's first load; the marked paints were: ${painted(paints)}; ${panel}`
    ).toMatchObject({
      ended: "settled",
      first_screen_missing: false,
      tab: view,
    });
    if (load?.first_screen_readable === true) {
      expect(
        typeof load.first_screen_ms,
        "the first load holds the time its first screen was drawn"
      ).toBe("number");
    }
  });
}
