/** Job: neither Playwright nor the census command says what the `spec-choices` rule finds in one
 *  file, so these rows hand the rule planted spec files and hold its items and its listing, and
 *  one row runs it over this tree's own spec files.
 *
 *  A planted file is a string here rather than a file under `fixtures/`, because the rule reads
 *  a file only by its `.e2e.ts` name, which no file of this directory carries, and a `.e2e.ts`
 *  file planted in the tree would join the browser suite's listings.
 */

import { beforeAll, expect, test } from "bun:test";
import { readFileSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

import realConfig from "../playwright.config";
import { withoutRepositoryVariables } from "../tools/census/base";
import { rule as specChoices } from "../tools/census/rules/spec-choices";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const realSpec = "packages/dispatch/e2e/planted.e2e.ts";
const stubSpec = "packages/dispatch/e2e/planted.stub.e2e.ts";

// The git binary `git` on PATH runs, never a wrapper (docs/testing/bun-tests.md), linked as `git`
// into a directory of this file's own, which the listing below runs by that path.
const withoutGit = skipWithout("git");
const gitDirectory = temporaryDirectory("census-spec-choices-git");
const git = join(gitDirectory, "git");
beforeAll(async () => {
  if (!withoutGit) symlinkSync(await gitBinary(gitDirectory), git);
});

/** The spec files this package's index tracks, as `git ls-files 'e2e/*.e2e.ts'` names them, read
 *  with the census's own environment filter, so the working directory alone names the repository
 *  and its index. */
async function trackedSpecs() {
  const listed = await runBounded({
    argv: [git, "ls-files", "e2e/*.e2e.ts"],
    bound: "short",
    cwd: dispatchPackage,
    env: withoutRepositoryVariables(process.env),
    from: import.meta.url,
  });
  expect(listed.code, `${listed.named} exited ${listed.code}:\n${listed.stderr}`).toBe(0);
  return listed.stdout.split("\n").filter((line) => line !== "");
}

/** The rule's items over one planted file, each as `<file>: <content>`. */
function itemsOf(path: string, text: string): string[] {
  return specChoices.find([{ path, text }]).map((item) => `${item.file}: ${item.content}`);
}

/** The rule's listing over files, each reading as `<file>: <reading>`. The rule has a listing;
 *  a rule whose items are its whole reading has none, which the census prints nothing for. */
function readingsOf(files: readonly { path: string; text: string }[]): string[] {
  const listing = specChoices.listing;
  if (listing === undefined) throw new Error("spec-choices has no listing");
  return listing(files).map((reading) => `${reading.file}: ${reading.reading}`);
}

/** The rule's listing over one planted file. */
function listingOf(path: string, text: string): string[] {
  return readingsOf([{ path, text }]);
}

const realHeader = `/** A planted spec.\n *  @stack real the server decides which issues the row reads */\n`;
const stubHeader = `/** A planted spec.\n *  @stack stub a recording answers every read of the row */\n`;
const body = "export const planted = true;\n";

test("a real-stack spec with its behaviour is no item, and its listing names the behaviour", () => {
  expect(itemsOf(realSpec, `${realHeader}${body}`)).toEqual([]);
  expect(listingOf(realSpec, `${realHeader}${body}`)).toEqual([
    `${realSpec}: @stack real the server decides which issues the row reads`,
  ]);
});

test("a stubbed spec with its reason is no item, and its listing names the choice", () => {
  expect(itemsOf(stubSpec, `${stubHeader}${body}`)).toEqual([]);
  expect(listingOf(stubSpec, `${stubHeader}${body}`)).toEqual([
    `${stubSpec}: @stack stub a recording answers every read of the row`,
  ]);
});

test("a spec with no declaration is an item that says to add one, and its listing says so", () => {
  expect(itemsOf(realSpec, body)).toEqual([
    `${realSpec}: Start the file with a /** JSDoc comment at the first byte.`,
  ]);
  expect(listingOf(realSpec, body)).toEqual([
    `${realSpec}: no choice: Start the file with a /** JSDoc comment at the first byte.`,
  ]);
});

test("a header with no @stack tag is an item", () => {
  expect(itemsOf(realSpec, `/** A planted spec with no tag. */\n${body}`)).toEqual([
    `${realSpec}: The header has no @stack tag; add one at the end of the header.`,
  ]);
});

test("a real-stack choice with no text is an item that asks for the server behaviour", () => {
  expect(itemsOf(realSpec, `/** A planted spec.\n *  @stack real */\n${body}`)).toEqual([
    `${realSpec}: The @stack real tag has no text; name the server behaviour its rows need.`,
  ]);
});

test("a stubbed choice with no text is an item that asks why a recording answers it", () => {
  expect(itemsOf(stubSpec, `/** A planted spec.\n *  @stack stub */\n${body}`)).toEqual([
    `${stubSpec}: The @stack stub tag has no text; say why a recording or a builder can answer its rows.`,
  ]);
});

test("two tags, a choice that is neither, and a choice the file's name refuses are each an item", () => {
  expect(itemsOf(realSpec, `/** @stack real one\n *  @stack real two */\n${body}`)).toEqual([
    `${realSpec}: The header has more than one @stack tag; keep exactly one.`,
  ]);
  expect(itemsOf(realSpec, `/** @stack both the server and a recording */\n${body}`)).toEqual([
    `${realSpec}: The @stack tag must start with the choice real or stub.`,
  ]);
  expect(itemsOf(stubSpec, `${realHeader}${body}`)).toHaveLength(1);
  expect(itemsOf(realSpec, `${stubHeader}${body}`)).toHaveLength(1);
});

test("a file of e2e that is no spec is no item and stands in no listing line", () => {
  const helper = "packages/dispatch/e2e/planted-helper.ts";
  expect(itemsOf(helper, body)).toEqual([]);
  expect(listingOf(helper, body)).toEqual([]);
});

test.skipIf(withoutGit)(
  "the rule's listing over this tree is the spec files git tracks, and it finds no item",
  async () => {
    const tracked = await trackedSpecs();
    expect(tracked.length).toBeGreaterThan(0);

    const read = await Promise.all(
      tracked.map(async (path) => ({
        path: `packages/dispatch/${path}`,
        text: await Bun.file(`${dispatchPackage}${path}`).text(),
      }))
    );
    expect(readingsOf(read).map((reading) => reading.split(":")[0])).toEqual(
      tracked.map((path) => `packages/dispatch/${path}`)
    );
    expect(specChoices.find(read)).toEqual([]);
  },
  rowLimit("short")
);

test("the rule's committed baseline is empty, so no spec of this tree is allowed an item", () => {
  // The census refuses a baseline that grows against its base, and that comparison needs the base
  // commit, which a sandboxed run cannot fetch. This rule's floor needs no base: its baseline is
  // empty, so a line added to it fails here. Write the spec's declaration instead of a line.
  expect(readFileSync(`${dispatchPackage}e2e/census-baselines/spec-choices.txt`, "utf8")).toBe("");
});

test("no Playwright pattern selects a name the census reads as no spec", () => {
  // The census reads a spec only by a name that ends `.e2e.ts`. Every `testMatch` of the config,
  // its own and each project's, must end there too, so `x.e2e.tsx` and a file under a directory
  // named `x.e2e.ts` run in no project rather than run with no declaration read.
  const patterns = [realConfig.testMatch, ...(realConfig.projects ?? []).map((p) => p.testMatch)]
    .flat()
    .filter((pattern) => pattern !== undefined);
  expect(patterns.length).toBeGreaterThan(1);
  expect(patterns.filter((pattern) => !(pattern instanceof RegExp)).map(String)).toEqual([]);
  for (const path of [
    `${dispatchPackage}e2e/shell.e2e.tsx`,
    `${dispatchPackage}e2e/shell.e2e.ts/inner.ts`,
    `${dispatchPackage}e2e/heavy-bodies.e2e.ts/inner.ts`,
  ]) {
    expect(
      patterns.filter((pattern) => pattern instanceof RegExp && pattern.test(path)).map(String),
      path
    ).toEqual([]);
  }
});
