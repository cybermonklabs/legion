import { expect, jest, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { markRow, useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { timeLeft } from "@legion/test-fixtures/wait";
import { configure, getConfig, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import ts from "typescript";
import { sourceFiles } from "../../../e2e/source-files";
import { definedPeriods } from "../lib/periods";
import {
  collectedTestFile,
  findClockMoversInSources,
  findClockMoversInVirtualFiles,
  memberName,
  parseListedClockMovers,
  parseSource,
  visitSource,
} from "./clock-movers";
import { decide, isCountedTimerArm } from "./timer-crossings";

const dispatchDir = resolve(import.meta.dir, "../../..");
const webSrc = join(dispatchDir, "web/src");
const registry = join(webSrc, "lib/periods.ts");
const setup = join(import.meta.dir, "setup.ts");
const makeDirectory = temporaryDirectories("dispatch-timer-inventory");
const fixturePackage = resolve(dispatchDir, "../test-fixtures/src/row-deadline.ts");
const waitBudget = 5_000;
const waitRefusal =
  /(?:deadline|guard).*(?:refus|left)|(?:no(?:t enough)? time left|refus).*(?:deadline|guard)/i;

const directory = (name: string) => name !== "node_modules" && !name.startsWith(".");
const parsedSources = new Map<string, ts.SourceFile>();
let webFiles: string[] | undefined;
let webClockMovers: string[] | undefined;
let productAnalysis: PeriodAnalysis | undefined;

function sourceAt(file: string): ts.SourceFile {
  const existing = parsedSources.get(file);
  if (existing) return existing;
  const source = parseSource(file, readFileSync(file, "utf8"));
  parsedSources.set(file, source);
  return source;
}

function webSourceFiles(): readonly string[] {
  webFiles ??= sourceFiles(webSrc, {
    directory,
    file: (name) => /\.tsx?$/i.test(name) || collectedTestFile.test(name),
  });
  return webFiles;
}

function clockMovers(): readonly string[] {
  webClockMovers ??= findClockMoversInSources(
    new Map(webSourceFiles().map((file) => [`web/src/${file}`, sourceAt(join(webSrc, file))]))
  );
  return webClockMovers;
}

const timingKeys = new Set([
  "refetchInterval",
  "retryDelay",
  "isScrollingResetDelay",
  "staleTime",
  "gcTime",
  "deadlineMs",
  "timeoutMs",
  "touchSelectionSettleMs",
]);
const comparisons = new Set([
  ts.SyntaxKind.LessThanToken,
  ts.SyntaxKind.LessThanEqualsToken,
  ts.SyntaxKind.GreaterThanToken,
  ts.SyntaxKind.GreaterThanEqualsToken,
]);

function unwrap(expression: ts.Expression): ts.Expression {
  while (
    ts.isParenthesizedExpression(expression) ||
    ts.isAsExpression(expression) ||
    ts.isNonNullExpression(expression) ||
    ts.isSatisfiesExpression(expression) ||
    ts.isTypeAssertionExpression(expression)
  ) {
    expression = expression.expression;
  }
  return expression;
}

function disabled(expression: ts.Expression): boolean {
  const value = unwrap(expression);
  return (
    (ts.isNumericLiteral(value) && Number(value.text) === 0) ||
    value.kind === ts.SyntaxKind.FalseKeyword ||
    value.kind === ts.SyntaxKind.NullKeyword ||
    /^(?:undefined|Infinity|Number\.POSITIVE_INFINITY)$/.test(value.getText())
  );
}

function propertyName(name: ts.PropertyName): string | undefined {
  if (ts.isIdentifier(name) || ts.isStringLiteral(name)) return name.text;
  if (ts.isComputedPropertyName(name) && ts.isStringLiteral(name.expression))
    return name.expression.text;
  return undefined;
}

function location(node: ts.Node): string {
  const source = node.getSourceFile();
  const line = source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  return `${relative(dispatchDir, source.fileName)}:${line}`;
}

function propertyObject(expression: ts.Expression): ts.Expression | undefined {
  return ts.isPropertyAccessExpression(expression) || ts.isElementAccessExpression(expression)
    ? expression.expression
    : undefined;
}

function productSources() {
  const files = webSourceFiles()
    .filter(
      (name) =>
        /\.tsx?$/.test(name) &&
        !collectedTestFile.test(name) &&
        !/^__tests__\/|fixture|\.d\.ts$/i.test(name)
    )
    .map((name) => join(webSrc, name));
  if (files.length === 0) throw new Error("UNKNOWN: no web/src product files read");
  const options: ts.CompilerOptions = {
    target: ts.ScriptTarget.ESNext,
    module: ts.ModuleKind.ESNext,
    jsx: ts.JsxEmit.Preserve,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    noLib: true,
    types: [],
  };
  const host = ts.createCompilerHost(options);
  const fileExists = host.fileExists;
  host.fileExists = (file) => file.startsWith(`${webSrc}/`) && fileExists(file);
  const getSourceFile = host.getSourceFile;
  host.getSourceFile = (file, ...args) => {
    if (file.startsWith(`${webSrc}/`) && fileExists(file)) return sourceAt(file);
    return getSourceFile(file, ...args);
  };
  const program = ts.createProgram(files, options, host);
  return { program, sources: files.flatMap((file) => program.getSourceFile(file) ?? []) };
}

type PeriodAnalysis = {
  sources: readonly ts.SourceFile[];
  definitions: ReadonlySet<string>;
  registered(expression: ts.Expression): boolean;
  clock(expression: ts.Expression): boolean;
  elapsed(expression: ts.Expression): boolean;
};

function periodAnalysis(): PeriodAnalysis {
  const { program, sources } = productSources();
  const checker = program.getTypeChecker();
  const definitions = new Set<string>();
  const calls = new Map<string, ts.CallExpression[]>();
  const optionValues = new Map<string, ts.Expression[]>();

  function declaration(expression: ts.Expression): ts.Declaration | undefined {
    let symbol = checker.getSymbolAtLocation(unwrap(expression));
    if (symbol && (symbol.flags & ts.SymbolFlags.Alias) !== 0)
      symbol = checker.getAliasedSymbol(symbol);
    return symbol?.valueDeclaration ?? symbol?.declarations?.[0];
  }

  function isRegistryCall(node: ts.CallExpression): boolean {
    const target = declaration(node.expression);
    return (
      target !== undefined &&
      target.getSourceFile().fileName === registry &&
      ts.isFunctionDeclaration(target) &&
      /^(definePeriod|defineSchedule)$/.test(target.name?.text ?? "")
    );
  }

  for (const source of sources) {
    const registryNames = new Set(["definePeriod", "defineSchedule"]);
    for (const statement of source.statements) {
      if (!ts.isImportDeclaration(statement)) continue;
      const bindings = statement.importClause?.namedBindings;
      if (!bindings || !ts.isNamedImports(bindings)) continue;
      for (const binding of bindings.elements) {
        if (binding.propertyName && registryNames.has(binding.propertyName.text))
          registryNames.add(binding.name.text);
      }
    }
    visitSource(source, (node) => {
      if (!ts.isCallExpression(node)) return;
      const name = memberName(node.expression);
      if (name !== undefined) {
        const list = calls.get(name);
        if (list) list.push(node);
        else calls.set(name, [node]);
      }
      if (name && registryNames.has(name) && isRegistryCall(node)) definitions.add(source.fileName);
    });
  }

  for (const source of sources) {
    visitSource(source, (node) => {
      if (
        (!ts.isPropertyAssignment(node) && !ts.isMethodDeclaration(node)) ||
        !ts.isObjectLiteralExpression(node.parent)
      )
        return;
      const name = propertyName(node.name);
      if (name !== "limitMs") return;
      const prior = optionValues.get(name) ?? [];
      const value = ts.isPropertyAssignment(node) ? [node.initializer] : returnedValues(node);
      prior.push(...value);
      optionValues.set(name, prior);
    });
  }

  // A delay may come through a local forwarding parameter, or through each value
  // of a registered schedule. No caller is inferred from comments or spelling alone.
  function supplied(parameter: ts.ParameterDeclaration): readonly ts.Expression[] {
    const owner = parameter.parent;
    const index = owner.parameters.indexOf(parameter);
    if (
      (ts.isArrowFunction(owner) || ts.isFunctionExpression(owner)) &&
      ts.isCallExpression(owner.parent) &&
      index === 0 &&
      ts.isPropertyAccessExpression(owner.parent.expression) &&
      owner.parent.expression.name.text === "map"
    ) {
      return [owner.parent.expression.expression];
    }
    if (
      ts.isArrowFunction(owner) &&
      ts.isBinaryExpression(owner.parent.parent) &&
      ts.isVariableDeclaration(owner.parent.parent.parent) &&
      ts.isIdentifier(owner.parent.parent.parent.name)
    ) {
      // keymap's fallback scheduler calls window.setTimeout with the caller's delay.
      const variable = owner.parent.parent.parent;
      if (
        variable.name.getText() === "schedule" &&
        owner.body.getText().startsWith("window.setTimeout(")
      ) {
        return (calls.get("schedule") ?? []).flatMap((call) => call.arguments[index] ?? []);
      }
    }
    const ownerName = owner.name && memberName(owner.name as ts.Expression);
    if (!ownerName) {
      if (
        parameter.name.getText() === "timeoutMs" &&
        parameter.getSourceFile().fileName.endsWith("/pending-waiter.ts")
      ) {
        return (calls.get("whenSent") ?? []).flatMap((call) =>
          call.getSourceFile().fileName.endsWith("/margin-context.tsx")
            ? (call.arguments[0] ?? [])
            : []
        );
      }
      return [];
    }
    return (calls.get(ownerName) ?? []).flatMap((call) => {
      const argument = call.arguments[index];
      return argument && declaration(call.expression) === owner ? [argument] : [];
    });
  }

  function registered(expression: ts.Expression, seen = new Set<ts.Node>()): boolean {
    const value = unwrap(expression);
    if (seen.has(value)) return false;
    // These values are already supplied by the browser suite, an editor host, or the
    // server's Retry-After header. Their product fallbacks still have to register.
    if (ts.isPropertyAccessExpression(value)) {
      const file = value.getSourceFile().fileName;
      if (
        (file.endsWith("/features/refs/agent-registry.ts") &&
          value.getText() === "window.__dispatchAgentRegistryPollMs") ||
        (file.endsWith("/features/doc/editor.ts") &&
          value.getText() === "options.touchSelectionSettleMs") ||
        (file.endsWith("/features/writes/keyed-write.ts") &&
          value.getText() === "error.retryAfterMs")
      ) {
        return true;
      }
    }
    seen.add(value);
    try {
      if (ts.isConditionalExpression(value)) {
        return [value.whenTrue, value.whenFalse].every(
          (branch) => disabled(branch) || registered(branch, seen)
        );
      }
      if (ts.isBinaryExpression(value)) {
        if (
          value.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken ||
          value.operatorToken.kind === ts.SyntaxKind.BarBarToken
        ) {
          return [value.left, value.right].every(
            (branch) => disabled(branch) || registered(branch, seen)
          );
        }
        return registered(value.left, seen) || registered(value.right, seen);
      }
      if (ts.isElementAccessExpression(value)) return registered(value.expression, seen);
      if (ts.isArrowFunction(value) || ts.isFunctionExpression(value)) {
        const results = returnedValues(value);
        return (
          results.length > 0 &&
          results.every((result) => disabled(result) || registered(result, seen))
        );
      }
      if (ts.isCallExpression(value)) {
        if (isRegistryCall(value)) return true;
        if (registered(value.expression, seen)) return true;
        if (value.expression.getText() === "this.policy.limitMs") {
          const providers = optionValues.get("limitMs") ?? [];
          return providers.length > 0 && providers.every((provider) => registered(provider, seen));
        }
        // Numeric transformations (clamping, jitter, duration conversion) can use
        // ordinary scalars in addition to the registered duration they transform.
        if (
          value.expression.getText().startsWith("Math.") ||
          /^(?:jitter|jittered)$/.test(memberName(value.expression) ?? "")
        ) {
          return value.arguments.some((argument) => registered(argument, seen));
        }
        return false;
      }
      if (ts.isIdentifier(value) || ts.isPropertyAccessExpression(value)) {
        const target = declaration(value);
        if (target && ts.isParameter(target)) {
          if (target.initializer) return registered(target.initializer, seen);
          const inputs = supplied(target);
          return (
            (inputs.length > 0 || target.questionToken !== undefined) &&
            inputs.every((input) => disabled(input) || registered(input, seen))
          );
        }
        if (target && ts.isBindingElement(target)) {
          if (target.initializer) return registered(target.initializer, seen);
          // The public API accepts an explicit write deadline; its `deadlineMs` property
          // assignments are checked at each construction in the timing-site walk.
          return (
            target.name.getText() === "deadlineMs" &&
            target.getSourceFile().fileName.endsWith("/api/client.ts") &&
            ts.isParameter(target.parent.parent) &&
            target.parent.parent.type?.getText() === "WriteBounds"
          );
        }
        if (
          target &&
          (ts.isVariableDeclaration(target) ||
            ts.isPropertyAssignment(target) ||
            ts.isPropertyDeclaration(target))
        ) {
          return target.initializer !== undefined && registered(target.initializer, seen);
        }
        if (ts.isPropertyAccessExpression(value)) {
          // A local retry policy returns a record; trace this field through each value it returns.
          const record = declaration(value.expression);
          if (
            record &&
            ts.isVariableDeclaration(record) &&
            record.initializer &&
            ts.isCallExpression(record.initializer)
          ) {
            const policy = declaration(record.initializer.expression);
            if (policy && ts.isFunctionDeclaration(policy)) {
              const results = returnedValues(policy).filter((result) => !disabled(result));
              return (
                results.length > 0 &&
                results.every((result) => {
                  if (!ts.isObjectLiteralExpression(result)) return false;
                  const field = result.properties.find(
                    (field) => field.name && propertyName(field.name) === value.name.text
                  );
                  return Boolean(
                    field && ts.isPropertyAssignment(field) && registered(field.initializer, seen)
                  );
                })
              );
            }
          }
        }
        if (target && (ts.isFunctionDeclaration(target) || ts.isMethodDeclaration(target))) {
          const results = returnedValues(target);
          return (
            results.length > 0 &&
            results.every((result) => disabled(result) || registered(result, seen))
          );
        }
      }
      return false;
    } finally {
      seen.delete(value);
    }
  }

  function clock(expression: ts.Expression, seen = new Set<ts.Expression>()): boolean {
    const value = unwrap(expression);
    if (seen.has(value)) return false;
    if (ts.isCallExpression(value) && /^(Date|performance)\.now$/.test(value.expression.getText()))
      return true;
    if (!ts.isIdentifier(value)) return false;
    seen.add(value);
    const target = declaration(value);
    return (
      target !== undefined &&
      ((ts.isParameter(target) && value.text === "now") ||
        ((ts.isVariableDeclaration(target) || ts.isParameter(target)) &&
          target.initializer !== undefined &&
          clock(target.initializer, seen)))
    );
  }

  function elapsed(expression: ts.Expression, seen = new Set<ts.Expression>()): boolean {
    const value = unwrap(expression);
    if (seen.has(value)) return false;
    seen.add(value);
    if (ts.isBinaryExpression(value) && value.operatorToken.kind === ts.SyntaxKind.MinusToken)
      return clock(value.left);
    if (ts.isIdentifier(value)) {
      const target = declaration(value);
      return (
        target !== undefined &&
        ts.isVariableDeclaration(target) &&
        target.initializer !== undefined &&
        elapsed(target.initializer, seen)
      );
    }
    if (
      ts.isCallExpression(value) &&
      /^(?:Math\.max|Math\.min)$/.test(value.expression.getText())
    ) {
      return value.arguments.some((argument) => elapsed(argument, seen));
    }
    return false;
  }

  return { sources, definitions, registered, clock, elapsed };
}

function returnedValues(fn: ts.FunctionLikeDeclaration): ts.Expression[] {
  if (!fn.body) return [];
  if (!ts.isBlock(fn.body)) return [fn.body];
  const values: ts.Expression[] = [];
  const visit = (node: ts.Node): void => {
    if (ts.isFunctionLike(node)) return;
    if (ts.isReturnStatement(node) && node.expression) values.push(node.expression);
    ts.forEachChild(node, visit);
  };
  visit(fn.body);
  return values;
}

test("every timer, refetch interval, retry delay and debounce of web/src product code reads a registered period", () => {
  productAnalysis ??= periodAnalysis();
  const { sources, registered, clock, elapsed } = productAnalysis;
  const missing = new Set<string>();
  const requirePeriod = (site: ts.Node, value: ts.Expression | undefined, kind: string): void => {
    if (value !== undefined && !disabled(value) && !registered(value)) {
      missing.add(`${location(site)} ${kind}: ${value.getText().replace(/\s+/g, " ")}`);
    }
  };
  for (const source of sources) {
    visitSource(source, (node) => {
      if (ts.isCallExpression(node)) {
        const name = memberName(node.expression);
        const owner = propertyObject(node.expression)?.getText();
        if (
          (name === "setTimeout" || name === "setInterval") &&
          (owner === undefined || owner === "window" || owner === "globalThis")
        ) {
          requirePeriod(node, node.arguments[1], name);
        }
        if (name === "useSettled") requirePeriod(node, node.arguments[1], name);
        if (name === "whenSent" && source.fileName.endsWith("/margin-context.tsx"))
          requirePeriod(node, node.arguments[0], name);
        if (name === "retryNoRoute" && source.fileName.endsWith("/api/client.ts")) {
          const options = node.arguments[2];
          const usesInjectedWait =
            options &&
            ts.isObjectLiteralExpression(options) &&
            options.properties.some(
              (option) =>
                ts.isPropertyAssignment(option) &&
                propertyName(option.name) === "sleep" &&
                ts.isPropertyAccessExpression(option.initializer) &&
                option.initializer.expression.kind === ts.SyntaxKind.ThisKeyword &&
                option.initializer.name.text === "wait"
            );
          if (!usesInjectedWait) {
            missing.add(`${location(node)} retryNoRoute must read createApiClient's injected wait`);
          }
        }
        if (
          name === "constructProofEditor" &&
          source.fileName.endsWith("/features/doc/editor.ts")
        ) {
          const options = node.arguments[1];
          if (
            !options ||
            !ts.isObjectLiteralExpression(options) ||
            !options.properties.some(
              (option) => option.name && propertyName(option.name) === "touchSelectionSettleMs"
            )
          ) {
            missing.add(
              `${location(node)} constructProofEditor: missing registered touchSelectionSettleMs`
            );
          }
        }
      } else if (ts.isPropertyAssignment(node) || ts.isShorthandPropertyAssignment(node)) {
        const name = propertyName(node.name);
        if (name && timingKeys.has(name))
          requirePeriod(node, ts.isPropertyAssignment(node) ? node.initializer : node.name, name);
      } else if (ts.isParameter(node) && /^(deadlineMs|timeoutMs)$/.test(node.name.getText())) {
        requirePeriod(node, node.initializer, node.name.getText());
      } else if (ts.isBinaryExpression(node)) {
        if (comparisons.has(node.operatorToken.kind)) {
          // formatAskAge's hour and day boundaries select the units in "5m", "2h", or "3d".
          // They format an age for display; they do not decide when to wait, act, or expire.
          const ageDisplay =
            source.fileName.endsWith("/inbox/ask-age.ts") &&
            /^(?:HOUR_MS|2 \* DAY_MS)$/.test(node.right.getText());
          if (!ageDisplay && elapsed(node.left))
            requirePeriod(node, node.right, "elapsed clock comparison");
          if (elapsed(node.right)) requirePeriod(node, node.left, "elapsed clock comparison");
        }
        if (node.operatorToken.kind === ts.SyntaxKind.PlusToken) {
          if (clock(node.left)) requirePeriod(node, node.right, "absolute clock deadline");
          if (clock(node.right)) requirePeriod(node, node.left, "absolute clock deadline");
        }
      }
    });
  }
  if (missing.size > 0)
    throw new Error(`Timing sites without a registered period:\n${[...missing].sort().join("\n")}`);
});

test("each registered period is injected and crossed by a web/src test row", async () => {
  productAnalysis ??= periodAnalysis();
  const { definitions } = productAnalysis;
  // The declarations live with their product readers. Import those modules so the
  // census checks the actual registry, not just the number of define calls in source.
  for (const file of definitions) await import(file);
  const names = new Set(definedPeriods().map(({ name }) => name));
  if (names.size === 0) throw new Error("web/src product registered no periods");
  for (const file of clockMovers()) {
    const source = sourceAt(join(dispatchDir, file));
    visitSource(source, (node) => {
      if (!ts.isCallExpression(node) || memberName(node.expression) !== "setPeriodForTests") return;
      const name = node.arguments[0];
      if (name && ts.isStringLiteralLike(name)) names.delete(name.text);
    });
  }
  if (names.size > 0)
    throw new Error(`Periods no clock-moving test injects:\n${[...names].sort().join("\n")}`);
});

function constantNumber(source: ts.SourceFile) {
  const values = new Map<string, ts.Expression>();
  visitSource(source, (node) => {
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer &&
      ts.isVariableDeclarationList(node.parent) &&
      (node.parent.flags & ts.NodeFlags.Const) !== 0
    ) {
      values.set(node.name.text, node.initializer);
    }
  });
  function read(input: ts.Expression, seen = new Set<string>()): number | undefined {
    const expression = unwrap(input);
    if (ts.isNumericLiteral(expression)) return Number(expression.text);
    if (ts.isIdentifier(expression)) {
      if (seen.has(expression.text)) return undefined;
      const bound = values.get(expression.text);
      if (!bound) return undefined;
      seen.add(expression.text);
      const number = read(bound, seen);
      seen.delete(expression.text);
      return number;
    }
    if (ts.isBinaryExpression(expression)) {
      const left = read(expression.left, seen);
      const right = read(expression.right, seen);
      if (left === undefined || right === undefined) return undefined;
      switch (expression.operatorToken.kind) {
        case ts.SyntaxKind.PlusToken:
          return left + right;
        case ts.SyntaxKind.MinusToken:
          return left - right;
        case ts.SyntaxKind.AsteriskToken:
          return left * right;
        case ts.SyntaxKind.SlashToken:
          return left / right;
        case ts.SyntaxKind.AsteriskAsteriskToken:
          return left ** right;
      }
    }
    return undefined;
  }
  return read;
}

test("setup.ts sets asyncUtilTimeout to one fixed constant of at most 5000 ms and no web/src test passes a timeout above 5000 ms", () => {
  const setupSource = sourceAt(setup);
  const setupNumber = constantNumber(setupSource);
  const failures: string[] = [];
  const budgets = new Set<number>();
  visitSource(setupSource, (node) => {
    if (!ts.isPropertyAssignment(node) && !ts.isShorthandPropertyAssignment(node)) return;
    if (propertyName(node.name) !== "asyncUtilTimeout") return;
    const amount = ts.isPropertyAssignment(node) ? node.initializer : node.name;
    const ms = setupNumber(amount);
    if (ms === undefined || ms <= 0 || ms > waitBudget)
      failures.push(`${location(node)} asyncUtilTimeout: ${amount.getText()}`);
    else budgets.add(ms);
  });
  if (budgets.size !== 1)
    failures.push(
      "setup.ts must configure exactly one fixed asyncUtilTimeout value at or below 5000 ms"
    );
  for (const file of webSourceFiles()) {
    if (!collectedTestFile.test(file)) continue;
    const source = sourceAt(join(webSrc, file));
    const read = constantNumber(source);
    visitSource(source, (node) => {
      if (
        !ts.isCallExpression(node) ||
        !/^(?:waitFor|waitForElementToBeRemoved|find(?:All)?By\w+)$/.test(
          memberName(node.expression) ?? ""
        )
      )
        return;
      for (const argument of node.arguments.slice(1)) {
        const value = unwrap(argument);
        if (!ts.isObjectLiteralExpression(value)) continue;
        for (const property of value.properties) {
          if (
            (!ts.isPropertyAssignment(property) && !ts.isShorthandPropertyAssignment(property)) ||
            propertyName(property.name) !== "timeout"
          )
            continue;
          const ms = read(ts.isPropertyAssignment(property) ? property.initializer : property.name);
          if (ms !== undefined && ms > waitBudget)
            failures.push(`${location(property)} ${node.expression.getText()} timeout: ${ms} ms`);
        }
      }
    });
  }
  if (failures.length > 0) throw new Error(`Testing Library wait budgets:\n${failures.join("\n")}`);
});

test("setup.ts's head comment lists exactly the test files of web/src that move a clock", () => {
  const actual = clockMovers();
  const listed = parseListedClockMovers(sourceAt(setup).text);
  const actualSet = new Set(actual);
  const listedSet = new Set(listed);
  const missing = actual.filter((file) => !listedSet.has(file));
  const extra = listed.filter((file) => !actualSet.has(file));
  if (
    missing.length > 0 ||
    extra.length > 0 ||
    listed.length !== listedSet.size ||
    actual.length === 0
  ) {
    throw new Error(
      `setup.ts lists ${listed.length} of ${actual.length} clock movers.\nMissing (${missing.length}):\n${missing.join("\n")}\nExtra (${extra.length}):\n${extra.join("\n")}\nDuplicates: ${listed.length - listedSet.size}`
    );
  }
});

test("a file that moves a clock through a helper of its own is in the set", () => {
  expect(
    findClockMoversInVirtualFiles(
      new Map([
        ["web/src/widget.test.ts", 'import { turn } from "./widget-helper.js"; turn();'],
        ["web/src/widget-helper.ts", 'export { tick as turn } from "./support/";'],
        [
          "web/src/support/index.ts",
          'import "../widget-helper"; export { tick } from "../__tests__/fake-clock";',
        ],
        [
          "web/src/__tests__/fake-clock.ts",
          "export const tick = () => jest.advanceTimersByTime(10);",
        ],
      ])
    )
  ).toEqual(["web/src/widget.test.ts"]);
});

test("a file that calls setSystemTime or spies on Date.now or performance.now is in the set", () => {
  expect(
    findClockMoversInVirtualFiles(
      new Map([
        ["web/src/date.test.ts", 'spyOn(Date, "now");'],
        ["web/src/performance.test.tsx", 'tools.spyOn(performance, "now");'],
        ["web/src/system.spec.ts", "jest.setSystemTime(42);"],
        ["web/src/other.test.ts", 'spyOn(other, "now"); spyOn(Date, "parse");'],
      ])
    )
  ).toEqual(["web/src/date.test.ts", "web/src/performance.test.tsx", "web/src/system.spec.ts"]);
});

test("a file that names useFakeTimers in a comment alone is not", () => {
  expect(
    findClockMoversInVirtualFiles(
      new Map([
        ["web/src/only-comment.test.ts", "// jest.useFakeTimers();"],
        ["web/src/only-string.test.ts", 'const text = "advanceTimersByTime(200)";'],
      ])
    )
  ).toEqual([]);
});

test("setup.ts gives a real-clock wait one fixed budget of at most 5000 ms", async () => {
  expect(timeLeft()).toBeGreaterThan(waitBudget);
  const original = getConfig().asyncUtilTimeout;
  const react = globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean };
  const priorAct = react.IS_REACT_ACT_ENVIRONMENT;
  try {
    react.IS_REACT_ACT_ENVIRONMENT = true;
    const read = await waitFor(() => ({
      budget: getConfig().asyncUtilTimeout,
      act: react.IS_REACT_ACT_ENVIRONMENT,
    }));
    expect(read).toEqual({ budget: waitBudget, act: false });
    expect(react.IS_REACT_ACT_ENVIRONMENT).toBe(true);
  } finally {
    if (priorAct === undefined) delete react.IS_REACT_ACT_ENVIRONMENT;
    else react.IS_REACT_ACT_ENVIRONMENT = priorAct;
    configure({ asyncUtilTimeout: original });
  }
});

test("setup.ts refuses a real-clock wait that starts with no time left", async () => {
  const original = getConfig().asyncUtilTimeout;
  useRowGuard(1);
  try {
    expect(timeLeft()).toBe(0);
    let ran = false;
    await expect(
      waitFor(() => {
        ran = true;
      })
    ).rejects.toThrow(waitRefusal);
    expect(ran).toBe(false);
  } finally {
    markRow();
    configure({ asyncUtilTimeout: original });
  }
});

test("setup.ts refuses a real-clock user action that starts with no time left", async () => {
  const original = getConfig().asyncUtilTimeout;
  const button = document.createElement("button");
  document.body.append(button);
  let clicked = false;
  button.addEventListener("click", () => {
    clicked = true;
  });
  const user = userEvent.setup();
  useRowGuard(1);
  try {
    expect(timeLeft()).toBe(0);
    await expect(user.click(button)).rejects.toThrow(waitRefusal);
    expect(clicked).toBe(false);
  } finally {
    markRow();
    button.remove();
    configure({ asyncUtilTimeout: original });
  }
});

test("setup.ts refuses a real-clock wait that could outlast the row's guard", async () => {
  const original = getConfig().asyncUtilTimeout;
  useRowGuard(3_000);
  try {
    const left = timeLeft();
    expect(left).toBeGreaterThan(0);
    expect(left).toBeLessThan(2_500);
    let ran = false;
    await expect(
      waitFor(() => {
        ran = true;
        throw new Error("the condition is never satisfied");
      })
    ).rejects.toThrow(waitRefusal);
    expect(ran).toBe(false);
  } finally {
    markRow();
    configure({ asyncUtilTimeout: original });
  }
});

test("setup.ts gives a fake-clock wait the same budget and reads no time left", async () => {
  const original = getConfig().asyncUtilTimeout;
  jest.useFakeTimers();
  try {
    expect(() => timeLeft()).toThrow();
    const start = Date.now();
    const budget = await waitFor(() => {
      expect(Date.now()).toBeGreaterThan(start);
      return getConfig().asyncUtilTimeout;
    });
    expect(budget).toBe(waitBudget);
  } finally {
    jest.useRealTimers();
    configure({ asyncUtilTimeout: original });
  }
});

const stacks: readonly [
  name: string,
  kind: string,
  delay: number,
  counted: boolean,
  site?: string,
][] = [
  ["product-direct", "product", 1_000, true, "web/src/features/search/opened-hits.ts:61"],
  ["product-react-effect", "product", 400, true, "web/src/features/issue/RelatedItems.tsx:30"],
  [
    "product-contracts",
    "product",
    1_000,
    true,
    "packages/contracts/src/dispatch-api-constants.ts:858",
  ],
  ["product-computed-zero", "product", 0, true, "web/src/features/doc/ProofDocument.tsx:1014"],
  [
    "product-literal-zero",
    "product",
    0,
    false,
    "web/src/features/shell/DeploymentResilience.tsx:343",
  ],
  [
    "tanstack-gc",
    "tanstack",
    300_000,
    true,
    "tanstack:@tanstack/query-core/build/modern/removable.js:12",
  ],
  [
    "tanstack-retry-sleep-zero",
    "tanstack",
    0,
    true,
    "tanstack:@tanstack/query-core/build/modern/utils.js:132",
  ],
  ["library-milkdown", "library @milkdown/ctx", 3_000, false],
  ["library-lodash-under-editor", "library lodash-es/debounce.js", 250, false],
  ["library-testing-library", "library @testing-library/dom", 1_000, false],
  ["library-happy-dom-own-timer", "library happy-dom/lib", 1, false],
  ["test-own-timer", "test", 100, false],
  ["unknown-frame", "no frame", 1, false],
];

const readStack = (name: string) =>
  readFileSync(join(import.meta.dir, "fixtures/timer-stacks", `${name}.txt`), "utf8");

// The captured stacks keep their original frames. For AST classification use the current
// line of the same call: inserting an import can move the timer without changing its delay.
function currentZeroDelayArm(
  name: string,
  stack: string,
  site: string
): { stack: string; site: string } {
  const file = site.slice(0, site.lastIndexOf(":"));
  const source = sourceAt(join(dispatchDir, file));
  const arms: ts.CallExpression[] = [];
  visitSource(source, (node) => {
    if (!ts.isCallExpression(node) || node.expression.getText() !== "window.setTimeout") return;
    if (name === "product-computed-zero") {
      if (
        ts.findAncestor(
          node,
          (ancestor) =>
            ts.isPropertyAssignment(ancestor) && propertyName(ancestor.name) === "onOutsideSchema"
        )
      )
        arms.push(node);
    } else if (node.arguments[0]?.getText().includes("markdownEngine.warmMarkdownRenderer(")) {
      arms.push(node);
    }
  });
  const arm = arms[0];
  if (arms.length !== 1 || !arm)
    throw new Error(`Expected one call for ${name} in ${file}; found ${arms.length}`);
  const line = source.getLineAndCharacterOfPosition(arm.getStart(source)).line + 1;
  const current = `${file}:${line}`;
  return { stack: stack.replace(`${site}:`, `${current}:`), site: current };
}

for (const [name, kind, delay, counted, site] of stacks) {
  test(`decide reads ${name} as ${kind}`, () => {
    const stack = readStack(name);
    const result = site === undefined ? { kind } : { kind, site };
    expect(decide(stack)).toEqual(result);
    if (kind === "product" && delay === 0 && site !== undefined) {
      const current = currentZeroDelayArm(name, stack, site);
      expect(isCountedTimerArm(current.stack, delay)).toEqual({
        kind,
        site: current.site,
        counted,
      });
    } else {
      expect(isCountedTimerArm(stack, delay)).toEqual({ ...result, counted });
    }
  });
}

test("decide treats product-literal-zero as a turn and product-computed-zero as counted", () => {
  for (const name of ["product-literal-zero", "product-computed-zero"]) {
    const stack = readStack(name);
    const { site } = decide(stack);
    if (site === undefined) throw new Error(`No product arm in ${name}`);
    expect(isCountedTimerArm(currentZeroDelayArm(name, stack, site).stack, 0).counted).toBe(
      name === "product-computed-zero"
    );
  }
});

test("decide reads unknown-frame as no product timer", () => {
  expect(isCountedTimerArm(readStack("unknown-frame"), 1)).toEqual({
    kind: "no frame",
    counted: false,
  });
  expect(isCountedTimerArm(undefined, 1)).toEqual({ kind: "no stack", counted: false });
});

type ChildRun = { code: number; output: string };

async function runPlanted(name: string, text: string): Promise<ChildRun> {
  const path = join(makeDirectory(), name);
  writeFileSync(path, text);
  const { FORCE_COLOR: _forceColor, DISPATCH_TIMER_STACK_DUMP: _dump, ...env } = process.env;
  const child = Bun.spawn(
    [
      process.execPath,
      "test",
      "--timeout",
      "10000",
      "--preload",
      join(import.meta.dir, "timer-crossings.ts"),
      "--preload",
      join(import.meta.dir, "register-dom.ts"),
      "--preload",
      setup,
      "--preload",
      fixturePackage,
      `./${relative(dispatchDir, path)}`,
    ],
    {
      cwd: dispatchDir,
      env: { ...env, NO_COLOR: "1" },
      stderr: "pipe",
      stdout: "pipe",
      timeout: 15_000,
    }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { code, output: `${stdout}${stderr}` };
}

function requireArmFailure(child: ChildRun, site: RegExp): void {
  expect(child.output).toMatch(/Product timers fired on the real clock:/);
  expect(child.output).toMatch(site);
  expect(child.output).toMatch(/1 fail/);
  expect(child.code).toBe(1);
}

function requireChildPass(child: ChildRun): void {
  if (child.code !== 0) throw new Error(child.output);
  expect(child.output).toMatch(/1 pass/);
  expect(child.output).not.toContain("Product timers fired on the real clock:");
}

for (const delay of [1, 0]) {
  test(`planted retryDelay: ${delay} fails on the real clock and passes when the fake clock crosses it`, async () => {
    const query = Bun.resolveSync("@tanstack/react-query", dispatchDir);
    const row = (fake: boolean) => `
      import { expect, jest, test } from "bun:test";
      import { QueryClient } from ${JSON.stringify(query)};
      test("planted retry", async () => {
        ${fake ? "jest.useFakeTimers();" : ""}
        const client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity, retry: 1, retryDelay: ${delay} } } });
        try {
          let attempts = 0;
          const result = client.fetchQuery({ queryKey: ["planted-retry"], queryFn: async () => {
            if (++attempts === 1) throw new Error("retry me");
            return "retried";
          } });
          ${fake ? "for (let round = 0; attempts < 2 && round < 20; round++) { await Promise.resolve(); jest.advanceTimersByTime(1); }" : ""}
          expect(await result).toBe("retried");
          expect(attempts).toBe(2);
        } finally {
          client.clear();
          ${fake ? "jest.useRealTimers();" : ""}
        }
      });`;
    requireArmFailure(
      await runPlanted("retry.test.ts", row(false)),
      new RegExp(`tanstack:@tanstack/query-core/build/modern/utils\\.js:\\d+ \\(${delay} ms\\)`)
    );
    requireChildPass(await runPlanted("retry.test.ts", row(true)));
  });
}

function productTimerRow(fake: boolean): string {
  const module = join(webSrc, "features/shell/sign-in-channel.ts");
  // The other tab never answers. Only the product's own timer can finish the ask.
  return `
    import { expect, jest, test } from "bun:test";
    import { SignInChannel } from ${JSON.stringify(module)};
    test("planted product timer", async () => {
      ${fake ? "jest.useFakeTimers();" : ""}
      const channel = Object.assign(new EventTarget(), { postMessage() {} });
      try {
        const signIn = new SignInChannel(channel, undefined);
        channel.dispatchEvent(new MessageEvent("message", { data: { tab: "silent", here: true } }));
        const answer = signIn.unsentElsewhere("alice", 1);
        ${fake ? "jest.advanceTimersByTime(1);" : ""}
        expect(await answer).toEqual({ unanswered: true, unsent: [] });
      } finally {
        ${fake ? "jest.useRealTimers();" : ""}
      }
    });`;
}

const productTimerSite = /web\/src\/features\/shell\/sign-in-channel\.ts:\d+ \(1 ms\)/;

test("a planted product timer fails on the real clock and passes when the fake clock crosses it", async () => {
  requireArmFailure(await runPlanted("product.test.ts", productTimerRow(false)), productTimerSite);
  requireChildPass(await runPlanted("product.test.ts", productTimerRow(true)));
});

test("the same real-clock product timer passes in a fixture and fails in a collected test", async () => {
  const row = productTimerRow(false);
  requireChildPass(await runPlanted("product.fixture.tsx", row));
  requireArmFailure(await runPlanted("product.test.tsx", row), productTimerSite);
});
