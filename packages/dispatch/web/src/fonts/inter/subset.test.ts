import { expect, test } from "bun:test";
import { dispatchInterUnicodeRange } from "./subset-script";

test("the subsetter gets the Dispatch Inter face's ranges, not its fallback's", () => {
  const css = `
    @font-face { font-family: "Inter fallback"; unicode-range: U+0041; }
    /* @font-face { font-family: "Dispatch Inter"; unicode-range: U+0042; } */
    @font-face {
      font-family: "Dispatch Inter";
      src: url("embedded;face.woff2");
      unicode-range:
        U+0000-00FF, U+20AC,
        U+2190-21FF;
    }
  `;
  expect(dispatchInterUnicodeRange(css)).toBe("U+0000-00FF,U+20AC,U+2190-21FF");
});

test("refuses to regenerate a font without a Dispatch Inter unicode-range", () => {
  expect(() => dispatchInterUnicodeRange('@font-face { font-family: "Inter fallback"; }')).toThrow(
    "The stylesheet has no Dispatch Inter face"
  );
  expect(() => dispatchInterUnicodeRange("@font-face { font-family: 'Dispatch Inter'; }")).toThrow(
    "The Dispatch Inter face has no unicode-range"
  );
});
