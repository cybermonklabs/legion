import { readFileSync } from "node:fs";
import { createIssue, createProject } from "./api";
import { documentEditor } from "./editor";
import { expect, type Page, test } from "./test";

const EDITOR_ROOT =
  '[role="tabpanel"]:not([hidden]) [role="textbox"][aria-label="Document editor"]';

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

const LOAD_DOCUMENT = [
  "# Garden plan",
  "",
  "Opening words about the plot.",
  "",
  "```mermaid",
  "flowchart TD",
  ...Array.from({ length: 18 }, (_, index) => `  N${index}[Bench ${index}] --> N${index + 1}`),
  "```",
  "",
  "Words below the tall diagram.",
  "",
  "- North bed",
  "  - Carrots",
  "- South bed",
  "",
  "| Plant | Water |",
  "| --- | --- |",
  "| Basil | Daily |",
  "| Sage | Weekly |",
  "",
  "```mermaid",
  "graph TD",
  "  A[Seed] --> B[Sprout]",
  "```",
  "",
  "```mermaid",
  "flowchart LR",
  ...Array.from({ length: 21 }, (_, index) => `  W${index}[Bed ${index}] --> W${index + 1}`),
  "```",
  "",
  "```mermaid",
  "sequenceDiagram",
  ...Array.from({ length: 16 }, (_, index) =>
    index % 2 === 0 ? `  Gardener->>Shed: Fetch tool ${index}` : `  Shed-->>Gardener: Tool ${index}`
  ),
  "```",
  "",
  "```mermaid",
  "flowchart TD",
  ...Array.from({ length: 8 }, (_, bed) =>
    Array.from(
      { length: 5 },
      (_, row) => `  G${bed}_${row}[Bed ${bed} row ${row}] --> G${bed}_${row + 1}`
    )
  ).flat(),
  "```",
  "",
  "```mermaid",
  "sequenceDiagram",
  ...CREW.map((name) => `  participant ${name}`),
  ...CREW.slice(1).map((name, index) => `  ${CREW[index]}->>${name}: Pass the rake ${index}`),
  "```",
  "",
  "```mermaid",
  "graph TD",
  "  A -->",
  "```",
  "",
  "Closing words.",
  "",
].join("\n");

interface Probe {
  acts: number[];
  cls: number;
  firstBlockAt: number | null;
  longTasks: { duration: number; start: number }[];
  sourceActs: number[];
}

declare global {
  interface Window {
    r43Probe?: Probe;
  }
}

function oneMinuteLoad(): number {
  return Number(readFileSync("/proc/loadavg", "utf8").split(" ")[0]);
}

function emit(record: Record<string, unknown>, loadAtStart: number): void {
  console.log(`ZZPROBE ${JSON.stringify({ ...record, loadAtEnd: oneMinuteLoad(), loadAtStart })}`);
}

async function drawn(page: Page, count: number): Promise<void> {
  await expect
    .poll(
      () =>
        documentEditor(page)
          .locator(".proof-mermaid-preview")
          .evaluateAll((all) => all.filter((p) => p.shadowRoot?.querySelector("svg")).length),
      { timeout: 90_000 }
    )
    .toBe(count);
}

for (const [width, rate] of [
  [1440, 2],
  [390, 4],
] as const) {
  for (let load = 1; load <= 11; load += 1) {
    test(`zz r43 slowed ${rate}x at ${width} px, load ${load}`, async ({
      page,
      browserName,
    }, testInfo) => {
      test.skip(browserName !== "chromium", "CPU slowing needs Chromium's DevTools protocol");
      test.setTimeout(240_000);
      const loadAtStart = oneMinuteLoad();
      await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
      await page.addInitScript((editorRoot) => {
        const probe: Probe = {
          acts: [],
          cls: 0,
          firstBlockAt: null,
          longTasks: [],
          sourceActs: [],
        };
        window.r43Probe = probe;
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            probe.longTasks.push({ duration: entry.duration, start: entry.startTime });
          }
        }).observe({ buffered: true, type: "longtask" });
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries() as (PerformanceEntry & {
            hadRecentInput: boolean;
            value: number;
          })[]) {
            if (!entry.hadRecentInput) probe.cls += entry.value;
          }
        }).observe({ buffered: true, type: "layout-shift" });
        document.addEventListener("click", (event) => {
          if (!(event.target instanceof Element)) return;
          const into = event.target.closest(".proof-mermaid-open")
            ? probe.acts
            : event.target.closest(".proof-mermaid-source-summary")
              ? probe.sourceActs
              : null;
          if (into === null) return;
          const clickAt = event.timeStamp;
          requestAnimationFrame(() => setTimeout(() => into.push(performance.now() - clickAt)));
        });
        const frame = () => {
          if (document.querySelector(editorRoot)?.firstElementChild) {
            probe.firstBlockAt = performance.now();
            return;
          }
          requestAnimationFrame(frame);
        };
        requestAnimationFrame(frame);
      }, EDITOR_ROOT);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({
        project: "CORE",
        spec: LOAD_DOCUMENT,
        title: "Garden plan",
      });
      const cpu = await page.context().newCDPSession(page);
      await cpu.send("Emulation.setCPUThrottlingRate", { rate });
      try {
        await page.goto(`/issues/${issue.key}/spec`);
        const editor = documentEditor(page);
        await expect(editor).toContainText("Closing words.", { timeout: 60_000 });
        await drawn(page, 6);
        await expect
          .poll(
            () => page.evaluate(() => performance.getEntriesByName("dispatch.first-load").length),
            {
              timeout: 60_000,
            }
          )
          .toBeGreaterThan(0);
        await page.waitForTimeout(2_000);
        const clsBeforeActs = await page.evaluate(() => window.r43Probe?.cls ?? null);
        const summary = editor.locator(".proof-mermaid-source-summary").first();
        for (let index = 0; index < 2; index += 1) {
          await summary.click();
          await page.waitForTimeout(1_500);
        }
        const control = editor.locator("button.proof-mermaid-open").first();
        const hasControl = (await control.count()) > 0 && (await control.isVisible());
        if (hasControl) {
          for (let index = 0; index < 2; index += 1) {
            await control.click();
            await page.waitForTimeout(1_500);
          }
        }
        const reading = await page.evaluate(() => {
          const mark = performance.getEntriesByName("dispatch.first-load")[0] as
            | PerformanceMark
            | undefined;
          const detail = (mark?.detail ?? {}) as Record<string, unknown>;
          return {
            firstScreenMs: detail.first_screen_ms,
            lcpMs: detail.lcp_ms,
            probe: structuredClone(window.r43Probe),
          };
        });
        const firstBlockAt = reading.probe?.firstBlockAt ?? 0;
        const afterFirstDraw = (reading.probe?.longTasks ?? []).filter(
          (task) => task.start + task.duration > firstBlockAt
        );
        emit(
          {
            acts: reading.probe?.acts ?? [],
            cls: clsBeforeActs,
            firstBlockAt,
            firstScreenMs: reading.firstScreenMs,
            hasControl,
            kind: "r43",
            lcpMs: reading.lcpMs,
            load,
            longestAfterFirstDraw: Math.max(0, ...afterFirstDraw.map((task) => task.duration)),
            project: testInfo.project.name,
            rate,
            sourceActs: reading.probe?.sourceActs ?? [],
            tasksAfterFirstDraw: afterFirstDraw.map((task) => Math.round(task.duration)),
            width,
          },
          loadAtStart
        );
      } finally {
        await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
        await cpu.detach();
      }
    });
  }
}
