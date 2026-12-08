import { describe, expect, test } from "bun:test";
import { inputFileCount, relativeSource } from "@legion/design/checks/design-app";
import { stylesheetSources } from "@legion/design/checks/stylesheet-sources";
import { checkThemeTokens, tokenInventory } from "@legion/design/checks/theme-tokens";
import { designApp } from "../../scripts/design-app";

const {
  files: SCANNED_FILES,
  hits: ALL_HITS,
  printCount,
  report,
  cssColourHits,
  cssReport,
  groupBy,
} = tokenInventory(designApp);
const STYLES_CSS_PATH = designApp.stylesheet;

// ------------------------------------------------------------------------------------------
// The inventory rows.
// ------------------------------------------------------------------------------------------

describe("the web app's source holds no dark: variant and no literal colour", () => {
  test("scans every non-test .ts and .tsx file under web/src", async () => {
    const appFiles = inputFileCount(designApp, SCANNED_FILES);
    console.log(
      `non-test .ts and .tsx files scanned under web/src: ${appFiles}; shared: ${SCANNED_FILES.length - appFiles}`
    );
    // A collapsed scan would let every row below pass while covering nothing.
    expect(appFiles).toBeGreaterThan(500);
    expect(await checkThemeTokens(designApp)).toEqual([]);
    expect(SCANNED_FILES.map((path) => relativeSource(designApp, path))).toContain(
      "theme/classes.ts"
    );
  });

  test("no dark: variant in any non-test web/src file", () => {
    printCount("dark", "in non-test web/src files", ALL_HITS.dark);
    expect(report("dark", ALL_HITS.dark)).toEqual([]);
  });

  test("no literal colour value in any non-test web/src file outside palette.ts and css-colors.ts", () => {
    printCount(
      "literal",
      "in non-test web/src files outside theme/palette.ts and theme/css-colors.ts",
      ALL_HITS.literal
    );
    expect(report("literal", ALL_HITS.literal)).toEqual([]);
  });

  test("no literal colour in styles.css outside @theme and dark :root token declarations", () => {
    const hits = cssColourHits(
      stylesheetSources(STYLES_CSS_PATH)
        .map(({ text }) => text)
        .join("\n")
    );
    const selectors = [...groupBy(hits, ({ selector }) => selector)].map(
      ([selector, inRule]) => `\n  ${selector}: ${inRule.length}`
    );
    console.log(
      `literal colour values on styles.css declarations that are no token: ${hits.length}${selectors.join("")}`
    );
    expect(cssReport(hits)).toEqual([]);
  });

  test("no Tailwind palette or literal colour utility in classes.ts or shell-classes.ts", () => {
    printCount("palette", "in theme/classes.ts and theme/shell-classes.ts", ALL_HITS.palette);
    expect(report("palette", ALL_HITS.palette)).toEqual([]);
  });
});
