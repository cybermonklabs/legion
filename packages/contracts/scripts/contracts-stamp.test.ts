import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { listingDigest, mergeListings, readStampOf } from "./contracts-stamp";

const scratch = temporaryDirectories("contracts-stamp-");

/** A tree with a directory `pkg` that holds a file and a subdirectory with a file of its own. */
function nestedTree(): string {
  const root = scratch();
  mkdirSync(join(root, "pkg/static"), { recursive: true });
  writeFileSync(join(root, "pkg/pkg.go"), "package pkg\n");
  writeFileSync(join(root, "pkg/static/a.txt"), "a\n");
  return root;
}

// One directory can reach the stamp twice: as a Go package's own directory (one level) and as a
// go:embed directory of a package above it (every level). The stamp records it once, every level
// down, whichever order the two come in, so a file added below it is still seen.
describe("readStampOf", () => {
  for (const order of ["one level first", "every level first"] as const) {
    test(`records a directory listed twice once, every level down (${order})`, () => {
      const root = nestedTree();
      const twice = [
        { dir: "pkg", recursive: false },
        { dir: "pkg", recursive: true },
      ];
      const stamp = readStampOf(
        root,
        [],
        order === "one level first" ? twice : twice.reverse(),
        []
      );
      expect(stamp.listings).toEqual({
        pkg: { recursive: true, sha256: listingDigest(root, "pkg", true) },
      });
    });
  }

  test("records the listings in the order of their directories", () => {
    const root = nestedTree();
    const stamp = readStampOf(
      root,
      [],
      [
        { dir: "pkg/static", recursive: false },
        { dir: "pkg", recursive: false },
      ],
      []
    );
    expect(Object.keys(stamp.listings)).toEqual(["pkg", "pkg/static"]);
  });

  test("records absent resolution names without reading unrelated directory entries", () => {
    const root = nestedTree();
    const names = ["pkg.ts", "tsconfig.json"];
    const before = listingDigest(root, "pkg", false, names);
    writeFileSync(join(root, "pkg/README.md"), "not a resolution input\n");
    expect(listingDigest(root, "pkg", false, names)).toBe(before);
    writeFileSync(join(root, "pkg/tsconfig.json"), "{}\n");
    expect(listingDigest(root, "pkg", false, names)).not.toBe(before);
  });

  test("merges selected names and never narrows a complete or recursive listing", () => {
    const selected = { dir: "pkg", recursive: false, names: ["pkg.ts"] };
    const other = { dir: "pkg", recursive: false, names: ["tsconfig.json"] };
    expect(mergeListings([selected, other])).toEqual([
      { dir: "pkg", recursive: false, names: ["pkg.ts", "tsconfig.json"] },
    ]);
    for (const complete of [
      { dir: "pkg", recursive: false },
      { dir: "pkg", recursive: true },
    ]) {
      expect(mergeListings([selected, complete])).toEqual([complete]);
      expect(mergeListings([complete, selected])).toEqual([complete]);
    }
  });
});
