import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { DISPATCH_READING_SURFACES, type DispatchReadingProof } from "@legion/contracts";
import * as ts from "typescript";

import { type ListedRow, rowsOfListing } from "../configurations";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

const READING_LISTING_ARGUMENTS = [...projectArguments(["chromium"]), "e2e/reading-"];

const DRIVEN = /^([a-z0-9-]+(?:\/[a-z0-9-]+)?):/u;

const DRIVEN_IDS: readonly string[] = DISPATCH_READING_SURFACES.filter(
  (row) => row.rendered
).flatMap((row) => [row.surface, ...(row.arms ?? []).map((arm) => `${row.surface}/${arm.arm}`)]);

interface Driver {
  readonly drives: string;
  readonly file: string;
  readonly title: string;
  readonly expectedStatus: string;
}

function driversOf(rows: readonly ListedRow[]): Driver[] {
  return rows
    .filter((row) => /^reading-[^/]*\.e2e\.ts$/u.test(row.file))
    .map((row) => {
      const title = row.title.split(" › ").at(-1) ?? row.title;
      return {
        drives: DRIVEN.exec(title)?.[1] ?? title,
        expectedStatus: row.expectedStatus,
        file: row.file,
        title,
      };
    });
}

const drivers = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {}, READING_LISTING_ARGUMENTS).then(
    (report) => driversOf(rowsOfListing(report))
  )
);

test(
  "the listing reads the reading specs",
  async () => {
    expect((await drivers).length).toBeGreaterThan(0);
  },
  rowLimit("listing")
);

test.each(DRIVEN_IDS.map((driven) => [driven] as const))(
  "the rendered surface %s has one driver",
  async (driven) => {
    const files = (await drivers)
      .filter((driver) => driver.drives === driven)
      .map((driver) => driver.file);
    expect(
      files.length === 1
        ? driven
        : `${driven} has ${files.length} drivers in the reading specs: ${files.join(", ") || "none"}`
    ).toBe(driven);
  },
  rowLimit("listing")
);

test(
  "every driver names a rendered row of the reading list",
  async () => {
    const stray = (await drivers)
      .filter((driver) => !DRIVEN_IDS.includes(driver.drives))
      .map((driver) => `${driver.file}: ${driver.title}`);
    expect(stray).toEqual([]);
  },
  rowLimit("listing")
);

test(
  "Playwright runs every driver",
  async () => {
    const unrun = (await drivers)
      .filter((driver) => driver.expectedStatus !== "passed")
      .map((driver) => `${driver.file}: ${driver.title} (expected ${driver.expectedStatus})`);
    expect(unrun).toEqual([]);
  },
  rowLimit("listing")
);

test("every row the list does not render says why", () => {
  const silent = DISPATCH_READING_SURFACES.filter(
    (row) => !row.rendered && (row.reason ?? "").trim() === ""
  ).map((row) => row.surface);
  expect(silent).toEqual([]);
});

test.each(
  DISPATCH_READING_SURFACES.filter((row) => row.rendered && !row.record).map(
    (row) => [row.surface, row] as const
  )
)(
  "the rendered surface %s, whose text is no record, says it carries no question id",
  (surface, row) => {
    expect(
      row.cannotCarry?.forms.includes("question-id") === true
        ? surface
        : `${surface} draws no record and does not say it cannot carry a question id (cannotCarry)`
    ).toBe(surface);
  }
);

test("every row that names a form it cannot carry says why", () => {
  const silent = DISPATCH_READING_SURFACES.flatMap((row) =>
    [
      { at: row.surface, cannotCarry: row.cannotCarry },
      ...(row.arms ?? []).map((arm) => ({
        at: `${row.surface}/${arm.arm}`,
        cannotCarry: arm.cannotCarry,
      })),
    ].filter(
      ({ cannotCarry }) =>
        cannotCarry !== undefined &&
        (cannotCarry.forms.length === 0 || cannotCarry.why.trim() === "")
    )
  ).map(({ at }) => at);
  expect(silent).toEqual([]);
});

test("every arm is an arm of a rendered row", () => {
  const undriven = DISPATCH_READING_SURFACES.filter(
    (row) => !row.rendered && (row.arms ?? []).length > 0
  ).map((row) => row.surface);
  expect(undriven).toEqual([]);
});

const REPOSITORY = fileURLToPath(new URL("../../../../", import.meta.url));

const TEST_CALLS: readonly string[] = ["test", "it"];

function declaredTests(fileName: string, source: string): string[] {
  const tree = ts.createSourceFile(fileName, source, ts.ScriptTarget.Latest, true);
  const titles: string[] = [];
  const visit = (node: ts.Node): void => {
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      TEST_CALLS.includes(node.expression.text)
    ) {
      const [title] = node.arguments;
      if (title !== undefined && ts.isStringLiteralLike(title)) titles.push(title.text);
    }
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return titles;
}

function proofComplaint(
  surface: string,
  proof: DispatchReadingProof,
  read: (file: string) => string | undefined
): string | undefined {
  if (!/\.(test\.tsx?|e2e\.ts)$/u.test(proof.file)) {
    return `${surface}: its proof ${proof.file} is no unit test or browser spec`;
  }
  const source = read(proof.file);
  if (source === undefined) return `${surface}: its proof ${proof.file} does not exist`;
  return declaredTests(proof.file, source).includes(proof.test)
    ? undefined
    : `${surface}: ${proof.file} declares no test "${proof.test}"`;
}

function readRepositoryFile(file: string): string | undefined {
  const path = `${REPOSITORY}${file}`;
  return existsSync(path) ? readFileSync(path, "utf8") : undefined;
}

test("every proof a row names is a test its file declares", () => {
  const proved = DISPATCH_READING_SURFACES.flatMap((row) =>
    row.proof === undefined ? [] : [row.proof].flat().map((proof) => [row.surface, proof] as const)
  );
  expect(proved.length).toBeGreaterThan(5);
  expect(
    proved.flatMap(([surface, proof]) => proofComplaint(surface, proof, readRepositoryFile) ?? [])
  ).toEqual([]);
});

test("a proof is held to a test its file declares and runs", () => {
  const file = "packages/dispatch/web/src/features/x/x.test.tsx";
  const source = [
    '// test("in a comment", () => {});',
    'describe("a block", () => {',
    '  test("a test", () => {});',
    '  it("an it", () => {});',
    "});",
    'test.skip("skipped", () => {});',
    'test.fixme("fixme", () => {});',
    'const title = "a string no call takes";',
  ].join("\n");
  const read = (asked: string) => (asked === file ? source : undefined);
  const complaint = (title: string, at = file) =>
    proofComplaint("row", { file: at, test: title }, read);
  expect(complaint("a test")).toBeUndefined();
  expect(complaint("an it")).toBeUndefined();
  for (const title of ["in a comment", "skipped", "fixme", "a string no call takes", "a block"]) {
    expect(complaint(title)).toBe(`row: ${file} declares no test "${title}"`);
  }
  expect(complaint("a test", "packages/dispatch/web/src/features/x/gone.test.tsx")).toBe(
    "row: its proof packages/dispatch/web/src/features/x/gone.test.tsx does not exist"
  );
  expect(complaint("a test", "packages/dispatch/web/src/features/x/x.tsx")).toBe(
    "row: its proof packages/dispatch/web/src/features/x/x.tsx is no unit test or browser spec"
  );
});
