/** The specs whose rows read the private documents of check k21, held to the one list that puts
 *  them in `chromium-k21` (`k21SpecNames`, e2e/configurations.ts, which says why those rows are a
 *  project of their own).
 *
 *  A row needs the documents where its file reads `EVALS_K21_DIR` from the environment. A spec
 *  that does so and is missing from the list stays in `chromium`, whose CI legs hold no such
 *  documents, so its rows fail there naming the unset variable; a name the list holds that no
 *  such spec answers to is a project selecting nothing; and a module of the suite that is no spec
 *  and reads the variable is a reader the list cannot name. Each fails here, and so does a project
 *  other than `chromium-k21` that would select one of those files, and a CI leg that names the
 *  project, since no CI run holds the documents.
 *
 *  It reads the suite's source, the configuration it imports and two files of .github, and starts
 *  nothing. */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import * as ts from "typescript";

import { k21ProjectName, k21SpecNames, k21SpecPattern } from "../configurations";
import { harnessProcessCount } from "../harness-processes";
import { specFiles } from "../no-browser-rows";
import realConfig from "../playwright.config";
import { sourceFiles } from "../source-files";
import { aloneLegProjects, selectingProjects, shardLaneProjects } from "./project-selection";

const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));

/** The variable a run names the k21 documents' directory in. */
const variable = "EVALS_K21_DIR";

/** Whether `node` is `process.env`. */
function isEnv(node: ts.Node): boolean {
  return (
    ts.isPropertyAccessExpression(node) &&
    node.name.text === "env" &&
    ts.isIdentifier(node.expression) &&
    node.expression.text === "process"
  );
}

/** Whether the module at `path` reads `variable` from the environment: as `process.env.<it>`, as
 *  `process.env["<it>"]`, or by a destructuring of `process.env` that names it. */
function readsTheDocuments(path: string): boolean {
  const source = ts.createSourceFile(
    path,
    readFileSync(path, "utf8"),
    ts.ScriptTarget.Latest,
    true
  );
  let found = false;
  const visit = (node: ts.Node): void => {
    if (found) return;
    if (
      (ts.isPropertyAccessExpression(node) &&
        isEnv(node.expression) &&
        node.name.text === variable) ||
      (ts.isElementAccessExpression(node) &&
        isEnv(node.expression) &&
        ts.isStringLiteralLike(node.argumentExpression) &&
        node.argumentExpression.text === variable) ||
      (ts.isVariableDeclaration(node) &&
        node.initializer !== undefined &&
        isEnv(node.initializer) &&
        ts.isObjectBindingPattern(node.name) &&
        node.name.elements.some(
          (element) => (element.propertyName ?? element.name).getText(source) === variable
        ))
    ) {
      found = true;
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return found;
}

test("the modules that read EVALS_K21_DIR are the specs k21SpecNames lists, each once", () => {
  // Every module of the suite, its specs and the modules they import alike; this directory's own
  // bun tests are no part of it.
  const modules = sourceFiles(e2eDirectory, {
    directory: (name) => name !== "node_modules" && name !== "test-results" && name !== "__tests__",
    file: (name) => name.endsWith(".ts"),
  });
  expect(modules).toContain("evals-declared-k21.e2e.ts");
  const reading = modules.filter((file) => readsTheDocuments(join(e2eDirectory, file)));
  expect(
    reading,
    "These modules of e2e read EVALS_K21_DIR, and `k21SpecNames` (e2e/configurations.ts) does " +
      "not list each of them as a spec, or lists a name no such spec has. A spec missing there " +
      "stays in `chromium`, whose CI legs hold no k21 documents, and its rows fail naming the " +
      "unset variable; write each such spec's name there, and only those, and read the variable " +
      "in the spec itself rather than in a module it imports."
  ).toEqual(k21SpecNames.map((name) => `${name}.e2e.ts`).sort());
  expect(new Set(k21SpecNames).size).toBe(k21SpecNames.length);
});

test("the pattern selects each listed spec and no other spec", () => {
  const selected = specFiles(e2eDirectory).filter((file) =>
    k21SpecPattern.test(join(e2eDirectory, file))
  );
  expect(selected).toEqual(k21SpecNames.map((name) => `${name}.e2e.ts`).sort());
});

// Two-process mode declares the multiprocess project alone, which selects none of these files.
test("chromium-k21 alone selects the k21 specs", () => {
  for (const name of k21SpecNames) {
    expect(
      selectingProjects(realConfig, join(e2eDirectory, `${name}.e2e.ts`)),
      `the projects of e2e/playwright.config.ts that select ${name}.e2e.ts: every project but ` +
        `${k21ProjectName} that would see the file names k21SpecPattern in its testIgnore`
    ).toEqual(harnessProcessCount === 1 ? [k21ProjectName] : []);
  }
});

test("CI runs chromium-k21 on no leg", () => {
  const laneProjects = shardLaneProjects();
  expect(laneProjects.length).toBeGreaterThan(0);
  expect(laneProjects).not.toContain(k21ProjectName);
  const aloneLegs = aloneLegProjects();
  expect(aloneLegs.length).toBeGreaterThan(0);
  expect(aloneLegs).not.toContain(k21ProjectName);
});
