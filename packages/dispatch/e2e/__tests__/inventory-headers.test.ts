import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import type { HeaderCardEntry } from "@legion/design/checks/design-app";
import type { UiCensusResult } from "@legion/design/checks/ui-census";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import * as ts from "typescript";
import { designApp } from "../../web/scripts/design-app";

const INVENTORY_COMMIT = "f6e969538d9747d457ad3cf40e39593b7e7e07c6";
const VALID_CLASSIFICATIONS: Record<string, true> = { card: true, row: true, none: true };

const fixturePath = fileURLToPath(new URL("./fixtures/inventory-headers.json", import.meta.url));
const censusScriptPath = fileURLToPath(new URL("../../web/scripts/census-ui.ts", import.meta.url));
const dispatchWebSrc = fileURLToPath(new URL("../../web/src", import.meta.url));

const scratch = temporaryDirectories("dispatch-census-ui-");

interface InventoryHeaderRef {
  readonly component: string;
  readonly file: string;
  readonly composition?: "card" | "row";
  readonly headerless?: boolean;
}

interface InventoryHeaderEntry {
  readonly component: string;
  readonly file: string;
  readonly classification: "card" | "row" | "none";
  readonly replacedBy?: InventoryHeaderRef;
}

interface InventoryHeadersFixture {
  readonly commit: string;
  readonly entries: readonly InventoryHeaderEntry[];
  readonly additionalHeaders?: readonly (InventoryHeaderRef & {
    readonly composition: "card" | "row";
  })[];
}

function componentName(node: ts.Node): string | undefined {
  if (ts.isFunctionDeclaration(node)) {
    const name = node.name?.text;
    return name && /^[A-Z]/.test(name) ? name : undefined;
  }
  if (ts.isArrowFunction(node) || ts.isFunctionExpression(node)) {
    let parent: ts.Node | undefined = node.parent;
    while (parent && ts.isCallExpression(parent)) {
      const callee = parent.expression.getText();
      if (!/^(?:React\.)?(?:memo|forwardRef)$/.test(callee)) break;
      parent = parent.parent;
    }
    if (parent && ts.isVariableDeclaration(parent) && ts.isIdentifier(parent.name)) {
      return /^[A-Z]/.test(parent.name.text) ? parent.name.text : undefined;
    }
    if (ts.isFunctionExpression(node) && node.name && /^[A-Z]/.test(node.name.text)) {
      return node.name.text;
    }
  }
  return undefined;
}

function declaredComponents(filePath: string): Set<string> {
  const text = readFileSync(filePath, "utf8");
  const source = ts.createSourceFile(filePath, text, ts.ScriptTarget.Latest, true);
  const names = new Set<string>();
  const visit = (node: ts.Node): void => {
    const name = componentName(node);
    if (name !== undefined) names.add(name);
    ts.forEachChild(node, visit);
  };
  visit(source);
  return names;
}

/** The historical callers keep explicit current projections, including content-only replacements. */
export function findHeaderCardCoverageIssues(
  fixture: InventoryHeadersFixture,
  headerCards: readonly HeaderCardEntry[],
  sourceRoot: string
): string[] {
  const issues: string[] = [];
  const expected = new Map<string, { composition: "card" | "row"; headerless: boolean }>();
  const addExpected = (
    target: InventoryHeaderRef,
    composition: "card" | "row",
    additional = false
  ) => {
    const key = `${target.component}@${target.file.replaceAll("\\", "/")}`;
    const previous = expected.get(key);
    const headerless = target.headerless === true;
    if (additional && previous !== undefined) {
      issues.push(`additional header duplicates an existing projection: ${key}`);
    } else if (
      previous !== undefined &&
      (previous.composition !== composition || previous.headerless !== headerless)
    ) {
      issues.push(`inconsistent current projections for ${key}`);
    }
    expected.set(key, { composition, headerless });
  };
  for (const item of fixture.entries) {
    if (item.classification !== "card" && item.classification !== "row") continue;
    const target: InventoryHeaderRef = item.replacedBy ?? item;
    addExpected(target, target.composition ?? item.classification);
  }
  for (const target of fixture.additionalHeaders ?? []) {
    addExpected(target, target.composition, true);
  }
  const byKey = new Map<string, HeaderCardEntry>();
  for (const entry of headerCards) {
    const rel = relative(sourceRoot, entry.file).replaceAll("\\", "/");
    const key = `${entry.component}@${rel}`;
    if (byKey.has(key)) {
      issues.push(`duplicate headerCards entry: ${key}`);
      continue;
    }
    byKey.set(key, entry);
    if (entry.places.length === 0 && expected.get(key)?.headerless !== true) {
      issues.push(`headerCards entry has empty places: ${key}`);
    } else if (entry.places.length !== 0 && expected.get(key)?.headerless === true) {
      issues.push(`content-only projection has header places: ${key}`);
    }
    if (entry.states.length === 0) issues.push(`headerCards entry has empty states: ${key}`);
  }

  for (const [key, projection] of expected) {
    const actual = byKey.get(key);
    if (actual === undefined) {
      issues.push(`missing ${projection.composition} headerCards entry: ${key}`);
    } else if (actual.composition !== projection.composition) {
      issues.push(
        `composition mismatch for ${key}: fixture says ${projection.composition}, headerCards says ${actual.composition}`
      );
    }
  }

  for (const key of byKey.keys()) {
    if (!expected.has(key)) issues.push(`orphan headerCards entry not in fixture: ${key}`);
  }
  return issues;
}

/** Checks that every `headerCards` entry points to an existing source file whose TypeScript AST
 *  declares a capitalized component with that exact name. */
export function findMissingHeaderDeclarations(headerCards: readonly HeaderCardEntry[]): string[] {
  const issues: string[] = [];
  const componentCache = new Map<string, Set<string>>();
  for (const entry of headerCards) {
    if (!existsSync(entry.file)) {
      issues.push(`missing file for ${entry.component}: ${entry.file}`);
      continue;
    }
    let components = componentCache.get(entry.file);
    if (components === undefined) {
      components = declaredComponents(entry.file);
      componentCache.set(entry.file, components);
    }
    if (!components.has(entry.component)) {
      issues.push(`component ${entry.component} is not declared in ${entry.file}`);
    }
  }
  return issues;
}

function writeFiles(root: string, files: Readonly<Record<string, string>>): void {
  for (const [rel, body] of Object.entries(files)) {
    const filePath = join(root, rel);
    mkdirSync(dirname(filePath), { recursive: true });
    writeFileSync(filePath, body, "utf8");
  }
}

const fixture: InventoryHeadersFixture = JSON.parse(readFileSync(fixturePath, "utf8"));

describe("inventory-headers fixture and DesignApp.headerCards", () => {
  test("fixture metadata names the inventory commit and holds unique, valid classifications", () => {
    expect(fixture.commit).toBe(INVENTORY_COMMIT);
    expect(fixture.entries.length).toBeGreaterThan(0);

    const seen = new Set<string>();
    const duplicates: string[] = [];
    const invalid: string[] = [];
    for (const entry of fixture.entries) {
      const key = `${entry.component}@${entry.file}`;
      if (seen.has(key)) duplicates.push(key);
      seen.add(key);
      if (!Object.hasOwn(VALID_CLASSIFICATIONS, entry.classification)) {
        invalid.push(`${key}: ${String(entry.classification)}`);
      }
    }
    expect(duplicates).toEqual([]);
    expect(invalid).toEqual([]);
  });

  test("DesignApp.headerCards covers every card and row entry with matching composition, places, and states", () => {
    expect(findHeaderCardCoverageIssues(fixture, designApp.headerCards, dispatchWebSrc)).toEqual(
      []
    );
  });

  test("every DesignApp.headerCards entry names an existing file and declared component in TypeScript AST", () => {
    expect(findMissingHeaderDeclarations(designApp.headerCards)).toEqual([]);
  });

  test("coverage and declaration helpers catch missing entries, composition mismatches, and bogus declarations", () => {
    const sampleFixture: InventoryHeadersFixture = {
      commit: INVENTORY_COMMIT,
      entries: [
        { component: "SampleCard", file: "features/sample/SampleCard.tsx", classification: "card" },
        { component: "SampleRow", file: "features/sample/SampleRow.tsx", classification: "row" },
        { component: "Ignored", file: "features/sample/Ignored.tsx", classification: "none" },
      ],
    };
    const root = scratch();
    const cardFile = join(root, "features/sample/SampleCard.tsx");
    const rowFile = join(root, "features/sample/SampleRow.tsx");

    // Missing card and row entries are caught.
    expect(findHeaderCardCoverageIssues(sampleFixture, [], root)).toEqual([
      "missing card headerCards entry: SampleCard@features/sample/SampleCard.tsx",
      "missing row headerCards entry: SampleRow@features/sample/SampleRow.tsx",
    ]);

    // Mismatched composition and empty places/states are caught.
    const mismatched: HeaderCardEntry[] = [
      {
        component: "SampleCard",
        file: cardFile,
        composition: "row",
        places: ["issue"],
        states: ["idle"],
      },
      {
        component: "SampleRow",
        file: rowFile,
        composition: "card",
        places: [],
        states: [],
      },
    ];
    expect(findHeaderCardCoverageIssues(sampleFixture, mismatched, root)).toEqual([
      "headerCards entry has empty places: SampleRow@features/sample/SampleRow.tsx",
      "headerCards entry has empty states: SampleRow@features/sample/SampleRow.tsx",
      "composition mismatch for SampleCard@features/sample/SampleCard.tsx: fixture says card, headerCards says row",
      "composition mismatch for SampleRow@features/sample/SampleRow.tsx: fixture says row, headerCards says card",
    ]);
    const projected: InventoryHeadersFixture = {
      commit: INVENTORY_COMMIT,
      entries: [
        {
          component: "OriginalCard",
          file: "features/sample/OriginalCard.tsx",
          classification: "card",
          replacedBy: {
            component: "SampleRow",
            file: "features/sample/SampleRow.tsx",
            composition: "row",
            headerless: true,
          },
        },
      ],
      additionalHeaders: [
        {
          component: "SampleCard",
          file: "features/sample/SampleCard.tsx",
          composition: "row",
        },
      ],
    };
    const currentRow: HeaderCardEntry = {
      component: "SampleRow",
      file: rowFile,
      composition: "row",
      places: [],
      states: ["idle"],
    };
    const additional: HeaderCardEntry = {
      component: "SampleCard",
      file: cardFile,
      composition: "row",
      places: ["issue"],
      states: ["idle"],
    };
    expect(findHeaderCardCoverageIssues(projected, [currentRow, additional], root)).toEqual([]);
    expect(findHeaderCardCoverageIssues(projected, [currentRow], root)).toEqual([
      "missing row headerCards entry: SampleCard@features/sample/SampleCard.tsx",
    ]);
    expect(
      findHeaderCardCoverageIssues(
        projected,
        [{ ...currentRow, places: ["issue"] }, additional],
        root
      )
    ).toEqual([
      "content-only projection has header places: SampleRow@features/sample/SampleRow.tsx",
    ]);

    // Missing file and missing component declaration are caught via AST parsing.
    writeFiles(root, {
      "features/sample/SampleCard.tsx": "export function OtherComponent() { return <div />; }\n",
    });
    expect(findMissingHeaderDeclarations(mismatched)).toEqual([
      `component SampleCard is not declared in ${cardFile}`,
      `missing file for SampleRow: ${rowFile}`,
    ]);
  });
});

describe("census-ui CLI", () => {
  test("--repo with --json, --lint, plain report, and unknown flag handling", () => {
    const repo = scratch();
    const outDir = scratch();
    const jsonFile = join(outDir, "nested/census.json");

    writeFiles(repo, {
      "packages/dispatch/web/src/styles.css": '@import "@legion/design/css/tokens.css";\n',
      "packages/dispatch/web/src/features/sample/BadCard.tsx": [
        'import { CardHeader, Tooltip } from "@legion/design";',
        "export function BadCard() {",
        '  return <button className="p-[13px]">Click</button>;',
        "}",
        "export function GoodCard() {",
        "  return <CardHeader />;",
        "}",
        "export const TipControl = () => <Tooltip />;",
        "",
      ].join("\n"),
      "packages/proof-editor/src/sample-control.ts": [
        "export function makeButton(doc: Document) {",
        '  return doc.createElement("button");',
        "}",
        "",
      ].join("\n"),
    });

    const jsonRun = Bun.spawnSync(
      [process.execPath, censusScriptPath, "--repo", repo, "--json", jsonFile],
      { stdout: "pipe", stderr: "pipe" }
    );
    expect(jsonRun.exitCode).toBe(1);
    expect(jsonRun.stderr.toString()).toBe("");
    expect(jsonRun.stdout.toString()).toBe("");
    expect(existsSync(jsonFile)).toBe(true);

    const parsed: UiCensusResult = JSON.parse(readFileSync(jsonFile, "utf8"));
    expect(Object.keys(parsed).sort()).toEqual([
      "counts",
      "headerComponents",
      "items",
      "tooltipComponents",
    ]);
    expect(parsed.counts.control).toBeGreaterThanOrEqual(2);
    expect(parsed.counts.value).toBeGreaterThanOrEqual(1);
    expect(parsed.counts.free).toBe(0);
    expect(parsed.counts.control + parsed.counts.value + parsed.counts.free).toBe(
      parsed.items.length
    );
    expect(
      parsed.items.some(
        (item) =>
          item.file === "packages/dispatch/web/src/features/sample/BadCard.tsx" &&
          item.line === 3 &&
          item.rule === "control"
      )
    ).toBe(true);
    expect(
      parsed.items.some(
        (item) =>
          item.file === "packages/dispatch/web/src/features/sample/BadCard.tsx" &&
          item.line === 3 &&
          item.rule === "value"
      )
    ).toBe(true);
    expect(
      parsed.items.some(
        (item) =>
          item.file === "packages/proof-editor/src/sample-control.ts" &&
          item.line === 2 &&
          item.rule === "control"
      )
    ).toBe(true);
    expect(parsed.headerComponents).toEqual([
      {
        component: "GoodCard",
        file: "packages/dispatch/web/src/features/sample/BadCard.tsx",
      },
    ]);
    expect(parsed.tooltipComponents).toEqual([
      {
        component: "TipControl",
        file: "packages/dispatch/web/src/features/sample/BadCard.tsx",
      },
    ]);

    const lintRun = Bun.spawnSync([process.execPath, censusScriptPath, "--repo", repo, "--lint"], {
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(lintRun.exitCode).toBe(1);
    expect(lintRun.stderr.toString()).toBe("");
    const lintLines = lintRun.stdout.toString().trimEnd().split("\n");
    expect(lintLines.length).toBe(parsed.items.length);
    for (const line of lintLines) {
      expect(line).toMatch(/^\S+:\d+ (?:control|value|free) .+$/);
    }
    expect(
      lintLines.some((line) =>
        line.startsWith("packages/dispatch/web/src/features/sample/BadCard.tsx:3 control ")
      )
    ).toBe(true);
    expect(
      lintLines.some((line) =>
        line.startsWith("packages/dispatch/web/src/features/sample/BadCard.tsx:3 value ")
      )
    ).toBe(true);
    expect(
      lintLines.some((line) =>
        line.startsWith("packages/proof-editor/src/sample-control.ts:2 control ")
      )
    ).toBe(true);

    const plainRun = Bun.spawnSync([process.execPath, censusScriptPath, "--repo", repo], {
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(plainRun.exitCode).toBe(1);
    expect(plainRun.stderr.toString()).toBe("");
    const plainOut = plainRun.stdout.toString();
    expect(plainOut).toContain(
      `UI census: control ${parsed.counts.control}; value ${parsed.counts.value}; free ${parsed.counts.free}`
    );
    expect(plainOut).toContain(
      "headerComponents (1):\n  GoodCard (packages/dispatch/web/src/features/sample/BadCard.tsx)"
    );
    expect(plainOut).toContain(
      "tooltipComponents (1):\n  TipControl (packages/dispatch/web/src/features/sample/BadCard.tsx)"
    );

    const badFlagRun = Bun.spawnSync([process.execPath, censusScriptPath, "--not-a-flag"], {
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(badFlagRun.exitCode).toBe(2);
    expect(badFlagRun.stderr.toString()).toContain("census:ui:");
    expect(badFlagRun.stderr.toString()).toContain("usage:");
  });
});
