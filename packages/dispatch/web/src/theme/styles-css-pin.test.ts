import { describe, expect, test } from "bun:test";
import { checkStylesPin, stylePins, unpinned } from "@legion/design/checks/styles-pin";
import { oklchToSrgb8 } from "@legion/design/theme/contrast";
import { designApp } from "../../scripts/design-app";

const { stylesCss, colorUses, annotations, swatchByName } = await stylePins(designApp);

test("every color literal in the file carries a swatch-name annotation", () => {
  expect(unpinned(colorUses)).toEqual([]);
});

test("every swatch comment in styles.css belongs to a detected colour", () => {
  // Count independently of the declaration scanner, which could skip a pin silently.
  const written = [
    ...stylesCss.matchAll(/;[ \t]*\/\*\s*([\w-]+)(?:\s+at\s+[\d.]+%\s+alpha)?\s*\*\//g),
  ]
    .map((match) => match[1])
    .filter((name) => swatchByName.has(name));
  expect(written.length).toBeGreaterThan(0);
  expect(colorUses.flatMap(({ annotation }) => (annotation === null ? [] : [annotation]))).toEqual(
    written
  );
});

describe("every annotated styles.css color literal matches its named palette swatch exactly", () => {
  test.each(annotations.map((annotation) => [annotation.swatchName, annotation] as const))(
    "%s",
    (swatchName, { actual }) => {
      const swatch = swatchByName.get(swatchName);
      if (swatch === undefined) {
        throw new Error(`styles.css names swatch "${swatchName}", which palette.ts doesn't export`);
      }
      expect(actual).toEqual(oklchToSrgb8(swatch.oklch));
    }
  );
});
test("the stylesheet passes the portable pin", async () => {
  expect(await checkStylesPin(designApp)).toEqual([]);
});
