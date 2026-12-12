import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { checkFontSourceHash } from "../../src/checks/font-hash";
import { packageApp } from "./package-app";

const scratch = temporaryDirectories("design-source-font");

test("the imported source font face resolves to the pinned subset", () => {
  expect(checkFontSourceHash(packageApp)).toEqual([]);
});

test("an additional source font face with wrong bytes reports its asset and hash", () => {
  const root = scratch();
  const file = join(root, "wrong.woff2");
  const stylesheet = join(root, "style.css");
  writeFileSync(file, "wrong subset bytes");
  writeFileSync(
    stylesheet,
    '@font-face { font-family: Dispatch Inter; src: url(./wrong.woff2) format("woff2"); }'
  );
  expect(checkFontSourceHash({ ...packageApp, stylesheet })).toContainEqual({
    file,
    message: expect.stringMatching(/wrong\.woff2.*SHA-256/),
  });
});
