import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { checkFontHash, resolveBuiltFont } from "../../src/checks/font-hash";
import { subsetScriptValue } from "../../src/fonts/subset-script";

const scratch = temporaryDirectories("design-font-hash");
const fixtures = join(import.meta.dir, "../fixtures");
const font = join(import.meta.dir, "../../fonts/inter/InterVariable-subset.woff2");
const cssPath = "assets/index-BHv44JZn.css";
const fontPath = "assets/InterVariable-subset-B97wJtk1.woff2";
function built(bytes?: Uint8Array): string {
  const root = scratch();
  mkdirSync(join(root, "assets"));
  copyFileSync(join(fixtures, "built-font-index.html"), join(root, "index.html"));
  copyFileSync(join(fixtures, "built-font-face.css"), join(root, cssPath));
  if (bytes !== undefined) writeFileSync(join(root, fontPath), bytes);
  return root;
}

test("a file of the subset's bytes passes, and one byte changed fails", () => {
  const bytes = readFileSync(font);
  expect(checkFontHash({ file: font })).toEqual({
    file: font,
    sha256: subsetScriptValue("SUBSET_SHA256"),
  });
  const changed = Uint8Array.from(bytes);
  changed[changed.length - 1] = (changed[changed.length - 1] ?? 0) ^ 1;
  const wrong = join(scratch(), "changed.woff2");
  writeFileSync(wrong, changed);
  expect(() => checkFontHash({ file: wrong })).toThrow(
    /changed\.woff2.*SHA-256|SHA-256.*changed\.woff2/s
  );
});

test("the captured built Dispatch Inter face resolves to the expected woff2", () => {
  const root = built(readFileSync(font));
  expect(resolveBuiltFont(root)).toBe(join(root, fontPath));
  expect(checkFontHash({ built: root })).toEqual({
    file: join(root, fontPath),
    sha256: subsetScriptValue("SUBSET_SHA256"),
  });
});

test("a built app whose CSS names missing or wrong woff2 bytes fails", () => {
  const missing = built();
  expect(() => checkFontHash({ built: missing })).toThrow("InterVariable-subset-B97wJtk1.woff2");
  const wrong = built(new TextEncoder().encode("not the subset"));
  expect(() => checkFontHash({ built: wrong })).toThrow(
    /InterVariable-subset-B97wJtk1\.woff2.*SHA-256|SHA-256.*InterVariable-subset-B97wJtk1\.woff2/s
  );
});

test("built stylesheet and font URLs keep local path resolution with encoded names, queries and fragments", () => {
  const root = scratch();
  mkdirSync(join(root, "assets"));
  const stylesheet = join(root, "assets/face theme.css");
  const asset = join(root, "assets/font subset.woff2");
  copyFileSync(font, asset);
  writeFileSync(
    join(root, "index.html"),
    '<link rel="stylesheet" href="/assets/face%20theme.css?v=1#theme">'
  );
  for (const url of ["./font%20subset.woff2?v=1#face", "/assets/font%20subset.woff2?v=1#face"]) {
    writeFileSync(stylesheet, `@font-face{font-family:Dispatch Inter;src:url("${url}")}`);
    expect(resolveBuiltFont(root)).toBe(asset);
    expect(checkFontHash({ built: root })).toEqual({
      file: asset,
      sha256: subsetScriptValue("SUBSET_SHA256"),
    });
  }
});
