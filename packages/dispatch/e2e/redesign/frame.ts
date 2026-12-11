import { expect } from "@playwright/test";
import { settledValue } from "../settled";
import { openView, recordInput, requireCapability, root, row, wholeText, words } from "./page";
import { type Scenario, type ScenarioCase, VIEWS } from "./scenario-types";

async function frameReading(page: Parameters<Scenario>[0]) {
  return settledValue("allocated body frame", () =>
    page.evaluate(() => {
      const rect = (element: Element | null) => {
        if (element === null) return null;
        const { x, y, width, height } = element.getBoundingClientRect();
        return { x, y, width, height };
      };
      const firstWords = document.querySelector("[data-issue-page] [data-node-words]");
      return {
        window: { width: innerWidth, height: innerHeight },
        frame: rect(document.querySelector('[data-testid="issue-column"]')),
        contents: rect(document.querySelector('[data-testid="issue-contents"]')),
        details: rect(document.querySelector('[data-testid="desktop-margin-shell"]:not([hidden])')),
        words: rect(firstWords),
        fontSize: getComputedStyle(document.documentElement).fontSize,
        threadPlacement:
          document.querySelector("[data-margin-item]")?.closest("[data-node-row]") === null
            ? "side"
            : "inline",
      };
    })
  );
}

export const bf01: Scenario = async (page, source) => {
  await requireCapability(page, source, 12);
  const fixture = await source.load("ordinary");
  for (const view of VIEWS) {
    await page.setViewportSize({ width: 1280, height: 900 });
    await openView(page, fixture, view);
    const wide = await frameReading(page);
    await page.setViewportSize({ width: 928, height: 900 });
    let narrow = await frameReading(page);
    if (wide.frame === null || narrow.frame === null)
      throw new Error("equal-frame pair has no allocated body frame");
    const adjusted = Math.round(928 + wide.frame.width - narrow.frame.width);
    if (adjusted !== 928) {
      await page.setViewportSize({ width: adjusted, height: 900 });
      narrow = await frameReading(page);
    }
    await source.record(`equal-frame-${view}`, { wide, narrow, adjusted });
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
    if (wide.words && narrow.words)
      expect(Math.abs(wide.words.width - narrow.words.width)).toBeLessThanOrEqual(1);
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
  for (const view of ["spec", "verification", "graph"] as const) {
    await openView(page, fixture, view);
    for (const width of [1440, 390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
      await wholeText(words(row(page, statement.id)), statement.words);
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
