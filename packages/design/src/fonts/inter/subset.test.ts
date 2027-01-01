import { expect, test } from "bun:test";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "../../../checks";

import { dispatchInterUnicodeRange } from "./subset-script";

function fontFaces(css: string): Map<string, string>[] {
  return topLevelBlocks(withoutComments(css))
    .filter(({ prelude }) => prelude === "@font-face")
    .map(
      ({ body }) =>
        new Map(ruleDeclarations(body).map(({ property, value }) => [property, value] as const))
    );
}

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

test("a face is read past a ; or a } inside a string or a url", () => {
  const faces = fontFaces(
    '/* { */ @font-face { font-family: "Odd;}"; src: url(data:font/woff2;base64,AAAA) format("woff2"), url("a;b.woff2"); unicode-range: U+0000-00FF; } @font-face { font-family: "Plain"; unicode-range: U+0100 }'
  );
  expect(faces.map((face) => face.get("font-family"))).toEqual(['"Odd;}"', '"Plain"']);
  expect(faces[0]?.get("src")).toBe(
    'url(data:font/woff2;base64,AAAA) format("woff2"), url("a;b.woff2")'
  );
  expect(faces[0]?.get("unicode-range")).toBe("U+0000-00FF");
  expect(faces[1]?.get("unicode-range")).toBe("U+0100");
});
