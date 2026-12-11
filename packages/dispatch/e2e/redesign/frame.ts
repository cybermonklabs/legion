import { expect } from "@playwright/test";
import { settledValue } from "../settled";
import {
  assertUniqueRendererIds,
  nodeRow,
  openView,
  recordInput,
  requireCapability,
  root,
  row,
  wholeText,
  words,
} from "./page";
import { type Scenario, type ScenarioCase, VIEWS, type View } from "./scenario-types";

type FrameWordsTarget = { applicable: true; id: string } | { applicable: false; reason: string };

async function frameReading(page: Parameters<Scenario>[0], view: View, target: FrameWordsTarget) {
  const id = target.applicable ? target.id : null;
  const nodeWords = id === null ? null : words(row(page, id));
  if (nodeWords !== null) {
    await expect(nodeWords, `${view} node ${id} draws its own words`).toBeVisible();
  }
  return settledValue("allocated body frame", async () => {
    const geometry = await page.evaluate(() => {
      const rect = (element: Element | null) => {
        if (element === null) return null;
        const { x, y, width, height } = element.getBoundingClientRect();
        return { x, y, width, height };
      };
      return {
        window: { width: innerWidth, height: innerHeight },
        frame: rect(document.querySelector('[data-testid="issue-column"]')),
        contents: rect(document.querySelector('[data-testid="issue-contents"]')),
        details: rect(document.querySelector('[data-testid="desktop-margin-shell"]:not([hidden])')),
        fontSize: getComputedStyle(document.documentElement).fontSize,
        threadPlacement:
          document.querySelector("[data-margin-item]")?.closest("[data-node-row]") === null
            ? "side"
            : "inline",
      };
    });
    return { ...geometry, words: nodeWords === null ? null : await nodeWords.boundingBox() };
  });
}

export const bf01: Scenario = async (page, source) => {
  await requireCapability(page, source, 12);
  const fixture = await source.load("plan");
  const comment = fixture.comments[0];
  const statement = fixture.statements[0];
  const decision = fixture.decisions[0];
  const task = fixture.plan?.tasks[0];
  if (task === undefined) throw new Error("equal-frame fixture has no stored plan task");
  if (comment === undefined || statement === undefined || decision === undefined) {
    throw new Error("equal-frame fixture needs a comment, statement and decision");
  }
  const targets: Readonly<Record<View, FrameWordsTarget>> = {
    conversation: { applicable: true, id: comment.id },
    spec: { applicable: true, id: statement.id },
    verification: { applicable: true, id: statement.id },
    plan: { applicable: true, id: task.id },
    decisions: { applicable: true, id: decision.id },
    graph: { applicable: true, id: statement.id },
    documents: {
      applicable: false,
      reason: "Documents draws resource entries, not node rows with node words.",
    },
  };
  for (const view of VIEWS) {
    const target = targets[view];
    await page.setViewportSize({ width: 1280, height: 900 });
    await openView(page, fixture, view);
    if (!target.applicable) {
      await expect(
        root(page)
          .locator("[data-documents-view]")
          .getByRole("link", { name: fixture.resource.name, exact: true })
      ).toBeVisible();
      await expect(root(page).getByRole("button", { name: "Retry", exact: true })).toHaveCount(0);
    }
    const wide = await frameReading(page, view, target);
    await page.setViewportSize({ width: 928, height: 900 });
    let narrow = await frameReading(page, view, target);
    if (wide.frame === null || narrow.frame === null)
      throw new Error("equal-frame pair has no allocated body frame");
    const adjusted = Math.round(928 + wide.frame.width - narrow.frame.width);
    if (adjusted !== 928) {
      await page.setViewportSize({ width: adjusted, height: 900 });
      narrow = await frameReading(page, view, target);
    }
    await source.record(`equal-frame-${view}`, { wide, narrow, adjusted, words: target });
    expect(wide.fontSize).toBe("16px");
    expect(narrow.fontSize).toBe("16px");
    expect(Math.abs((wide.frame?.width ?? 0) - (narrow.frame?.width ?? 0))).toBeLessThanOrEqual(1);
    expect(
      wide.contents?.width ?? null,
      "equal allocated frames keep the same Contents layout"
    ).toEqual(narrow.contents?.width ?? null);
    expect(
      wide.threadPlacement,
      "equal allocated frames keep the same thread placement across the window gate"
    ).toEqual(narrow.threadPlacement);
    if (target.applicable) {
      if (wide.words === null) throw new Error(`${view} node ${target.id} has no wide words box`);
      if (narrow.words === null) {
        throw new Error(`${view} node ${target.id} has no narrow words box`);
      }
      expect(
        Math.abs(wide.words.width - narrow.words.width),
        `${view} node ${target.id} keeps its words width at equal allocated frames`
      ).toBeLessThanOrEqual(1);
    }
  }
};

export const bf02: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  for (const view of VIEWS.filter((view) => view !== "documents")) {
    await openView(page, fixture, view);
    if (source.surface.width === 390) {
      await expect(root(page).getByRole("button", { name: "Outline", exact: true })).toBeVisible();
      await expect(page.getByTestId("issue-contents")).toHaveCount(0);
    } else {
      const contents = page.getByTestId("issue-contents");
      await expect(contents, "Contents stays beside each outline view").toBeVisible();
      const box = await contents.boundingBox();
      expect(box?.width).toBeGreaterThanOrEqual(240);
      expect(box?.width).toBeLessThanOrEqual(260);
    }
  }
};

export const bf03: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("resize fixture has no long statement");
  assertUniqueRendererIds(fixture.statements);
  for (const view of ["spec", "verification", "graph"] as const) {
    await openView(page, fixture, view);
    for (const width of [1440, 390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
      await wholeText(words(nodeRow(page, statement)), statement.words);
    }
  }
};

export const bf04: Scenario = async (page, source) => {
  await requireCapability(page, source, 12);
  const fixture = await source.load("ordinary");
  for (const view of VIEWS) {
    await openView(page, fixture, view);
    await recordInput(page, source);
    const overflowing = await page.evaluate(() =>
      [...document.querySelectorAll("[data-issue-page] *")]
        .filter((element) => {
          if (element.closest("pre, [data-permitted-scroller]")) return false;
          const rect = element.getBoundingClientRect();
          return (
            rect.width > 0 &&
            getComputedStyle(element).visibility !== "hidden" &&
            (rect.left < -1 || rect.right > innerWidth + 1)
          );
        })
        .map((element) => ({
          tag: element.tagName,
          text: element.textContent?.slice(0, 80),
          right: element.getBoundingClientRect().right,
        }))
    );
    expect(overflowing, `${view} contains its horizontal layout`).toEqual([]);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(
      source.surface.width
    );
  }
};

export const frameCases: readonly ScenarioCase[] = [
  { id: "BF-01", run: bf01, base: "pending capability row 12" },
  { id: "BF-02", run: bf02, base: "fails on Contents beside every outline view" },
  { id: "BF-03", run: bf03, base: "fails on whole text through frame changes" },
  { id: "BF-04", run: bf04, base: "pending capability row 12" },
];
