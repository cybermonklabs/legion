import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import ts from "typescript";
import {
  collectedTestFile,
  memberName,
  parseSource,
  staysHarnessFiles,
  visitSource,
} from "../../web/src/__tests__/clock-movers";
import { sourceFiles } from "../source-files";

const dispatchDir = resolve(import.meta.dir, "../..");

// Exact arming expressions, not exemptions for the whole test or even its enclosing function.
// Reasons describe the code under test or the behavior supplied by its stub.
const subjects: Record<string, readonly [call: string, reason: string][]> = {
  "web/src/features/shell/keymap.test.ts": [
    [
      "setTimeout: (callback, ms) => { const handle = nextHandle++; timers.push({ at: now + ms, callback, handle }); return handle; }",
      "The fake scheduler records arms and never waits.",
    ],
  ],
  "web/src/__tests__/testing-library-fake-timers.test.tsx": [
    ["setTimeout(() => setShown(true), 100)", "The subject draws after the fake clock moves."],
  ],
  "web/src/__tests__/act-rule.fixture.tsx": [
    [
      "setTimeout(() => setLanded(true), 20)",
      "The subject produces a React update for the act-rule test.",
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
  "web/src/features/refs/mermaid-diagrams.test.tsx": [
    [
      'setTimeout(() => { if (fails) this.emit("error", new Event("error")); else this.emit("message", { data: { ready: true } }); }, FakeWorker.readyDelayMs)',
      "The stub supplies the worker's ready or error event.",
    ],
    [
      'setTimeout(() => { const reply = FakeWorker.answer(request); if (reply !== undefined) this.emit("message", { data: reply }); }, 0)',
      "The stub emits the worker's answer asynchronously.",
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
  "web/src/features/issue-page/slots/failed-read-line.test.tsx": [
    ["window.setTimeout(() => setRefused(true), 40)", "The subject supplies a late refusal."],
  ],
  "web/src/features/issue-page/slots/stage.test.tsx": [
    ["window.setTimeout(() => setRead(true), 20)", "The subject supplies an asynchronous read."],
    [
      "window.setTimeout(() => setRefused(true), 20)",
      "The subject supplies an asynchronous refusal.",
    ],
  ],
  "web/src/features/issue-page/row-tab-stops.test.tsx": [
    [
      "setTimeout(() => setShown(true), 0)",
      "The subject inserts a delayed button into the tab order.",
    ],
  ],
  "web/src/draft-matrix.sign-in.test.tsx": [
    [
      'setTimeout(() => { olderLanded = true; older.resolve(named("alice")); }, OLDER_ANSWER_MS)',
      "The stub replies after the newer sign-in answer on the fake clock.",
    ],
  ],
};

function propertyReceiver(expression: ts.Expression): ts.Expression | undefined {
  return ts.isPropertyAccessExpression(expression) || ts.isElementAccessExpression(expression)
    ? expression.expression
    : undefined;
}

function enclosingBlock(node: ts.Node): ts.Node {
  let scope = node.parent;
  while (!ts.isBlock(scope) && !ts.isSourceFile(scope)) scope = scope.parent;
  return scope;
}

function fixedWaits(source: ts.SourceFile): ts.CallExpression[] {
  const namespaces = new Set<string>();
  const aliases = new Set<string>();
  const resolvers: { name: string; scope: ts.Node }[] = [];
  const resolverObjects: { name: string; scope: ts.Node }[] = [];
  visitSource(source, (node) => {
    if (
      ts.isImportDeclaration(node) &&
      ts.isStringLiteral(node.moduleSpecifier) &&
      /^(?:node:)?timers\/promises$/.test(node.moduleSpecifier.text)
    ) {
      const bindings = node.importClause?.namedBindings;
      if (node.importClause?.name) namespaces.add(node.importClause.name.text);
      if (bindings && ts.isNamespaceImport(bindings)) namespaces.add(bindings.name.text);
      if (bindings && ts.isNamedImports(bindings)) {
        for (const binding of bindings.elements) {
          if ((binding.propertyName ?? binding.name).text === "setTimeout")
            aliases.add(binding.name.text);
        }
      }
    }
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
      name === "waitForTimeout" ||
      (receiver === "Bun" && (name === "sleep" || name === "sleepSync")) ||
      (ts.isIdentifier(callee) && aliases.has(callee.text)) ||
      (name === "setTimeout" && receiver !== undefined && namespaces.has(receiver))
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

function assertNoFixedWaits(lane: string, files: readonly string[]): void {
  if (files.length === 0) throw new Error(`UNKNOWN: no ${lane} files read for fixed waits`);
  let sites = 0;
  const failures: string[] = [];
  for (const file of files) {
    const source = parseSource(file, readFileSync(join(dispatchDir, file), "utf8"));
    const allowed = new Set(subjects[file]?.map(([call]) => call));
    for (const wait of fixedWaits(source)) {
      sites += 1;
      const text = wait.getText(source).replace(/\s+/g, " ");
      if (allowed.delete(text)) continue;
      // This timer is the other branch of a race, not a sleep. The future shared
      // poll's setInterval is not a fixed wait either: it stops when its fact holds.
      if (
        file === "e2e/__tests__/bounded-subprocess.ts" &&
        text ===
          "setTimeout( () => timeUp.resolve(pastDeadline), Math.max(0, deadline - performance.now()) )"
      )
        continue;
      const line = source.getLineAndCharacterOfPosition(wait.getStart(source)).line + 1;
      failures.push(`${file}:${line} ${text}`);
    }
  }
  console.log(`${lane}: walked ${files.length} files and read ${sites} fixed-wait candidate sites`);
  if (failures.length > 0) throw new Error(`Fixed waits:\n${failures.join("\n")}`);
}

test("no web/src test or helper file waits a fixed time", () => {
  const files = sourceFiles(join(dispatchDir, "web/src"), {
    directory: (name) => name !== "node_modules" && !name.startsWith("."),
    file: (name) => /\.tsx?$/i.test(name) || collectedTestFile.test(name),
  });
  assertNoFixedWaits(
    "web/src",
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
