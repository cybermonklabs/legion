import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "../../../checks";

import { subsetScriptValue } from "./subset-script";

function fontFaces(css: string): Map<string, string>[] {
  return topLevelBlocks(withoutComments(css))
    .filter(({ prelude }) => prelude === "@font-face")
    .map(
      ({ body }) =>
        new Map(ruleDeclarations(body).map(({ property, value }) => [property, value] as const))
    );
}

test("subset.sh cuts the characters the face's unicode-range names", () => {
  const face = fontFaces(readFileSync(join(import.meta.dir, "..", "..", "theme.css"), "utf8")).find(
    (faceDeclarations) => faceDeclarations.get("font-family") === '"Dispatch Inter"'
  );
  if (face === undefined) {
    throw new Error('theme.css has no @font-face rule whose font-family is "Dispatch Inter"');
  }
  const range = face.get("unicode-range");
  if (!range) {
    throw new Error('the "Dispatch Inter" @font-face rule in theme.css has no unicode-range');
  }
  const [faceEntries, scriptEntries] = [range, subsetScriptValue("UNICODES")].map((list) =>
    list.split(",").map((entry) => entry.trim().toUpperCase())
  );
  expect(faceEntries).toEqual(scriptEntries);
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
