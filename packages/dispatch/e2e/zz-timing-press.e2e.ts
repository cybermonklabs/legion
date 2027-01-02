import { readFileSync } from "node:fs";
import { createIssue, createProject } from "./api";
import { documentEditor } from "./editor";
import { expect, type Page, test } from "./test";

const EDITOR_ROOT =
  '[role="tabpanel"]:not([hidden]) [role="textbox"][aria-label="Document editor"]';

const PRESS_DOCUMENT = [
  "# Greenhouse",
  "",
  "Opening words about the plot.",
  "",
  "```mermaid",
  "flowchart TD",
  ...Array.from({ length: 18 }, (_, index) => `  N${index}[Bench ${index}] --> N${index + 1}`),
  "```",
  "",
  "Words between the diagrams.",
  "",
  "```mermaid",
  "flowchart LR",
  ...Array.from({ length: 54 }, (_, index) => `  L${index}[Row ${index}] --> L${index + 1}`),
  "```",
  "",
  "Closing words.",
  "",
].join("\n");

interface Act {
  firstFrame: number;
  fromClick: number;
  kind: string;
  moved: number;
  order: number;
  target: string;
}

declare global {
  interface Window {
    timingPressActs?: Act[];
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

for (const width of [1440, 390]) {
  test(`zz press instrument at ${width} px @webkit`, async ({ page }, testInfo) => {
    test.setTimeout(240_000);
    const loadAtStart = oneMinuteLoad();
    await page.setViewportSize({ height: 900, width });
    await page.addInitScript((editorRoot) => {
      const acts: Act[] = [];
      let clicks = 0;
      window.timingPressActs = acts;
      document.addEventListener(
        "click",
        (event) => {
          const target = event.target instanceof Element ? event.target : null;
          const control = target?.closest(".proof-mermaid-open, .proof-mermaid-source-summary");
          if (!control) return;
          const closing = Array.from(document.querySelector(editorRoot)?.children ?? []).find(
            (block) => block.textContent?.trim() === "Closing words."
          );
          const before = closing?.getBoundingClientRect().top ?? 0;
          const clickAt = event.timeStamp;
          const order = clicks;
          clicks += 1;
          let firstFrame = Number.NaN;
          const answered = () =>
            requestAnimationFrame(() => {
              if (Number.isNaN(firstFrame)) firstFrame = performance.now() - clickAt;
              const top = closing?.getBoundingClientRect().top ?? before;
              if (Math.abs(top - before) <= 0.5 && performance.now() - clickAt < 2_000) {
                answered();
                return;
              }
              setTimeout(() => {
                acts.push({
                  firstFrame,
                  fromClick: performance.now() - clickAt,
                  kind: event.detail === 0 ? "key" : "mouse",
                  moved: Math.round(top - before),
                  order,
                  target: control.classList.contains("proof-mermaid-open")
                    ? "control"
                    : "source toggle",
                });
              });
            });
          answered();
        },
        true
      );
    }, EDITOR_ROOT);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: PRESS_DOCUMENT, title: "Greenhouse" });
    await page.goto(`/issues/${issue.key}/spec`);
    const editor = documentEditor(page);
    await expect(editor).toContainText("Closing words.", { timeout: 60_000 });
    await drawn(page, 2);
    await page.waitForTimeout(2_000);
    const control = editor
      .locator(".proof-mermaid-block")
      .nth(0)
      .locator("button.proof-mermaid-open");
    const toggle = editor
      .locator(".proof-mermaid-block")
      .nth(1)
      .locator(".proof-mermaid-source-summary");
    const hasControl = (await control.count()) > 0 && (await control.isVisible());
    for (let round = 0; round < 6; round += 1) {
      const targets = [
        ["control", control],
        ["source toggle", toggle],
      ] as const;
      for (const [name, target] of round % 2 === 0 ? targets : [...targets].reverse()) {
        if (name === "control" && !hasControl) continue;
        for (let press = 0; press < 2; press += 1) {
          await target.click();
          await page.waitForTimeout(1_200);
        }
        for (let press = 0; press < 2; press += 1) {
          await target.focus();
          await page.keyboard.press("Enter");
          await page.waitForTimeout(1_200);
        }
      }
    }
    const acts = await page.evaluate(() => window.timingPressActs ?? []);
    emit({ acts, hasControl, kind: "press", project: testInfo.project.name, width }, loadAtStart);
    expect(
      acts.filter((act) => act.moved === 0),
      "each press moved the row below, so each time was read to the frame that showed it"
    ).toEqual([]);
  });
}
