import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { expandGlob, isGlob } from "./contracts-register";

const scratch = temporaryDirectories("contracts-register-");

/** A tree holding a directory and a file whose names hold `[`, beside a plain file. */
function bracketTree(): string {
  const root = scratch();
  mkdirSync(join(root, "doc[1]"));
  writeFileSync(join(root, "doc[1]/emitted.json"), "{}\n");
  writeFileSync(join(root, "a[b].json"), "{}\n");
  writeFileSync(join(root, "ab.json"), "{}\n");
  return root;
}

// A register path matches with `**`, `*` and `?` alone (expandGlob), so `[` is a character of a
// name, as globPattern reads it, and a path that holds one names that one file or directory.
describe("expandGlob", () => {
  test("a path holding [ names itself, a directory as well as a file", () => {
    const root = bracketTree();
    expect(isGlob("doc[1]")).toBe(false);
    expect(expandGlob(root, "doc[1]")).toEqual(["doc[1]"]);
    expect(expandGlob(root, "a[b].json")).toEqual(["a[b].json"]);
    expect(expandGlob(root, "a[c].json")).toEqual([]);
  });

  test("a glob of * or ? reads [ in a name as itself, never as a class", () => {
    const root = bracketTree();
    expect(expandGlob(root, "a[b]*")).toEqual(["a[b].json"]);
    expect(expandGlob(root, "doc[1]/*.json")).toEqual(["doc[1]/emitted.json"]);
    expect(expandGlob(root, "a?.json")).toEqual(["ab.json"]);
  });
});
