/** The specs whose rows need a NATS, held to the bus files, the ones a bus project runs
 *  (`busSpecPattern`, e2e/configurations.ts, which says why those rows are projects of their own).
 *
 *  A row needs the bus where it calls `requireNats` (e2e/legion-state-feed.ts), or a function of
 *  that module that calls it first (`openStateFeed`). A spec that does so and is no bus file
 *  stays in `chromium`, whose stacks run no bus, so its rows fail there by `requireNats`'s
 *  message. That fails here, and so does a project other than a bus project that would select
 *  one of those specs, and a CI that runs a bus project on no leg of the alone job.
 *
 *  The listings hold the rest of what a bus row rests on: that no project but a bus project lists
 *  a row of a bus file (e2e/__tests__/row-configurations.test.ts), and that no shard leg holds
 *  one (e2e/__tests__/shard-split.test.ts).
 *
 *  It reads the specs' source, the configuration it imports and two files of .github, and starts
 *  nothing. */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import * as ts from "typescript";

import { busProjectNames, busSpecPattern } from "../configurations";
import { harnessProcessCount } from "../harness-processes";
import { specFiles } from "../no-browser-rows";
import realConfig from "../playwright.config";
import { aloneLegProjects, selectingProjects, shardLaneProjects } from "./project-selection";

const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));
const feedModule = "./legion-state-feed";
const feedPath = join(e2eDirectory, "legion-state-feed.ts");

/** Whether `node` or anything below it calls one of `callees` by name, or one of `members` as a
 *  member of one of `namespaces`. */
function calls(
  node: ts.Node,
  callees: ReadonlySet<string>,
  namespaces: ReadonlySet<string>,
  members: ReadonlySet<string>
): boolean {
  let found = false;
  const visit = (child: ts.Node): void => {
    if (found) return;
    if (ts.isCallExpression(child)) {
      const callee = child.expression;
      if (ts.isIdentifier(callee) && callees.has(callee.text)) found = true;
      if (
        ts.isPropertyAccessExpression(callee) &&
        ts.isIdentifier(callee.expression) &&
        namespaces.has(callee.expression.text) &&
        members.has(callee.name.text)
      ) {
        found = true;
      }
    }
    ts.forEachChild(child, visit);
  };
  visit(node);
  return found;
}

/** `requireNats` and every exported function of e2e/legion-state-feed.ts that calls it: the names
 *  whose call needs the bus. */
const busFunctions: ReadonlySet<string> = (() => {
  const names = new Set(["requireNats"]);
  const source = ts.createSourceFile(
    feedPath,
    readFileSync(feedPath, "utf8"),
    ts.ScriptTarget.Latest,
    true
  );
  for (const statement of source.statements) {
    if (
      ts.isFunctionDeclaration(statement) &&
      statement.name !== undefined &&
      statement.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.ExportKeyword) &&
      statement.body !== undefined &&
      calls(statement.body, names, new Set(), new Set())
    ) {
      names.add(statement.name.text);
    }
  }
  return names;
})();

/** Whether the spec at `path` calls one of `busFunctions`, under whatever local name it imports it
 *  by from e2e/legion-state-feed.ts, or through a namespace import of that module. */
function needsTheBus(path: string): boolean {
  const source = ts.createSourceFile(
    path,
    readFileSync(path, "utf8"),
    ts.ScriptTarget.Latest,
    true
  );
  const locals = new Set<string>();
  const namespaces = new Set<string>();
  for (const statement of source.statements) {
    if (
      !ts.isImportDeclaration(statement) ||
      !ts.isStringLiteral(statement.moduleSpecifier) ||
      statement.moduleSpecifier.text.replace(/\.ts$/, "") !== feedModule
    ) {
      continue;
    }
    const bindings = statement.importClause?.namedBindings;
    if (bindings === undefined) continue;
    if (ts.isNamespaceImport(bindings)) {
      namespaces.add(bindings.name.text);
      continue;
    }
    for (const element of bindings.elements) {
      if (busFunctions.has((element.propertyName ?? element.name).text)) {
        locals.add(element.name.text);
      }
    }
  }
  return calls(source, locals, namespaces, busFunctions);
}

/** The specs that call `requireNats`, or a function of e2e/legion-state-feed.ts that calls it. */
const needing = specFiles(e2eDirectory).filter((file) => needsTheBus(join(e2eDirectory, file)));

test("the specs that call requireNats are bus files", () => {
  expect(busFunctions.has("openStateFeed")).toBe(true);
  // The control: the scan finds a spec that calls one of them.
  expect(needing.length).toBeGreaterThan(0);
  expect(
    needing.filter((file) => !busSpecPattern.test(join(e2eDirectory, file))),
    "These specs call requireNats, or a function of e2e/legion-state-feed.ts that calls it, and " +
      "are no bus file (`busSpecPattern`, e2e/configurations.ts). Such a spec stays in " +
      "`chromium`, whose stacks run no bus, and its rows fail by requireNats's message: name the " +
      "file `<name>.bus.e2e.ts` and write `<name>.bus` in `busSpecNames` there."
  ).toEqual([]);
});

// Two-process mode declares the multiprocess project alone, which selects none of these files.
test("the bus projects alone select the specs that call requireNats", () => {
  for (const file of needing) {
    expect(
      selectingProjects(realConfig, join(e2eDirectory, file)),
      `the projects of e2e/playwright.config.ts that select ${file}: every project but a bus ` +
        "project that would see the file names busSpecPattern in its testIgnore"
    ).toEqual(harnessProcessCount === 1 ? [...busProjectNames] : []);
  }
});

test("CI runs each bus project on a leg of the alone job and on no shard leg", () => {
  const aloneLegs = aloneLegProjects();
  const laneProjects = shardLaneProjects();
  expect(laneProjects.length).toBeGreaterThan(0);
  for (const project of busProjectNames) {
    expect(aloneLegs).toContain(project);
    expect(laneProjects).not.toContain(project);
  }
});
