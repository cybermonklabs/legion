import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { DETAILS_STAGING_ATTRIBUTE } from "./details-leaves";

/** The rules of `styles.css` whose selector starts at the staging mark, in source order. */
function stagingRules(): { readonly selector: string; readonly declarations: string }[] {
  const css = readFileSync(join(import.meta.dir, "..", "..", "styles.css"), "utf8");
  return [...css.matchAll(/^(\[data-details-staging[^{]*)\{([^}]*)\}/gm)].map((rule) => ({
    declarations: rule[2] ?? "",
    selector: (rule[1] ?? "").replace(/\s+/g, " ").trim(),
  }));
}

/** The value the last staging rule that selects `element` gives `property`, as the cascade of
 *  rules of one specificity order gives it, or undefined where none gives one. */
function declared(element: Element, property: string): string | undefined {
  let value: string | undefined;
  for (const rule of stagingRules()) {
    if (!element.matches(rule.selector)) continue;
    const found = new RegExp(`(?:^|;)\\s*${property}:\\s*([^;]+)`).exec(rule.declarations);
    if (found?.[1] !== undefined) value = found[1].trim();
  }
  return value;
}

test("a Development row off screen is skipped once the rows reveal, and every row draws once Details is whole", () => {
  // The markup `PropertySection` draws for Development, inside the panel the mark is on.
  document.body.innerHTML = `<div ${DETAILS_STAGING_ATTRIBUTE}=""><section data-margin-section="development"><h2><button type="button">Development</button></h2><div><div data-row="status"></div><div data-row="blocks"></div></div></section></div>`;
  try {
    const panel = document.querySelector(`[${DETAILS_STAGING_ATTRIBUTE}]`);
    const rows = document.querySelector('[data-margin-section="development"] > div');
    const row = rows?.lastElementChild;
    if (!panel || !rows || !row) throw new Error("the fixture draws no Development rows");
    expect(declared(rows, "content-visibility"), "the acknowledgment drew the rows").toBe("hidden");
    panel.setAttribute(DETAILS_STAGING_ATTRIBUTE, "rows");
    expect(declared(rows, "content-visibility"), "the revealed rows stayed hidden").toBeUndefined();
    expect(declared(row, "content-visibility"), "a revealed row is drawn on screen or off it").toBe(
      "auto"
    );
    expect(declared(row, "contain-intrinsic-block-size")).toMatch(/^auto \d+px$/);
    panel.removeAttribute(DETAILS_STAGING_ATTRIBUTE);
    expect(
      declared(row, "content-visibility"),
      "a whole Details still skips a row"
    ).toBeUndefined();
  } finally {
    document.body.innerHTML = "";
  }
});
