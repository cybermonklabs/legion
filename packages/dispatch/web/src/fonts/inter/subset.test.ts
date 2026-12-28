import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "@legion/design/checks";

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
  const face = fontFaces(
    readFileSync(join(import.meta.dir, "..", "..", "styles.css"), "utf8")
  ).find((faceDeclarations) => faceDeclarations.get("font-family") === '"Dispatch Inter"');
  if (face === undefined) {
    throw new Error('styles.css has no @font-face rule whose font-family is "Dispatch Inter"');
  }
  const range = face.get("unicode-range");
  if (!range) {
    throw new Error('the "Dispatch Inter" @font-face rule in styles.css has no unicode-range');
  }
  const [faceEntries, scriptEntries] = [range, subsetScriptValue("UNICODES")].map((list) =>
    list.split(",").map((entry) => entry.trim().toUpperCase())
  );
  expect(faceEntries).toEqual(scriptEntries);
});
