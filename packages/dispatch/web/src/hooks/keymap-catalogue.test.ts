import { expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import * as ts from "typescript";

import { catalogueEntry, KEYMAP_ACTIONS, keysOfAction, NO_PERSON_KEYS } from "./keymap-catalogue";
import { sharedByFocus } from "./keymap-refusal";

const WEB = join(import.meta.dir, "..");

const REGISTRY = join("hooks", "keymap.ts");

const OUTLINE_ONLY = [
  "details-more.tsx",
  "plan-filter/gantt-keys.ts",
  "slots/details.tsx",
  "threads/ThreadsView.tsx",
  "useHeaderKeys.ts",
  "useIssueKeymap.ts",
  "useIssuePalette.ts",
  "useTreeKeymap.ts",
].map((file) => join("features", "issue-page", file));

function propertyNames(node: ts.ObjectLiteralExpression): {
  names: Set<string>;
  spreads: boolean;
} {
  const names = new Set<string>();
  let spreads = false;
  for (const property of node.properties) {
    if (ts.isSpreadAssignment(property)) {
      spreads = true;
    } else if (
      property.name !== undefined &&
      (ts.isIdentifier(property.name) || ts.isStringLiteral(property.name))
    ) {
      names.add(property.name.text);
    }
  }
  return { names, spreads };
}

function isCatchAll(names: ReadonlySet<string>): boolean {
  return names.has("fallback") && names.has("help");
}

function registersOwnKeys(names: ReadonlySet<string>, spreads: boolean): boolean {
  if (names.has("effect") && names.has("run")) {
    if (isCatchAll(names)) return false;
    return names.has("keys") || (!spreads && !names.has("action"));
  }
  return !spreads && names.size === 3 && names.has("id") && names.has("keys") && names.has("label");
}

function keysOutsideTheCatalogue(): { files: number; found: string[] } {
  const found: string[] = [];
  let files = 0;
  for (const entry of readdirSync(WEB, { recursive: true })) {
    const file = String(entry);
    if (
      !/\.tsx?$/.test(file) ||
      /\.test\.tsx?$/.test(file) ||
      file.includes("__tests__") ||
      file === REGISTRY ||
      OUTLINE_ONLY.includes(file)
    ) {
      continue;
    }
    files += 1;
    const text = readFileSync(join(WEB, file), "utf8");
    if (!text.includes("keys") && !text.includes("effect")) continue;
    const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
    const visit = (node: ts.Node): void => {
      if (ts.isObjectLiteralExpression(node)) {
        const { names, spreads } = propertyNames(node);
        if (registersOwnKeys(names, spreads)) {
          const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
          found.push(`${file}:${line + 1}`);
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  return { files, found: found.sort() };
}

test("every key a component registers is a catalogue action's, and no two actions of one surface share a key", () => {
  expect(
    OUTLINE_ONLY.filter((file) => !existsSync(join(WEB, file))),
    "a file of the old outline is gone: drop it from OUTLINE_ONLY"
  ).toEqual([]);
  const { files, found } = keysOutsideTheCatalogue();
  expect(files, "the scan read no source file").toBeGreaterThan(100);
  expect(found).toEqual([]);

  const shared: string[] = [];
  for (const action of KEYMAP_ACTIONS) {
    const entry = catalogueEntry(action);
    for (const other of KEYMAP_ACTIONS) {
      if (other === action || sharedByFocus(action, other)) continue;
      if (catalogueEntry(other).surface !== entry.surface) continue;
      const held = keysOfAction(other, NO_PERSON_KEYS);
      for (const key of entry.keys) {
        if (held.includes(key)) shared.push(`${entry.surface} ${key}: ${action} and ${other}`);
      }
    }
  }
  expect(KEYMAP_ACTIONS.length).toBeGreaterThan(0);
  expect(shared).toEqual([]);
});
