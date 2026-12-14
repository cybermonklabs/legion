/** Job: bun test reports no fixed wait of its own accord, so this file reads every test file of
 *  web/src and every harness file that stays in the lane and refuses each fixed wait it finds,
 *  unless the subject table below names that wait with its reason. */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import ts from "typescript";
import {
  memberName,
  parseSource,
  propertyReceiver,
  visitSource,
} from "../../web/src/__tests__/clock-movers";
import {
  collectedDirectory,
  collectedTestFile,
  sourceFiles,
} from "../../web/src/__tests__/source-files";
import { staysHarnessFiles } from "../harness-lane-files";

const dispatchDir = resolve(import.meta.dir, "../..");

type WaitNames = { readonly bare: ReadonlySet<string>; readonly namespaces: ReadonlySet<string> };

/** What `sourceFile` calls a fixed wait by, from its imports: `waitForTimeout`, and whatever
 *  local name or namespace it bound `timers/promises`' `setTimeout` to. */
function waitNames(sourceFile: ts.SourceFile): WaitNames {
  const bare = new Set(["waitForTimeout"]);
  const namespaces = new Set<string>();
  for (const statement of sourceFile.statements) {
    if (!ts.isImportDeclaration(statement)) continue;
    const specifier = statement.moduleSpecifier;
    if (
      !ts.isStringLiteralLike(specifier) ||
      (specifier.text !== "timers/promises" && specifier.text !== "node:timers/promises")
    )
      continue;
    const clause = statement.importClause;
    if (clause === undefined) continue;
    if (clause.name !== undefined) namespaces.add(clause.name.text);
    const bindings = clause.namedBindings;
    if (bindings === undefined) continue;
    if (ts.isNamespaceImport(bindings)) {
      namespaces.add(bindings.name.text);
      continue;
    }
    for (const element of bindings.elements) {
      const exported = element.propertyName?.text ?? element.name.text;
      if (exported === "setTimeout") bare.add(element.name.text);
    }
  }
  return { bare, namespaces };
}

/** Whether `call` is a wait however it was reached: a `waitForTimeout` member or name, or the
 *  timers module's `setTimeout` through a bound name or a namespace. */
function isFixedWait(call: ts.CallExpression, names: WaitNames): boolean {
  const callee = call.expression;
  if (ts.isPropertyAccessExpression(callee)) {
    if (callee.name.text === "waitForTimeout") return true;
    return (
      callee.name.text === "setTimeout" &&
      ts.isIdentifier(callee.expression) &&
      names.namespaces.has(callee.expression.text)
    );
  }
  if (ts.isElementAccessExpression(callee)) {
    const argument = callee.argumentExpression;
    return (
      ts.isStringLiteralLike(argument) &&
      (argument.text === "waitForTimeout" ||
        (argument.text === "setTimeout" &&
          ts.isIdentifier(callee.expression) &&
          names.namespaces.has(callee.expression.text)))
    );
  }
  return ts.isIdentifier(callee) && names.bare.has(callee.text);
}

// Exact arming expressions, not exemptions for the whole test or even its enclosing function.
// Reasons describe the code under test or the behavior supplied by its stub.
const subjects: Record<string, readonly [call: string, reason: string][]> = {
  "e2e/__tests__/bounded-subprocess.ts": [
    [
      "setTimeout( () => timeUp.resolve(pastDeadline), Math.max(0, deadline - performance.now()) )",
      "This deadline ends the race only if the awaited operation has not finished first.",
    ],
  ],
  "e2e/__tests__/fixtures/module-timing/first.fixture.ts": [
    [
      "setTimeout(300)",
      "The fixture's awaited top-level work is the module time the collector must charge outside its rows.",
    ],
  ],
  "e2e/__tests__/fixtures/module-timing/row-dependency.ts": [
    [
      "setTimeout(250)",
      "The fixture's awaited evaluation is the import time the collector must charge to the row that imports it.",
    ],
  ],
  "e2e/__tests__/fixtures/module-timing/shared.ts": [
    [
      "setTimeout(250)",
      "The fixture's awaited evaluation is the module time the collector must keep inside the test-file call.",
    ],
  ],
  "web/src/api/query-refresh.test.ts": [
    [
      "setTimeout(() => { inFlight -= 1; resolve(respond(fetch)); }, latencyMs)",
      "The stub holds a fetch across the next fake-clock poll.",
    ],
  ],
  "web/src/features/inbox/AskCard.stopped-writes.test.tsx": [
    [
      "setTimeout(() => resolve(answer), 100)",
      "The stub releases the held write on the fake clock.",
    ],
  ],
  "web/src/features/project/IssuesTable.test.tsx": [
    [
      "setTimeout(answered.resolve, 25_000)",
      "The stub sends a delayed answer for each write retried on the fake clock.",
    ],
  ],
  "web/src/features/writes/write-store.test.ts": [
    [
      'setTimeout(() => check.resolve({ event_head: "0", kind: "user", login: "alice" }), 200)',
      "The stub delays the whoami query on the fake clock.",
    ],
  ],
  "web/src/features/issue/IssuePage.test.tsx": [
    [
      "window.setTimeout(syncOpenedDocuments)",
      "The stub schedules its opened-document sync after the render.",
    ],
    ["window.setTimeout(runtime.sync)", "The stub schedules its runtime sync after the render."],
  ],
  "web/src/draft-matrix.sign-in.test.tsx": [
    [
      'setTimeout(() => { olderLanded = true; older.resolve(named("alice")); }, OLDER_ANSWER_MS)',
      "The stub replies after the newer sign-in answer on the fake clock.",
    ],
  ],
};

function enclosingBlock(node: ts.Node): ts.Node {
  let scope = node.parent;
  while (!ts.isBlock(scope) && !ts.isSourceFile(scope)) scope = scope.parent;
  return scope;
}

function fixedWaits(source: ts.SourceFile): ts.CallExpression[] {
  const names = waitNames(source);
  const resolvers: { name: string; scope: ts.Node }[] = [];
  const resolverObjects: { name: string; scope: ts.Node }[] = [];
  visitSource(source, (node) => {
    if (ts.isNewExpression(node) && node.expression.getText(source) === "Promise") {
      const executor = node.arguments?.[0];
      if (!executor || (!ts.isArrowFunction(executor) && !ts.isFunctionExpression(executor)))
        return;
      for (const parameter of executor.parameters.slice(0, 2)) {
        if (ts.isIdentifier(parameter.name))
          resolvers.push({ name: parameter.name.text, scope: executor });
      }
    }
    if (
      ts.isVariableDeclaration(node) &&
      node.initializer &&
      ts.isCallExpression(node.initializer) &&
      node.initializer.expression.getText(source) === "Promise.withResolvers"
    ) {
      const scope = enclosingBlock(node);
      if (ts.isIdentifier(node.name)) resolverObjects.push({ name: node.name.text, scope });
      if (ts.isObjectBindingPattern(node.name)) {
        for (const binding of node.name.elements) {
          if (
            ts.isIdentifier(binding.name) &&
            /^(resolve|reject)$/.test((binding.propertyName ?? binding.name).getText(source))
          ) {
            resolvers.push({ name: binding.name.text, scope });
          }
        }
      }
    }
  });

  const waits: ts.CallExpression[] = [];
  visitSource(source, (node) => {
    if (!ts.isCallExpression(node)) return;
    const callee = node.expression;
    const name = memberName(callee);
    const receiver = propertyReceiver(callee)?.getText(source);
    if (
      isFixedWait(node, names) ||
      (receiver === "Bun" && (name === "sleep" || name === "sleepSync"))
    ) {
      waits.push(node);
      return;
    }
    if (
      name !== "setTimeout" ||
      (receiver !== undefined && !["window", "globalThis", "global"].includes(receiver))
    )
      return;
    const [handler, delay] = node.arguments;
    if (!handler) return;
    let resolves = false;
    const inScope = (scope: ts.Node) => scope.pos <= node.pos && node.end <= scope.end;
    visitSource(handler, (part) => {
      if (
        !resolves &&
        ts.isIdentifier(part) &&
        resolvers.some(({ name, scope }) => part.text === name && inScope(scope))
      )
        resolves = true;
      if (
        !resolves &&
        (ts.isPropertyAccessExpression(part) || ts.isElementAccessExpression(part)) &&
        /^(resolve|reject)$/.test(memberName(part) ?? "") &&
        resolverObjects.some(
          ({ name, scope }) => part.expression.getText(source) === name && inScope(scope)
        )
      )
        resolves = true;
    });
    // A deferred inline event with no resolver is not a wait. A zero-delay
    // handoff to a named continuation can also stand for a turn of the loop.
    const turn =
      (ts.isIdentifier(handler) || propertyReceiver(handler) !== undefined) &&
      (delay === undefined || (ts.isNumericLiteral(delay) && Number(delay.text) === 0));
    if (resolves || turn) waits.push(node);
  });
  return waits;
}

function assertNoFixedWaits(lane: string, prefix: string, files: readonly string[]): void {
  if (files.length === 0) throw new Error(`UNKNOWN: no ${lane} files read for fixed waits`);
  let sites = 0;
  const failures: string[] = [];
  for (const file of files) {
    // census: checks how source is written: parses each test and harness file of the lane for the fixed waits it writes
    const source = parseSource(file, readFileSync(join(dispatchDir, file), "utf8"));
    const allowed = subjects[file]?.map(([call]) => call);
    for (const wait of fixedWaits(source)) {
      sites += 1;
      const text = wait.getText(source).replace(/\s+/g, " ");
      if (allowed) {
        const approved = allowed.indexOf(text);
        if (approved !== -1) {
          allowed.splice(approved, 1);
          continue;
        }
      }
      const line = source.getLineAndCharacterOfPosition(wait.getStart(source)).line + 1;
      failures.push(`${file}:${line} ${text}`);
    }
    if (allowed) {
      for (const call of allowed) failures.push(`${file}: stale fixed-wait exemption ${call}`);
    }
  }
  for (const [file, entries] of Object.entries(subjects)) {
    if (file.startsWith(prefix) && !files.includes(file)) {
      for (const [call] of entries) failures.push(`${file}: stale fixed-wait exemption ${call}`);
    }
  }
  console.log(`${lane}: walked ${files.length} files and read ${sites} fixed-wait candidate sites`);
  if (failures.length > 0) throw new Error(`Fixed waits:\n${failures.join("\n")}`);
}

test("no web/src test or helper file waits a fixed time", () => {
  const files = sourceFiles(join(dispatchDir, "web/src"), {
    directory: collectedDirectory,
    file: (name) => /\.tsx?$/i.test(name) || collectedTestFile.test(name),
  });
  assertNoFixedWaits(
    "web/src",
    "web/src/",
    files
      .filter(
        (file) =>
          file !== "__tests__/hold-lazy-loads.ts" &&
          (collectedTestFile.test(file) || /^__tests__\/|fixture/i.test(file))
      )
      .map((file) => `web/src/${file}`)
  );
});

test("no STAYS file of e2e/__tests__ waits a fixed time", () => {
  assertNoFixedWaits(
    "STAYS",
    "e2e/__tests__/",
    staysHarnessFiles(dispatchDir).filter(
      (file) =>
        file !== "e2e/__tests__/fixtures/fixed-waits.fixture.ts" &&
        file !== "e2e/__tests__/fixed-waits.test.ts"
    )
  );
});

test("a planted Bun.sleep, waitForTimeout, aliased timers/promises sleep, new Promise around setTimeout and zero-delay wait are each found", () => {
  const source = parseSource(
    "planted.ts",
    `
    import { setTimeout as sleep } from "node:timers/promises";
    import * as timers from "timers/promises";
    await Bun.sleep(0);
    Bun.sleepSync(10);
    await page.waitForTimeout(50);
    await sleep(100);
    await timers.setTimeout(200);
    await new Promise((r) => setTimeout(r, 20));
    const pending = Promise.withResolvers();
    setTimeout(() => pending.resolve(), 10);
    await pending.promise;
    setTimeout(turn, 0);
    setTimeout(() => emit("a later event"), 10);
    setTimeout(() => emit("a later event"), 0);
  `
  );
  expect(fixedWaits(source).map((wait) => wait.getText(source))).toEqual([
    "Bun.sleep(0)",
    "Bun.sleepSync(10)",
    "page.waitForTimeout(50)",
    "sleep(100)",
    "timers.setTimeout(200)",
    "setTimeout(r, 20)",
    "setTimeout(() => pending.resolve(), 10)",
    "setTimeout(turn, 0)",
  ]);
});
