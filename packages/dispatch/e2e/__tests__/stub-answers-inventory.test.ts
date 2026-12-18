/** Class-level invariants over `e2e/stub/answers/` and every `e2e/*.stub.e2e.ts` file, in the
 *  rows 1-9 below.
 *
 *  A check whose class counts zero members fails plainly with `UNKNOWN`. */
import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { issueClaimEventPayloadFields } from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import Ajv2020 from "ajv/dist/2020";
import ts from "typescript";

import {
  pairField,
  TREE_HOLDERS,
  TREE_PAIR_KINDS,
  TREE_PAIRS,
} from "../../web/src/__tests__/tree-pairs";
import { isStubAnswer } from "../stub/answers/answer";
import { buildDocState } from "../stub/answers/builders/doc";
import { compareAnswer, resolveJsonPointer } from "../stub/answers/compare";
import { inventory, inventoryById } from "../stub/answers/inventory";
import { matchRouteTemplate } from "../stub/answers/match";
import {
  boundReads,
  findWriteLine,
  type GuardRequest,
  type ServedAnswer,
  type WriteLine,
} from "../stub/answers/readback";
import { rowEntryIds, rows } from "../stub/answers/rows";
import { type RegisteredState, statesById } from "../stub/answers/states";
import {
  type AnswerComparison,
  type HttpEntryRequest,
  type InventoryEntry,
  type RowSpec,
  type StateRelations,
  uniqueIndex,
} from "../stub/answers/types";
import { WRITES_TABLE, type WritesTable } from "../stub/answers/writes";

const dispatchRoot = fileURLToPath(new URL("../..", import.meta.url));
const e2eDir = join(dispatchRoot, "e2e");
const stubFixturePath = resolve(e2eDir, "stub/stub-test.ts");
const openApiPath = fileURLToPath(
  new URL("../../../contracts/schemas/dispatch-openapi.json", import.meta.url)
);
const proxyContractPath = fileURLToPath(
  new URL(
    "../../../envoy/internal/dispatch/githubapi/testdata/proxy-contract.json",
    import.meta.url
  )
);

interface OpenApiOperation {
  responses?: Record<string, { content?: Record<string, { schema?: unknown } | undefined> }>;
}

interface OpenApiDocument {
  paths: Record<string, Record<string, OpenApiOperation | undefined>>;
  components?: { schemas?: Record<string, unknown> };
}

interface ProxyContract {
  prefix: string;
  readable: string;
  referenceGroup: string;
  checkRunsGroup: string;
  checkRunsQuery: string;
  workflowRunsGroup: string;
  workflowRunsQuery: string;
  workflowRunsCommit: string;
}

const openApiDoc = JSON.parse(readFileSync(openApiPath, "utf8")) as OpenApiDocument;
const proxyContract = JSON.parse(readFileSync(proxyContractPath, "utf8")) as ProxyContract;

const githubPrefix = proxyContract.prefix;
const githubReadable = new RegExp(proxyContract.readable);
const checkRunsParameter = new RegExp(proxyContract.checkRunsQuery);
const workflowRunsParameter = new RegExp(proxyContract.workflowRunsQuery);

const LIVE_VIEW_KINDS: Record<string, true> = {
  timeline: true,
  measures: true,
  pipeline: true,
  legion: true,
  legion_issue: true,
  events: true,
  agent: true,
};

const API_ROUTE_MARKERS = ["/api/v1/", "/api/github/", "/auth/whoami", "/ws/live", "/ws/doc/"];
const ASSET_ONLY_PATTERN =
  /(\/assets\/|\.(css|js|mjs|png|jpe?g|svg|woff2?|ico|html?|ttf)(\?|$)|^https?:\/\/[^/]+\/?$)/i;

function failLines(heading: string, lines: readonly string[]): never {
  throw new Error(`${heading}:\n${lines.map((line) => `  - ${line}`).join("\n")}`);
}

/** Lists `e2e/*.stub.e2e.ts` directly from the directory so new files join automatically. */
function listStubSpecFiles(dir: string): string[] {
  return readdirSync(dir)
    .filter((name) => name.endsWith(".stub.e2e.ts"))
    .sort()
    .map((name) => join(dir, name));
}

/** Finds a local binding without confusing same-named variables in different callbacks. */
function localDeclaration(node: ts.Identifier): ts.VariableDeclaration | undefined {
  for (let scope: ts.Node | undefined = node.parent; scope !== undefined; scope = scope.parent) {
    if (
      ts.isFunctionLike(scope) &&
      scope.parameters.some(
        (parameter) => ts.isIdentifier(parameter.name) && parameter.name.text === node.text
      )
    ) {
      return undefined;
    }
    if (!ts.isBlock(scope) && !ts.isSourceFile(scope)) continue;
    for (const statement of scope.statements) {
      if (!ts.isVariableStatement(statement)) continue;
      const declaration = statement.declarationList.declarations.find(
        (held) => ts.isIdentifier(held.name) && held.name.text === node.text
      );
      if (declaration !== undefined) return declaration;
    }
  }
  return undefined;
}

function expressionStaticText(node: ts.Expression): string | undefined {
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
    return node.text;
  }
  if (ts.isIdentifier(node)) {
    const declaration = localDeclaration(node);
    const init = declaration?.initializer;
    if (
      declaration === undefined ||
      (declaration.parent.flags & ts.NodeFlags.Const) === 0 ||
      init === undefined
    )
      return undefined;
    return ts.isStringLiteral(init) || ts.isNoSubstitutionTemplateLiteral(init)
      ? init.text
      : undefined;
  }
  if (ts.isTemplateExpression(node)) {
    return (
      node.head.text +
      node.templateSpans
        .map((span) => (expressionStaticText(span.expression) ?? "*") + span.literal.text)
        .join("")
    );
  }
  if (ts.isRegularExpressionLiteral(node)) {
    return node.text;
  }
  if (
    ts.isNewExpression(node) &&
    ts.isIdentifier(node.expression) &&
    node.expression.text === "RegExp" &&
    node.arguments !== undefined &&
    node.arguments.length > 0
  ) {
    const first = node.arguments[0];
    if (first !== undefined) return expressionStaticText(first);
  }
  return undefined;
}

/** Whether a route pattern passed to `route()` or `routeWebSocket()` can match any of the five
 *  forbidden API/socket prefixes. Pure asset or document-root patterns return false; dynamic or
 *  API-matching patterns return true. */
function patternCanMatchApi(node: ts.Expression, assetIdentifiers: ReadonlySet<string>): boolean {
  if (
    ts.isArrowFunction(node) &&
    !ts.isBlock(node.body) &&
    ts.isBinaryExpression(node.body) &&
    (node.body.operatorToken.kind === ts.SyntaxKind.EqualsEqualsEqualsToken ||
      node.body.operatorToken.kind === ts.SyntaxKind.EqualsEqualsToken)
  ) {
    const { right, left } = node.body;
    const urlName = node.parameters.length === 1 ? node.parameters[0]?.name : undefined;
    // Exempt only `<url>.pathname` against a page asset path: any other property (a query
    // parameter, the search string) can hold the asset text on an API URL.
    const isUrlPathname = (side: ts.Expression): boolean =>
      urlName !== undefined &&
      ts.isIdentifier(urlName) &&
      ts.isPropertyAccessExpression(side) &&
      side.name.text === "pathname" &&
      ts.isIdentifier(side.expression) &&
      side.expression.text === urlName.text;
    const isAsset = (side: ts.Expression): boolean =>
      ts.isIdentifier(side) && assetIdentifiers.has(side.text);
    if ((isAsset(right) && isUrlPathname(left)) || (isAsset(left) && isUrlPathname(right))) {
      return false;
    }
  }
  const staticText = expressionStaticText(node);
  if (staticText === undefined) {
    // Dynamic expression (such as `isLiveSocketUrl` or a variable holding an API route).
    return true;
  }
  // Unescape `\/` from regex literals so `/\/api\/v1\//` matches `/api/v1/`.
  const unescaped = staticText.replaceAll("\\/", "/");
  if (API_ROUTE_MARKERS.some((marker) => unescaped.includes(marker))) {
    return true;
  }
  if (
    unescaped.includes("/api/") ||
    unescaped.includes("/ws/") ||
    unescaped.includes("/auth/") ||
    unescaped === "**/*" ||
    unescaped === "**"
  ) {
    return true;
  }
  if (ASSET_ONLY_PATTERN.test(unescaped)) {
    return false;
  }
  // Unknown regexes and wildcards can match API paths. Only concrete non-API URLs/paths
  // and the asset/root-document patterns above are exempt.
  return ts.isRegularExpressionLiteral(node) || ts.isNewExpression(node) || unescaped.includes("*");
}

function subtreeHasCall(root: ts.Node, methodName: string): boolean {
  let found = false;
  const visit = (node: ts.Node): void => {
    if (found) return;
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.name.text === methodName
    ) {
      found = true;
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(root);
  return found;
}

/** A handler must terminate every request with continue, fallback or abort. A path that
 *  retains the route can supply an answer later, so a pass-through on another path is insufficient. */
function httpHandlerAnswers(handler: ts.Expression): boolean {
  if (!ts.isArrowFunction(handler) && !ts.isFunctionExpression(handler)) return true;
  if (subtreeHasCall(handler.body, "fulfill")) return true;
  const parameter = handler.parameters[0]?.name;
  if (parameter === undefined || !ts.isIdentifier(parameter)) return true;
  const routeName = parameter.text;
  const terminates = (expression: ts.Expression | undefined): boolean => {
    if (expression === undefined) return false;
    if (ts.isAwaitExpression(expression) || ts.isParenthesizedExpression(expression)) {
      return terminates(expression.expression);
    }
    if (ts.isConditionalExpression(expression)) {
      return terminates(expression.whenTrue) && terminates(expression.whenFalse);
    }
    if (ts.isCallExpression(expression) && ts.isPropertyAccessExpression(expression.expression)) {
      const call = expression.expression;
      if (["catch", "finally", "then"].includes(call.name.text)) return terminates(call.expression);
      return (
        ts.isIdentifier(call.expression) &&
        call.expression.text === routeName &&
        ["continue", "fallback", "abort"].includes(call.name.text)
      );
    }
    return false;
  };
  const passes = (statement: ts.Statement, after: boolean): boolean => {
    if (ts.isBlock(statement)) {
      return statement.statements.reduceRight((next, held) => passes(held, next), after);
    }
    if (ts.isReturnStatement(statement)) return terminates(statement.expression);
    if (ts.isExpressionStatement(statement)) return terminates(statement.expression) || after;
    if (ts.isIfStatement(statement)) {
      return (
        passes(statement.thenStatement, after) &&
        (statement.elseStatement === undefined ? after : passes(statement.elseStatement, after))
      );
    }
    if (ts.isVariableStatement(statement) || ts.isEmptyStatement(statement)) return after;
    return false;
  };
  return ts.isBlock(handler.body) ? !passes(handler.body, false) : !terminates(handler.body);
}

/** Whether a `routeWebSocket` handler answers frames on the socket rather than only observing or
 *  closing it. */
function wsHandlerAnswers(handler: ts.Expression): boolean {
  if (!ts.isArrowFunction(handler) && !ts.isFunctionExpression(handler)) {
    return true;
  }
  return subtreeHasCall(handler.body, "send") || subtreeHasCall(handler.body, "onMessage");
}

/** Scans one TypeScript file for row 1 / row 2 violations. */
export function scanFileForDirectRouting(filePath: string, rootDir: string): string[] {
  const sourceText = readFileSync(filePath, "utf8");
  const sourceFile = ts.createSourceFile(filePath, sourceText, ts.ScriptTarget.Latest, true);
  return scanSourceForDirectRouting(sourceFile, rootDir);
}

function scanSourceForDirectRouting(sourceFile: ts.SourceFile, rootDir: string): string[] {
  const rel = relative(rootDir, sourceFile.fileName);
  const violations: string[] = [];
  const assetIdentifiers = new Set<string>();

  const collectAssets = (node: ts.Node): void => {
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer !== undefined
    ) {
      const init = ts.isAwaitExpression(node.initializer)
        ? node.initializer.expression
        : node.initializer;
      if (
        ts.isCallExpression(init) &&
        ts.isIdentifier(init.expression) &&
        init.expression.text === "pageAssetPath"
      ) {
        assetIdentifiers.add(node.name.text);
      }
    }
    ts.forEachChild(node, collectAssets);
  };
  collectAssets(sourceFile);

  const lineOf = (node: ts.Node): number =>
    sourceFile.getLineAndCharacterOfPosition(node.getStart(sourceFile)).line + 1;

  const visit = (node: ts.Node): void => {
    if (ts.isIdentifier(node)) {
      if (node.text === "routeFromHAR" || node.text === "__recordings__") {
        violations.push(`${rel}:${lineOf(node)} names ${node.text}`);
      }
    }
    if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
      if (node.text.includes("routeFromHAR") || node.text.includes("__recordings__")) {
        violations.push(`${rel}:${lineOf(node)} names ${JSON.stringify(node.text)}`);
      }
    }
    if (ts.isTemplateExpression(node)) {
      const parts = [node.head.text, ...node.templateSpans.map((span) => span.literal.text)];
      if (parts.some((p) => p.includes("routeFromHAR") || p.includes("__recordings__"))) {
        violations.push(`${rel}:${lineOf(node)} names routeFromHAR or __recordings__`);
      }
    }
    if (ts.isCallExpression(node)) {
      if (ts.isIdentifier(node.expression) && node.expression.text === "stubbed") {
        if (node.arguments.length > 0) {
          violations.push(`${rel}:${lineOf(node)} calls stubbed(...) with a seed argument`);
        }
      }
      if (ts.isPropertyAccessExpression(node.expression)) {
        const prop = node.expression.name.text;
        const [patternArg, handlerArg] = node.arguments;
        if (prop === "route" && patternArg !== undefined && handlerArg !== undefined) {
          if (patternCanMatchApi(patternArg, assetIdentifiers) && httpHandlerAnswers(handlerArg)) {
            violations.push(
              `${rel}:${lineOf(node)} registers ${node.expression.getText(sourceFile)} answering an API route`
            );
          }
        }
        if (prop === "routeWebSocket" && patternArg !== undefined && handlerArg !== undefined) {
          if (patternCanMatchApi(patternArg, assetIdentifiers) && wsHandlerAnswers(handlerArg)) {
            violations.push(
              `${rel}:${lineOf(node)} registers ${node.expression.getText(sourceFile)} answering a live/doc socket`
            );
          }
        }
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sourceFile);
  return violations;
}

/** Parses each reachable TypeScript module once per scan. JSON imports remain leaves. */
function collectImportedE2eModules(
  startFiles: readonly string[],
  dir: string
): Map<string, ts.SourceFile> {
  const parsed = new Map<string, ts.SourceFile>();
  const queue = startFiles.map((file) => resolve(file));
  const resolvedE2e = resolve(dir);
  const resolveRelativeTs = (fromFile: string, specifier: string): string | undefined => {
    if (!specifier.startsWith(".") || specifier.endsWith(".json")) return undefined;
    const base = resolve(dirname(fromFile), specifier);
    for (const candidate of [base, `${base}.ts`, `${base}.tsx`, join(base, "index.ts")]) {
      if (/\.tsx?$/.test(candidate) && existsSync(candidate) && statSync(candidate).isFile()) {
        return candidate;
      }
    }
    return undefined;
  };
  for (let index = 0; index < queue.length; index += 1) {
    const current = queue[index];
    if (current === undefined || parsed.has(current)) continue;
    const sourceFile = ts.createSourceFile(
      current,
      readFileSync(current, "utf8"),
      ts.ScriptTarget.Latest,
      true
    );
    parsed.set(current, sourceFile);
    for (const statement of sourceFile.statements) {
      if (
        (ts.isImportDeclaration(statement) || ts.isExportDeclaration(statement)) &&
        statement.moduleSpecifier !== undefined &&
        ts.isStringLiteral(statement.moduleSpecifier)
      ) {
        const target = resolveRelativeTs(current, statement.moduleSpecifier.text);
        if (target?.startsWith(`${resolvedE2e}/`) && !parsed.has(target)) {
          queue.push(target);
        }
      }
    }
  }
  return parsed;
}

/** Lists `{param}` names declared in a route template. */
function templateParamNames(template: string): string[] {
  const names: string[] = [];
  for (const seg of template.split("/")) {
    if (seg.startsWith("{") && seg.endsWith("}")) {
      names.push(seg.slice(1, -1));
    }
  }
  return names;
}

function queryHolds(query: string, allowed: RegExp, required: string): boolean {
  if (query === "") return required === "";
  const seen = new Set<string>();
  for (const parameter of query.split("&")) {
    const match = allowed.exec(parameter);
    if (match === null) return false;
    const name = match.slice(1).find((group) => group !== undefined) ?? "";
    if (seen.has(name)) return false;
    seen.add(name);
  }
  return required === "" || seen.has(required);
}

function encodeQueryRecord(
  query: Readonly<Record<string, string | readonly string[]>> | undefined
): string {
  if (query === undefined) return "";
  const parts: string[] = [];
  for (const [key, value] of Object.entries(query)) {
    if (Array.isArray(value)) {
      for (const item of value) {
        parts.push(`${encodeURIComponent(key)}=${encodeURIComponent(item)}`);
      }
    } else {
      parts.push(`${encodeURIComponent(key)}=${encodeURIComponent(value as string)}`);
    }
  }
  return parts.join("&");
}

/** Detects whether `request(ids)` reads any key from `ids` (for row 8's id-free rule). */
function requestNeedsStateId(entry: InventoryEntry, state: RegisteredState): boolean {
  let accessed = false;
  const proxy = new Proxy(state.fixed, {
    get(target, prop, receiver) {
      if (typeof prop === "string") accessed = true;
      return Reflect.get(target, prop, receiver);
    },
  });
  entry.request(proxy);
  return accessed;
}

// --- Tree validation helpers (row 6) ---

interface TreePair {
  schema: string;
  field: string;
}

function demandingTrees(node: unknown, name: string, demanded: TreePair[]): unknown {
  if (node === null || typeof node !== "object") return node;
  if (Array.isArray(node)) return node.map((held) => demandingTrees(held, name, demanded));
  const copied: Record<string, unknown> = {};
  for (const [key, held] of Object.entries(node)) copied[key] = demandingTrees(held, key, demanded);
  const properties = copied.properties;
  if (properties === null || typeof properties !== "object" || Array.isArray(properties)) {
    return copied;
  }
  const holdingContent = {
    properties: { content: { type: "array", minItems: 1 } },
    required: ["content"],
  };
  const demands: unknown[] = [];
  for (const field of Object.keys(properties)) {
    const one = Object.hasOwn(properties, `${field}_tree`);
    if (!one && !Object.hasOwn(properties, `${field}_trees`)) continue;
    demanded.push({ schema: name, field });
    const trees = one ? `${field}_tree` : `${field}_trees`;
    // A pair whose tree its schema carries for some kinds of member alone (`TREE_PAIR_KINDS`, a
    // reference target's name) is demanded of a member of those kinds alone, and a member of any
    // other kind must carry no tree of it. A member that names no kind is demanded the tree as
    // any other pair's member is.
    const pair = `${name}.${field}`;
    const kinds = Object.hasOwn(TREE_PAIR_KINDS, pair) ? TREE_PAIR_KINDS[pair] : undefined;
    demands.push({
      if: {
        properties: {
          [field]: one ? { type: "string", minLength: 1 } : { type: "array", minItems: 1 },
          ...(kinds === undefined ? {} : { kind: { enum: kinds } }),
        },
        required: [field],
      },
      // biome-ignore lint/suspicious/noThenProperty: JSON Schema keyword, never a thenable
      then: {
        properties: {
          [trees]: one ? holdingContent : { type: "array", minItems: 1, items: holdingContent },
        },
        required: [trees],
      },
    });
    if (kinds !== undefined) {
      demands.push({
        if: { properties: { kind: { not: { enum: kinds } } }, required: ["kind"] },
        // biome-ignore lint/suspicious/noThenProperty: JSON Schema keyword, never a thenable
        then: { not: { required: [trees] } },
      });
    }
    if (one) {
      // Beside an empty text, no tree may be carried (row 6).
      demands.push({
        if: {
          properties: { [field]: { const: "" } },
          required: [field],
        },
        // biome-ignore lint/suspicious/noThenProperty: JSON Schema keyword, never a thenable
        then: {
          not: { required: [trees] },
        },
      });
    }
  }
  if (demands.length === 0) return copied;
  const held = Array.isArray(copied.allOf) ? copied.allOf : [];
  return { ...copied, allOf: [...held, ...demands] };
}

const demandedPairs: TreePair[] = [];
const demandedDocument = demandingTrees(openApiDoc, "", demandedPairs) as Record<string, unknown>;
const withTreesAjv = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
withTreesAjv.addSchema({ $id: "trees", ...demandedDocument });

/** Every member of a payload that can hold a stored text: the field of every pair
 *  (`TREE_PAIRS`, which the row below holds to the pairs the document declares). A field that
 *  values of another kind also hold (`TREE_HOLDERS`) is one only under a member whose type names
 *  a schema of its pair, an ask option's `label` under `options`, so an `issue.created`'s
 *  `title` or an artifact event's `name` demands no tree. */
const storedTextFields = new Set(TREE_PAIRS.map(pairField));
const claimReasons = new Set<string>(issueClaimEventPayloadFields.reason.options);

function carriesEventTrees(schema: unknown): boolean {
  if (schema === null || typeof schema !== "object" || !("properties" in schema)) return false;
  const properties = schema.properties;
  if (properties === null || typeof properties !== "object") return false;
  return Object.hasOwn(properties, "payload") && Object.hasOwn(properties, "trees");
}

const eventRefs = new Set(
  Object.entries(openApiDoc.components?.schemas ?? {})
    .filter(([, schema]) => carriesEventTrees(schema))
    .map(([name]) => `#/components/schemas/${name}`)
);

function isEventList(schema: unknown): boolean {
  if (schema === null || typeof schema !== "object" || !("items" in schema)) return false;
  const items = schema.items;
  if (items === null || typeof items !== "object" || !("$ref" in items)) return false;
  return typeof items.$ref === "string" && eventRefs.has(items.$ref);
}

interface RecordedEvent {
  id: number;
  type: string;
  payload: unknown;
  trees?: Record<string, unknown>;
}

/** Whether the event's member at `at` is a `reason` the server answers no tree for: an issue claim
 *  event's reason while it holds one of the words `claimReasons` lists, and an attribution move's
 *  reason, a fixed description of the deciding input that the event's line draws as characters
 *  (`attribution-move-reason`, `rendered: false`, in `DISPATCH_READING_SURFACES`). */
function isReasonWithoutTree(event: RecordedEvent, at: string): boolean {
  if (at !== "payload.reason") return false;
  if (event.type === "issue.pull_request_attribution_changed") return true;
  if (event.type !== "issue.claimed" && event.type !== "issue.released") return false;
  const payload = event.payload as Record<string, unknown> | null;
  return typeof payload?.reason === "string" && claimReasons.has(payload.reason);
}

/** Every stored text an event's payload holds, by the path its tree is keyed under. `holder` is
 *  the member `node` stands under, a list's own name for each of its items. */
function eventTextPaths(
  node: unknown,
  at: string,
  holder: string,
  found: Array<readonly [string, string]>
): Array<readonly [string, string]> {
  if (node === null || typeof node !== "object") return found;
  if (Array.isArray(node)) {
    for (const [index, held] of node.entries()) {
      eventTextPaths(held, `${at}.${index}`, holder, found);
    }
    return found;
  }
  for (const [key, held] of Object.entries(node)) {
    const stored =
      storedTextFields.has(key) &&
      (!Object.hasOwn(TREE_HOLDERS, key) || TREE_HOLDERS[key].includes(holder));
    if (stored && typeof held === "string") {
      found.push([`${at}.${key}`, held]);
    }
    eventTextPaths(held, `${at}.${key}`, key, found);
  }
  return found;
}

function holdsContent(tree: unknown): boolean {
  if (tree === null || typeof tree !== "object" || !("content" in tree)) return false;
  return Array.isArray(tree.content) && tree.content.length > 0;
}

function step(name: string): string {
  return name.replaceAll("~", "~0").replaceAll("/", "~1");
}

function schemaPointer(root: string, route: string, method: string, code: string): string {
  return `${root}#/paths/${step(route)}/${method}/responses/${code}/content/${step("application/json")}/schema`;
}

/** Each display tree of `body` that `entry` does not compare by value: a `*_tree` field, a
 *  `*_trees` list or a tree of an event's `trees` map with no `value` comparison at it or above it,
 *  or one that a minted pointer reaches, since a value comparison skips a minted field. */
function uncomparedTrees(entry: InventoryEntry, body: unknown): string[] {
  const values = entry.compare.flatMap((cmp) => (cmp.kind === "value" ? [cmp.pointer] : []));
  const holds = (outer: string, inner: string): boolean =>
    outer === "" || outer === inner || inner.startsWith(`${outer}/`);
  const failures: string[] = [];
  const check = (tree: string): void => {
    if (!values.some((pointer) => holds(pointer, tree))) {
      failures.push(`${entry.id}: display tree ${tree} has no value comparison at it or above it`);
    }
    for (const pointer of entry.minted) {
      if (holds(pointer, tree) || holds(tree, pointer)) {
        failures.push(
          `${entry.id}: display tree ${tree} overlaps minted ${pointer}, which a value comparison does not read`
        );
      }
    }
  };
  const walk = (here: unknown, pointer: string): void => {
    if (here === null || typeof here !== "object") return;
    for (const [key, held] of Object.entries(here)) {
      const at = `${pointer}/${step(key)}`;
      if (key.endsWith("_tree") || key.endsWith("_trees")) {
        check(at);
      } else if (key === "trees" && held !== null && typeof held === "object") {
        for (const path of Object.keys(held)) check(`${at}/${step(path)}`);
      } else walk(held, at);
    }
  };
  walk(body, "");
  return failures;
}

// --- Exported row checkers so scratch-copy fault tests can exercise every rule directly ---

export function checkRow1Specs(dir: string): string[] {
  const specFiles = listStubSpecFiles(dir);
  if (specFiles.length === 0) {
    return [`UNKNOWN: found 0 *.stub.e2e.ts files in ${dir}`];
  }
  const failures: string[] = [];
  for (const file of specFiles) {
    failures.push(...scanFileForDirectRouting(file, dirname(dir)));
  }
  return failures;
}

export function checkRow2Helpers(dir: string, allowedFixturePath: string): string[] {
  const specFiles = listStubSpecFiles(dir);
  if (specFiles.length === 0) {
    return [`UNKNOWN: found 0 *.stub.e2e.ts files in ${dir}`];
  }
  const starts = new Set(specFiles.map((file) => resolve(file)));
  const imported = [...collectImportedE2eModules(specFiles, dir)].filter(
    ([file]) => !starts.has(file) && file !== resolve(allowedFixturePath)
  );
  if (imported.length === 0) {
    return [`UNKNOWN: stubbed spec files in ${dir} import 0 helper modules under e2e/`];
  }
  const failures: string[] = [];
  for (const [, sourceFile] of imported) {
    failures.push(...scanSourceForDirectRouting(sourceFile, dirname(dir)));
  }
  return failures;
}

export async function checkRow3EntriesComplete(
  entries: readonly InventoryEntry[],
  states: ReadonlyMap<string, RegisteredState>
): Promise<string[]> {
  if (entries.length === 0) {
    return ["UNKNOWN: inventory holds 0 entries"];
  }
  const failures: string[] = [];
  const seenIds = new Set<string>();
  for (const entry of entries) {
    if (!entry.id || entry.id.trim() === "") {
      failures.push("entry has an empty id");
    } else if (seenIds.has(entry.id)) {
      failures.push(`${entry.id}: duplicate entry id`);
    }
    seenIds.add(entry.id);

    if (entry.compare.length === 0) {
      failures.push(`${entry.id}: compare must hold at least one comparison`);
    }

    const state = states.get(entry.state);
    if (state === undefined) {
      failures.push(`${entry.id}: unknown state ${JSON.stringify(entry.state)}`);
      continue;
    }

    const ans = entry.answer(state.fixed);
    if (!isStubAnswer(ans)) {
      failures.push(`${entry.id}: answer is not a branded StubAnswer`);
      continue;
    }

    if (entry.kind === "http") {
      if (ans.kind !== "http") {
        failures.push(`${entry.id}: http entry returned ${ans.kind} answer`);
        continue;
      }
      const req = entry.request(state.fixed);
      if (req.method !== ans.method) {
        failures.push(`${entry.id}: request method ${req.method} != answer method ${ans.method}`);
      }
      if (matchRouteTemplate(ans.route, req.path) === undefined) {
        failures.push(`${entry.id}: request path ${req.path} does not match route ${ans.route}`);
      }
      if (ans.format === "bytes") {
        for (const cmp of entry.compare) {
          if (cmp.kind !== "bytes") {
            failures.push(`${entry.id}: bytes answer uses non-bytes comparison ${cmp.kind}`);
          }
        }
        if (entry.minted.length > 0) {
          failures.push(`${entry.id}: bytes answer cannot list minted JSON pointers`);
        }
      } else if (ans.format === "empty") {
        for (const cmp of entry.compare) {
          if (cmp.kind !== "empty") {
            failures.push(`${entry.id}: empty 204 answer uses non-empty comparison ${cmp.kind}`);
          }
        }
        if (entry.minted.length > 0) {
          failures.push(`${entry.id}: empty 204 answer cannot list minted JSON pointers`);
        }
      } else {
        for (const cmp of entry.compare) {
          if (cmp.kind === "bytes" || cmp.kind === "empty") {
            failures.push(`${entry.id}: json answer cannot use ${cmp.kind} comparison`);
            continue;
          }
          if (!resolveJsonPointer(ans.body, cmp.pointer).found) {
            failures.push(`${entry.id}: compare pointer ${JSON.stringify(cmp.pointer)} not found`);
          }
        }
        for (const pointer of entry.minted) {
          if (!resolveJsonPointer(ans.body, pointer).found) {
            failures.push(`${entry.id}: minted pointer ${JSON.stringify(pointer)} not found`);
          }
        }
      }
    } else if (entry.kind === "live") {
      if (ans.kind !== "live") {
        failures.push(`${entry.id}: live entry returned ${ans.kind} answer`);
        continue;
      }
      const req = entry.request(state.fixed);
      if (req.subscribe.view.kind !== ans.view) {
        failures.push(
          `${entry.id}: request subscribe view ${req.subscribe.view.kind} != answer view ${ans.view}`
        );
      }
      for (const cmp of entry.compare) {
        if (cmp.kind === "bytes" || cmp.kind === "empty") {
          failures.push(`${entry.id}: live entry cannot use ${cmp.kind} comparison`);
          continue;
        }
        if (!resolveJsonPointer(ans.frames, cmp.pointer).found) {
          failures.push(
            `${entry.id}: live compare pointer ${JSON.stringify(cmp.pointer)} not found`
          );
        }
      }
      for (const pointer of entry.minted) {
        if (!resolveJsonPointer(ans.frames, pointer).found) {
          failures.push(`${entry.id}: live minted pointer ${JSON.stringify(pointer)} not found`);
        }
      }
    } else {
      if (ans.kind !== "doc") {
        failures.push(`${entry.id}: doc entry returned ${ans.kind} answer`);
        continue;
      }
      const req = entry.request(state.fixed);
      if (req.artifactId !== ans.artifactId) {
        failures.push(
          `${entry.id}: doc request artifactId ${req.artifactId} != answer artifactId ${ans.artifactId}`
        );
      }
      const built = await buildDocState(ans);
      for (const cmp of entry.compare) {
        if (cmp.kind === "bytes" || cmp.kind === "empty") {
          failures.push(`${entry.id}: doc entry cannot use ${cmp.kind} comparison`);
        } else if (!resolveJsonPointer(built.pmJson, cmp.pointer).found) {
          failures.push(
            `${entry.id}: doc compare pointer ${JSON.stringify(cmp.pointer)} not found`
          );
        }
      }
      for (const pointer of entry.minted) {
        if (!resolveJsonPointer(built.pmJson, pointer).found) {
          failures.push(`${entry.id}: doc minted pointer ${JSON.stringify(pointer)} not found`);
        }
      }
    }
  }
  return failures;
}

export function checkRow4EntriesFitKind(
  entries: readonly InventoryEntry[],
  states: ReadonlyMap<string, RegisteredState>,
  rowList: readonly RowSpec[]
): string[] {
  if (entries.length === 0) {
    return ["UNKNOWN: inventory holds 0 entries"];
  }
  const failures: string[] = [];
  const entriesById = new Map(entries.map((e) => [e.id, e]));

  for (const entry of entries) {
    const state = states.get(entry.state);
    if (state === undefined) continue;
    const ans = entry.answer(state.fixed);

    if (entry.kind === "http") {
      if (ans.kind !== "http") continue;
      const req = entry.request(state.fixed);

      if (ans.route === "/auth/whoami") {
        if (ans.method !== "GET") {
          failures.push(`${entry.id}: /auth/whoami expects GET, got ${ans.method}`);
        }
      } else if (ans.route.startsWith(githubPrefix)) {
        if (ans.method !== "GET") {
          failures.push(`${entry.id}: GitHub proxy expects GET, got ${ans.method}`);
        }
        const subpath = req.path.slice(githubPrefix.length);
        const match = githubReadable.exec(subpath);
        if (match === null) {
          failures.push(
            `${entry.id}: GitHub proxy path ${req.path} is refused by proxy-contract.json`
          );
        } else {
          const query = encodeQueryRecord(req.query);
          if (match.groups?.[proxyContract.checkRunsGroup] !== undefined) {
            if (!queryHolds(query, checkRunsParameter, "")) {
              failures.push(
                `${entry.id}: GitHub check-runs query ${JSON.stringify(query)} refused by proxy-contract.json`
              );
            }
          } else if (match.groups?.[proxyContract.workflowRunsGroup] !== undefined) {
            if (!queryHolds(query, workflowRunsParameter, proxyContract.workflowRunsCommit)) {
              failures.push(
                `${entry.id}: GitHub workflow-runs query ${JSON.stringify(query)} refused by proxy-contract.json`
              );
            }
          } else if (query !== "") {
            failures.push(
              `${entry.id}: GitHub pull request or issue query ${JSON.stringify(query)} refused by proxy-contract.json`
            );
          }
        }
      } else {
        const pathItem = openApiDoc.paths[ans.route];
        if (pathItem === undefined) {
          failures.push(`${entry.id}: route ${ans.route} is not in dispatch-openapi.json`);
          continue;
        }
        const op = pathItem[ans.method.toLowerCase()];
        if (op === undefined) {
          failures.push(`${entry.id}: ${ans.method} ${ans.route} is not in dispatch-openapi.json`);
          continue;
        }
        const responses = op.responses ?? {};
        if (!Object.hasOwn(responses, String(ans.status)) && !Object.hasOwn(responses, "default")) {
          failures.push(
            `${entry.id}: status ${ans.status} is neither declared nor covered by default on ${ans.method} ${ans.route}`
          );
        }
        if (ans.format === "bytes") {
          if (!ans.contentType || ans.contentType.trim() === "") {
            failures.push(`${entry.id}: bytes answer must declare a non-empty contentType`);
          }
          if (ans.bytes.length === 0) {
            failures.push(`${entry.id}: bytes answer must carry non-empty bytes`);
          }
        } else if (ans.format === "empty" && ans.status !== 204) {
          failures.push(`${entry.id}: empty answer must have status 204, got ${ans.status}`);
        }
      }
    } else if (entry.kind === "live") {
      if (ans.kind !== "live") continue;
      if (LIVE_VIEW_KINDS[ans.view] !== true) {
        failures.push(`${entry.id}: unknown live view kind ${JSON.stringify(ans.view)}`);
      }
    } else if (entry.kind === "doc") {
      if (ans.kind !== "doc") continue;
      const rowsServingDoc = rowList.filter((row) => rowEntryIds(row.entries).includes(entry.id));
      if (rowsServingDoc.length === 0) {
        failures.push(
          `${entry.id}: doc entry is served to no row, cannot verify paired http text entry`
        );
        continue;
      }
      for (const row of rowsServingDoc) {
        const rowIds = rowEntryIds(row.entries);
        const hasPairedText = rowIds.some((otherId) => {
          const other = entriesById.get(otherId);
          if (other === undefined || other.kind !== "http") return false;
          const otherState = states.get(other.state);
          if (otherState === undefined) return false;
          const otherAns = other.answer(otherState.fixed);
          if (otherAns.kind !== "http" || otherAns.format !== "json") return false;
          if (!otherAns.route.endsWith("/text")) return false;
          const otherReq = other.request(otherState.fixed);
          const params = matchRouteTemplate(otherAns.route, otherReq.path);
          if (params?.id === ans.artifactId) return true;
          const bodyId = resolveJsonPointer(otherAns.body, "/artifact_id");
          return bodyId.found && bodyId.value === ans.artifactId;
        });
        if (!hasPairedText) {
          failures.push(
            `${entry.id}: row ${row.file} › ${row.title} serves doc for artifact ${ans.artifactId} without a matching http text entry`
          );
        }
      }
    }
  }
  return failures;
}

export function checkRow5WritesTable(
  entries: readonly InventoryEntry[],
  states: ReadonlyMap<string, RegisteredState>,
  table: WritesTable
): string[] {
  const tableKeys = Object.keys(table);
  if (tableKeys.length === 0) {
    return ["UNKNOWN: writes.ts holds 0 write routes"];
  }
  const failures: string[] = [];

  // Validate every line in WRITES_TABLE against dispatch-openapi.json / /auth/whoami.
  for (const [writeKey, effect] of Object.entries(table)) {
    if (effect === undefined) continue;
    const spaceIdx = writeKey.indexOf(" ");
    const writeRoute = spaceIdx === -1 ? writeKey : writeKey.slice(spaceIdx + 1);
    const writeParams = new Set(templateParamNames(writeRoute));

    if (effect.changes === "nothing") continue;
    for (const read of effect.changes) {
      if (read.route !== "/auth/whoami") {
        const pathItem = openApiDoc.paths[read.route];
        if (pathItem === undefined || pathItem.get === undefined) {
          failures.push(
            `writes.ts[${writeKey}]: read ${read.route} is not a GET route of dispatch-openapi.json or /auth/whoami`
          );
        }
      }
      const requiredParams = new Set(templateParamNames(read.route));
      for (const param of requiredParams) {
        if (!Object.hasOwn(read.bind, param)) {
          failures.push(`writes.ts[${writeKey}] -> ${read.route}: missing binding for {${param}}`);
        }
      }
      for (const [param, binding] of Object.entries(read.bind)) {
        if (!requiredParams.has(param)) {
          failures.push(
            `writes.ts[${writeKey}] -> ${read.route}: binding names {${param}} not in route template`
          );
        }
        if (binding.kind === "writePath" && !writeParams.has(binding.param)) {
          failures.push(
            `writes.ts[${writeKey}] -> ${read.route}: writePath param {${binding.param}} not in write route`
          );
        }
        if (binding.kind === "stateRelation" && !writeParams.has(binding.fromParam)) {
          failures.push(
            `writes.ts[${writeKey}] -> ${read.route}: stateRelation fromParam {${binding.fromParam}} not in write route`
          );
        }
      }
    }
  }

  // Collect every non-GET HTTP inventory entry, under the line the guard finds for its request.
  const writeEntries: Array<{
    line: WriteLine;
    request: GuardRequest;
    served: ServedAnswer;
    relations: StateRelations;
  }> = [];

  for (const entry of entries) {
    if (entry.kind !== "http") continue;
    const state = states.get(entry.state);
    if (state === undefined) continue;
    const ans = entry.answer(state.fixed);
    if (ans.kind !== "http" || ans.method === "GET") continue;
    const req = entry.request(state.fixed);
    const writeKey = `${ans.method} ${ans.route}`;
    const line = findWriteLine(table, req.method, req.path);
    if (line === undefined) {
      failures.push(`${entry.id}: write route ${writeKey} is missing from writes.ts`);
      continue;
    }
    if (line.key !== writeKey) {
      failures.push(
        `${entry.id}: writes.ts reads ${req.method} ${req.path} as ${line.key}, not as its answer's route ${writeKey}`
      );
      continue;
    }
    writeEntries.push({
      line,
      request: { method: req.method, url: req.path, body: req.body },
      served: ans,
      relations: state.relations(state.fixed),
    });
  }

  if (writeEntries.length === 0) {
    failures.push("UNKNOWN: inventory holds 0 write entries to exercise writes.ts");
    return failures;
  }

  // Every read of every line in writes.ts must bind a resource for at least one 2xx write entry,
  // as the guard binds it when the fixture answers that write.
  for (const [writeKey, effect] of Object.entries(table)) {
    if (effect === undefined || effect.changes === "nothing") continue;
    const okWrites = writeEntries.filter(
      (item) => item.line.key === writeKey && item.served.status >= 200 && item.served.status < 300
    );
    for (const read of effect.changes) {
      const exercised = okWrites.some(({ line, request, served, relations }) => {
        const oneRead: WriteLine = { ...line, effect: { changes: [read] } };
        return boundReads(oneRead, request, served, relations).length > 0;
      });
      if (!exercised) {
        const bindDesc = JSON.stringify(read.bind);
        failures.push(
          `writes.ts[${writeKey}] -> ${read.route} (bind ${bindDesc}): no 2xx write entry exercises this read`
        );
      }
    }
  }

  return failures;
}

export function checkRow6TextTrees(
  entries: readonly InventoryEntry[],
  states: ReadonlyMap<string, RegisteredState>
): string[] {
  if (entries.length === 0) {
    return ["UNKNOWN: inventory holds 0 entries"];
  }
  const failures: string[] = [];
  let checkedCount = 0;

  for (const entry of entries) {
    // A doc entry compares the decoded document, which holds no display tree.
    if (entry.kind === "doc") continue;
    const state = states.get(entry.state);
    if (state === undefined) continue;
    const ans = entry.answer(state.fixed);
    if (ans.kind === "live") {
      failures.push(...uncomparedTrees(entry, ans.frames));
      continue;
    }
    if (ans.kind !== "http" || ans.format !== "json") continue;
    failures.push(...uncomparedTrees(entry, ans.body));
    if (ans.status < 200 || ans.status >= 300) continue;
    if (ans.route === "/auth/whoami" || ans.route.startsWith(githubPrefix)) continue;

    const op = openApiDoc.paths[ans.route]?.[ans.method.toLowerCase()];
    const resp = op?.responses?.[String(ans.status)];
    const schema = resp?.content?.["application/json"]?.schema;
    if (schema === undefined) continue;

    const pointer = schemaPointer("trees", ans.route, ans.method.toLowerCase(), String(ans.status));
    const validate = withTreesAjv.getSchema(pointer);
    if (validate !== undefined) {
      checkedCount += 1;
      if (!validate(ans.body)) {
        failures.push(
          `${entry.id} (${ans.method} ${ans.route}): ${withTreesAjv.errorsText(validate.errors)}`
        );
      }
    }

    if (isEventList(schema) && Array.isArray(ans.body)) {
      checkedCount += 1;
      for (const event of ans.body as RecordedEvent[]) {
        for (const [textPath, text] of eventTextPaths(event.payload, "payload", "payload", [])) {
          if (isReasonWithoutTree(event, textPath)) continue;
          if (text === "") {
            if (event.trees !== undefined && Object.hasOwn(event.trees, textPath)) {
              failures.push(
                `${entry.id}: event ${event.id} (${event.type}) carries a display tree for empty ${textPath}`
              );
            }
          } else if (!holdsContent(event.trees?.[textPath])) {
            failures.push(
              `${entry.id}: event ${event.id} (${event.type}) missing non-empty display tree for ${textPath}`
            );
          }
        }
      }
    }
  }

  if (checkedCount === 0) {
    return ["UNKNOWN: inventory holds 0 OpenAPI 2xx JSON entries to check display trees on"];
  }
  return failures;
}

export function checkRow7NoRecordings(rootDir: string): string[] {
  const failures: string[] = [];
  const recordingsDir = join(rootDir, "e2e", "__recordings__");
  if (existsSync(recordingsDir)) {
    failures.push(`e2e/__recordings__ still exists at ${recordingsDir}`);
  }

  const forbiddenFiles: string[] = [];
  const walk = (current: string): void => {
    for (const item of readdirSync(current, { withFileTypes: true })) {
      if (item.name === "node_modules" || item.name === "dist" || item.name === "dist-b") continue;
      const full = join(current, item.name);
      if (item.isDirectory()) {
        walk(full);
      } else if (
        item.name.endsWith(".har") ||
        item.name.endsWith(".scene.json") ||
        item.name.endsWith(".sockets.json")
      ) {
        forbiddenFiles.push(relative(rootDir, full));
      }
    }
  };
  walk(rootDir);
  if (forbiddenFiles.length > 0) {
    failures.push(
      `found ${forbiddenFiles.length} recording file(s) (.har / .scene.json / .sockets.json), e.g. ${forbiddenFiles.slice(0, 5).join(", ")}`
    );
  }

  // Captured unit-test fixtures live under these three subdirectories as *.answer.json / *.frames.json.
  for (const sub of ["server-answers", "live-frames", "doc-frames"]) {
    const dir = join(rootDir, "e2e", "__tests__", "fixtures", sub);
    if (!existsSync(dir)) continue;
    const expectedSuffix = sub === "server-answers" ? ".answer.json" : ".frames.json";
    const badFixtures: string[] = [];
    const walkFixtures = (current: string): void => {
      for (const item of readdirSync(current, { withFileTypes: true })) {
        const full = join(current, item.name);
        if (item.isDirectory()) {
          walkFixtures(full);
        } else if (!item.name.endsWith(expectedSuffix)) {
          badFixtures.push(relative(rootDir, full));
        }
      }
    };
    walkFixtures(dir);
    if (badFixtures.length > 0) {
      failures.push(
        `unexpected file(s) under e2e/__tests__/fixtures/${sub}: ${badFixtures.join(", ")}`
      );
    }
  }

  // Follow the same shared-helper graph as row 2. Only actual imports/reads of captured
  // fixtures are forbidden: diagnostics may write a fresh server capture under any filename.
  const e2eRoot = join(rootDir, "e2e");
  const starts = existsSync(e2eRoot) ? listStubSpecFiles(e2eRoot) : [];
  const stubDir = join(e2eRoot, "stub");
  const collectStubFiles = (dir: string): void => {
    for (const item of readdirSync(dir, { withFileTypes: true })) {
      const full = join(dir, item.name);
      if (item.isDirectory()) collectStubFiles(full);
      else if (/\.tsx?$/.test(item.name)) starts.push(full);
    }
  };
  if (existsSync(stubDir)) collectStubFiles(stubDir);
  for (const [file, sourceFile] of collectImportedE2eModules(starts, e2eRoot)) {
    const readNames = new Set(["readFile", "readFileSync", "require"]);
    const collect = (node: ts.Node): void => {
      if (
        ts.isImportSpecifier(node) &&
        ["readFile", "readFileSync"].includes(node.propertyName?.text ?? node.name.text)
      ) {
        readNames.add(node.name.text);
      }
      ts.forEachChild(node, collect);
    };
    collect(sourceFile);
    const referencesCapture = (node: ts.Node, seen: ReadonlySet<string> = new Set()): boolean => {
      if (
        ts.isStringLiteral(node) ||
        ts.isNoSubstitutionTemplateLiteral(node) ||
        ts.isTemplateHead(node) ||
        ts.isTemplateMiddle(node) ||
        ts.isTemplateTail(node)
      ) {
        return /__tests__\/fixtures|\.answer\.json|\.frames\.json/.test(node.text);
      }
      if (ts.isIdentifier(node)) {
        const init = localDeclaration(node)?.initializer;
        return (
          init !== undefined &&
          !seen.has(node.text) &&
          referencesCapture(init, new Set([...seen, node.text]))
        );
      }
      return ts.forEachChild(node, (child) => referencesCapture(child, seen) || undefined) === true;
    };
    let readsFixture = false;
    const visit = (node: ts.Node): void => {
      if (readsFixture) return;
      if (
        (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
        node.moduleSpecifier !== undefined &&
        referencesCapture(node.moduleSpecifier)
      ) {
        readsFixture = true;
      } else if (ts.isCallExpression(node)) {
        const expression = node.expression;
        if (
          (expression.kind === ts.SyntaxKind.ImportKeyword ||
            (ts.isIdentifier(expression) && readNames.has(expression.text)) ||
            (ts.isPropertyAccessExpression(expression) && readNames.has(expression.name.text))) &&
          node.arguments[0] !== undefined &&
          referencesCapture(node.arguments[0])
        ) {
          readsFixture = true;
        } else if (
          ts.isPropertyAccessExpression(expression) &&
          ["json", "text", "arrayBuffer", "bytes", "stream"].includes(expression.name.text) &&
          referencesCapture(expression.expression)
        ) {
          readsFixture = true;
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sourceFile);
    if (readsFixture) failures.push(`${relative(rootDir, file)} reads unit-test fixtures`);
  }

  return failures;
}

export function checkRow8RowStateRule(
  rowList: readonly RowSpec[],
  entriesById: ReadonlyMap<string, InventoryEntry>,
  states: ReadonlyMap<string, RegisteredState>
): string[] {
  if (rowList.length === 0) {
    return ["UNKNOWN: rows.ts holds 0 row lists"];
  }
  const failures: string[] = [];
  for (const row of rowList) {
    const resolvedEntries = rowEntryIds(row.entries)
      .map((id) => entriesById.get(id))
      .filter((entry): entry is InventoryEntry => entry !== undefined);

    const okWrites = resolvedEntries.filter((entry) => {
      if (entry.kind !== "http") return false;
      const state = states.get(entry.state);
      if (state === undefined) return false;
      const ans = entry.answer(state.fixed);
      return ans.kind === "http" && ans.method !== "GET" && ans.status >= 200 && ans.status < 300;
    });
    if (okWrites.length === 0) continue;

    const writeStates = new Set(okWrites.map((entry) => entry.state));
    if (writeStates.size > 1) {
      failures.push(
        `${row.file} › ${row.title}: 2xx writes span multiple states (${[...writeStates].join(", ")})`
      );
      continue;
    }
    const [writeState] = writeStates;
    for (const entry of resolvedEntries) {
      if (entry.state === writeState) continue;
      const entryState = states.get(entry.state);
      if (entryState === undefined) continue;
      if (requestNeedsStateId(entry, entryState)) {
        failures.push(
          `${row.file} › ${row.title}: entry ${entry.id} (state ${entry.state}) needs state ids outside 2xx write state ${writeState}`
        );
      }
    }
  }
  return failures;
}

export function checkRow9RowsValid(
  rowList: readonly RowSpec[],
  entriesById: ReadonlyMap<string, InventoryEntry>,
  dir: string
): string[] {
  if (rowList.length === 0) {
    return ["UNKNOWN: rows.ts holds 0 row lists"];
  }
  const failures: string[] = [];
  for (const row of rowList) {
    for (const id of rowEntryIds(row.entries)) {
      if (!entriesById.has(id)) {
        failures.push(`${row.file} › ${row.title}: unknown inventory entry id ${id}`);
      }
    }
    for (const item of row.entries) {
      if (typeof item === "string" || !("hold" in item)) continue;
      const entry = entriesById.get(item.hold);
      if (entry !== undefined && entry.kind !== "http") {
        failures.push(
          `${row.file} › ${row.title}: cannot hold ${entry.kind} entry ${entry.id}; only HTTP entries can be held.`
        );
      }
    }
    if (row.file === "zz-readback.stub.e2e.ts") continue;
    if (!row.file.endsWith(".stub.e2e.ts")) {
      failures.push(`${row.file} › ${row.title}: row file must end with .stub.e2e.ts`);
      continue;
    }
    if (!existsSync(join(dir, row.file))) {
      failures.push(`${row.file} › ${row.title}: spec file e2e/${row.file} does not exist`);
    }
  }
  return failures;
}

describe("stubbed answers inventory and class invariants", () => {
  test("1. every stubbed spec file takes its answers from the fixture", () => {
    const failures = checkRow1Specs(e2eDir);
    if (failures.length > 0) {
      failLines("stubbed spec files must take all API/socket answers from the fixture", failures);
    }
  });

  test("2. no helper imported by a stubbed spec file answers an API or socket route itself", () => {
    const failures = checkRow2Helpers(e2eDir, stubFixturePath);
    if (failures.length > 0) {
      failLines("helpers imported by stubbed specs must not answer API/socket routes", failures);
    }
  });

  test("3. each inventory entry is complete and its pointers resolve", async () => {
    const failures = await checkRow3EntriesComplete(inventory, statesById);
    if (failures.length > 0) {
      failLines("inventory entry completeness failures", failures);
    }
  });

  test("4. each inventory entry fits its kind (OpenAPI, whoami, GitHub proxy, live, doc)", () => {
    const failures = checkRow4EntriesFitKind(inventory, statesById, rows);
    if (failures.length > 0) {
      failLines("inventory entry kind failures", failures);
    }
  });

  test("5. writes.ts covers every write entry, names only GET contract routes, and every line is exercised", () => {
    const failures = checkRow5WritesTable(inventory, statesById, WRITES_TABLE);
    if (failures.length > 0) {
      failLines("writes.ts coverage failures", failures);
    }
  });

  test("6. each text-bearing inventory answer carries a non-empty tree beside non-empty text and none beside empty text, and compares each tree by value", () => {
    const failures = checkRow6TextTrees(inventory, statesById);
    if (failures.length > 0) {
      failLines("display tree invariant failures", failures);
    }
  });

  test("7. no recording is committed and no row fixture reads unit-test fixtures", () => {
    const failures = checkRow7NoRecordings(dispatchRoot);
    if (failures.length > 0) {
      failLines("committed recordings still exist", failures);
    }
  });

  test("8. a row with a 2xx write takes all state-dependent entries from that write's state", () => {
    const failures = checkRow8RowStateRule(rows, inventoryById, statesById);
    if (failures.length > 0) {
      failLines("row single-state rule failures", failures);
    }
  });

  test("9. every row list names valid inventory entry ids and existing stubbed spec files", () => {
    const failures = checkRow9RowsValid(rows, inventoryById, e2eDir);
    if (failures.length > 0) {
      failLines("row list validity failures", failures);
    }
  });
});

/** Row 6's failures for the first non-empty 200 JSON answer of `route`, its body changed by
 *  `change`. Unless `fields` names other comparisons, the entry compares its whole body by value
 *  and mints nothing, so a case reads only the rules on where a tree stands. */
function treeFailuresForBody(
  route: string,
  change: (body: unknown) => unknown,
  fields: Pick<InventoryEntry, "compare" | "minted"> = {
    compare: [{ kind: "value", pointer: "" }],
    minted: [],
  }
): string[] {
  for (const entry of inventory) {
    if (entry.kind !== "http") continue;
    const state = statesById.get(entry.state);
    if (state === undefined) continue;
    const answer = entry.answer(state.fixed);
    if (
      answer.kind !== "http" ||
      answer.format !== "json" ||
      answer.status !== 200 ||
      answer.route !== route
    ) {
      continue;
    }
    if (Array.isArray(answer.body) && answer.body.length === 0) continue;
    return checkRow6TextTrees(
      [{ ...entry, ...fields, answer: () => ({ ...answer, body: change(answer.body) }) }],
      statesById
    );
  }
  throw new Error(`UNKNOWN: no non-empty 200 JSON inventory answer for ${route}`);
}

function eventTreeFailures(
  event: RecordedEvent,
  fields?: Pick<InventoryEntry, "compare" | "minted">
): string[] {
  return eventsTreeFailures([event], fields);
}

/** Row 6's failures for an issue's event answer that holds `events`, each laid over the first
 *  event of the inventory's answer, so it keeps the members a case does not name. */
function eventsTreeFailures(
  events: readonly RecordedEvent[],
  fields?: Pick<InventoryEntry, "compare" | "minted">
): string[] {
  return treeFailuresForBody(
    "/api/v1/issues/{key}/events",
    (body) => {
      if (!Array.isArray(body)) throw new Error("The event answer must be an array");
      const first: unknown = body[0];
      if (first === null || typeof first !== "object" || Array.isArray(first)) {
        throw new Error("The event answer must hold an event");
      }
      return events.map((event) => ({ ...first, ...event }));
    },
    fields
  );
}

/** `result` of each case, keyed by its name, so one assertion shows every case a change breaks
 *  and not only the first. */
function eachCase<C>(
  cases: readonly C[],
  result: (each: C) => unknown,
  name: (each: C) => string
): Record<string, unknown> {
  return Object.fromEntries(cases.map((each) => [name(each), result(each)]));
}

/** The inventory entry `id`, with its answer under its state's fixed ids. */
function fixedEntry(id: string) {
  const entry = inventoryById.get(id);
  if (entry === undefined) throw new Error(`UNKNOWN: the inventory holds no entry ${id}`);
  const state = statesById.get(entry.state);
  if (state === undefined) throw new Error(`UNKNOWN: ${id} names no state of states.ts`);
  return { entry, answer: entry.answer(state.fixed) };
}

/** A copy of `body` with `value` at `pointer`, a place `body` already holds. */
function replacedAt(body: unknown, pointer: string, value: unknown): unknown {
  if (!resolveJsonPointer(body, pointer).found) throw new Error(`no place ${pointer} to replace`);
  const copy: unknown = structuredClone(body);
  const keys = pointer.split("/").slice(1);
  const last = keys.pop() ?? "";
  let here = copy as Record<string, unknown>;
  for (const key of keys) here = here[key] as Record<string, unknown>;
  here[last] = value;
  return copy;
}

describe("the inventory's display-tree checks cover answer values", () => {
  const tree = {
    type: "doc",
    content: [{ type: "paragraph", content: [{ type: "text", text: "Stored text." }] }],
  };

  // Row 6 demands a tree of every pair the document declares, read out of the walk itself, so a
  // walk that found none would hold no answer to anything. The pairs it demanded are held to
  // `TREE_PAIRS`, the list the dashboard's test holds to the generated contract: a commit that
  // adds a tree adds its pair there, and one that takes a tree away takes its pair out.
  test("the contract declares which stored texts carry a tree", () => {
    expect(demandedPairs.map(({ schema, field }) => `${schema}.${field}`).sort()).toEqual([
      ...TREE_PAIRS,
    ]);
  });

  test("a non-empty artifact text requires a non-empty display tree", () => {
    const failures = (markdownTree: unknown) =>
      treeFailuresForBody("/api/v1/artifacts/{id}/text", (body) => ({
        ...(body as Record<string, unknown>),
        markdown: "Stored text.",
        markdown_tree: markdownTree,
      }));
    expect(failures(tree)).toEqual([]);
    expect(failures(undefined).length).toBeGreaterThan(0);
    expect(failures({ type: "doc", content: [] }).length).toBeGreaterThan(0);
  });

  test("an empty artifact text carries no display tree", () => {
    const failures = (withTree: boolean) =>
      treeFailuresForBody("/api/v1/artifacts/{id}/text", (body) => {
        const changed: Record<string, unknown> = {
          ...(body as Record<string, unknown>),
          markdown: "",
        };
        delete changed.markdown_tree;
        return withTree ? { ...changed, markdown_tree: tree } : changed;
      });
    expect(failures(false)).toEqual([]);
    expect(failures(true).length).toBeGreaterThan(0);
  });

  // These failures require the derived event schema and payload walk to reach real entries.
  test("event bodies and nested option labels require their display trees", () => {
    for (const { path, ...event } of [
      { id: 1, type: "comment.created", payload: { body: "Stored text." }, path: "payload.body" },
      {
        id: 2,
        type: "ask.opened",
        payload: { options: [{ label: "Stored text." }] },
        path: "payload.options.0.label",
      },
    ]) {
      expect(eventTreeFailures({ ...event, trees: { [path]: tree } })).toEqual([]);
      expect(eventTreeFailures({ ...event, trees: {} }).length).toBeGreaterThan(0);
    }
  });

  test("claim and release reason words need no tree, but written reasons do", () => {
    for (const type of ["issue.claimed", "issue.released"]) {
      const event = { id: 1, type, payload: { reason: "takeover" }, trees: {} };
      expect(eventTreeFailures(event)).toEqual([]);
      const written = { ...event, payload: { reason: "the lane stalled overnight" } };
      expect(eventTreeFailures(written).length).toBeGreaterThan(0);
      expect(eventTreeFailures({ ...written, trees: { "payload.reason": tree } })).toEqual([]);
      expect(eventTreeFailures({ ...event, type: "comment.created" }).length).toBeGreaterThan(0);
    }
  });

  test("an attribution move's reason needs no tree, and the same words on another event do", () => {
    const event = {
      id: 1,
      type: "issue.pull_request_attribution_changed",
      payload: { reason: "the external link https://github.com/acme/repo/pull/1 on CORE-1" },
      trees: {},
    };
    expect(eventTreeFailures(event)).toEqual([]);
    expect(eventTreeFailures({ ...event, type: "comment.created" }).length).toBeGreaterThan(0);
  });

  // The cases of #9352, which held recorded events to this boundary: an attribution move's own
  // top-level reason is the one text the check exempts, so a near-miss type, a nested reason, the
  // event's other Markdown fields and another event's text each still need their tree.
  const literalReason = `the body's trailer "Dispatch: CORE-2"`;
  const movedPayload = {
    repo: "acme/widgets",
    number: 42,
    url: "https://github.com/acme/widgets/pull/42",
    from: "CORE-1",
    to: "CORE-2",
    source: "title_body",
    reason: literalReason,
  };
  const moved = {
    id: 1,
    type: "issue.pull_request_attribution_changed",
    payload: movedPayload,
    trees: {},
  };
  const emptyTree = { type: "doc", content: [] };

  /** Row 6's failures for `event` with no tree, with an empty tree at `at` and with a tree at
   *  `at`. */
  function treeCases(event: RecordedEvent, at: string) {
    return {
      none: eventTreeFailures({ ...event, trees: {} }),
      empty: eventTreeFailures({ ...event, trees: { [at]: emptyTree } }),
      tree: eventTreeFailures({ ...event, trees: { [at]: tree } }),
    };
  }

  /** What `treeCases` gives for an event whose text at `at` needs its tree. */
  function needsTree(event: RecordedEvent, at: string) {
    const missing = [
      expect.stringContaining(
        `event ${event.id} (${event.type}) missing non-empty display tree for ${at}`
      ),
    ];
    return { none: missing, empty: missing, tree: [] };
  }

  test("an attribution move's reason needs no tree, whatever Markdown or references it quotes", () => {
    const reasons = [
      undefined,
      "",
      literalReason,
      "**bold** _emphasis_ `code` [link](https://example.com/path?q=a&b=c)",
      "CORE-2 dispatch://CORE-2/artifact/spec#b-choice @reviewer acme/widgets#42",
      String.raw`the body's trailer "Dispatch: CORE-2 \"quoted\" \\branch\tname"`,
    ];
    const name = (reason: string | undefined) => JSON.stringify(reason) ?? "undefined";
    expect(
      eachCase(
        reasons,
        (reason) => eventTreeFailures({ ...moved, payload: { ...movedPayload, reason } }),
        name
      )
    ).toEqual(eachCase(reasons, () => [], name));
  });

  test("the same reason on another event type, a near-miss of the name included, needs its tree", () => {
    const types = [
      "comment.created",
      "result.retracted",
      "issue.claimed",
      "issue.released",
      "future.event",
      "issue.pull_request_attribution_change",
      "issue.pull_request_attribution_changed.extra",
      "issue.pull_request_attribution_changed ",
    ];
    const at = "payload.reason";
    expect(eachCase(types, (type) => treeCases({ ...moved, type }, at), JSON.stringify)).toEqual(
      eachCase(types, (type) => needsTree({ ...moved, type }, at), JSON.stringify)
    );
  });

  test("a reason nested in an attribution move needs its tree", () => {
    const nested = [
      ["payload.details.reason", { details: { reason: literalReason } }],
      ["payload.history.0.reason", { history: [{ reason: literalReason }] }],
    ] as const;
    const event = (added: object) => ({ ...moved, payload: { ...movedPayload, ...added } });
    const name = ([at]: (typeof nested)[number]) => at;
    expect(eachCase(nested, ([at, added]) => treeCases(event(added), at), name)).toEqual(
      eachCase(nested, ([at, added]) => needsTree(event(added), at), name)
    );
  });

  test("the other Markdown fields of an attribution move need their trees", () => {
    const fields = [
      ["payload.body", { body: "Stored body." }],
      ["payload.question", { question: "Stored question." }],
      ["payload.options.0.label", { options: [{ label: "Stored option." }] }],
    ] as const;
    const event = (added: object) => ({ ...moved, payload: { ...movedPayload, ...added } });
    const name = ([at]: (typeof fields)[number]) => at;
    expect(eachCase(fields, ([at, added]) => treeCases(event(added), at), name)).toEqual(
      eachCase(fields, ([at, added]) => needsTree(event(added), at), name)
    );
  });

  test("an attribution move hides no other event's missing or empty tree, in either order", () => {
    const comment = { id: 2, type: "comment.created", payload: { body: "Stored comment." } };
    const answers = [{}, { "payload.body": emptyTree }].flatMap((trees) => {
      const bare = { ...comment, trees };
      return [
        [moved, bare],
        [bare, moved],
      ];
    });
    const name = (events: readonly RecordedEvent[]) =>
      events.map((event) => `${event.type} ${JSON.stringify(event.trees)}`).join(", ");
    const missing = [
      expect.stringContaining(
        "event 2 (comment.created) missing non-empty display tree for payload.body"
      ),
    ];
    expect(eachCase(answers, (events) => eventsTreeFailures(events), name)).toEqual(
      eachCase(answers, () => missing, name)
    );
    expect(eventsTreeFailures([moved, { ...comment, trees: { "payload.body": tree } }])).toEqual(
      []
    );
  });

  test("an attribution move still answers the event schema", () => {
    expect(eventTreeFailures(moved)).toEqual([]);
    const badId = { ...moved, id: "not-an-event-id" } as unknown as RecordedEvent;
    expect(eventTreeFailures(badId)).toEqual([expect.stringContaining("/0/id must be integer")]);
  });

  test("a tree, a list of trees or an event's tree that no value comparison reads fails", () => {
    const { entry } = fixedEntry("threads-order-ask");
    const failures = (compare: readonly AnswerComparison[], minted = entry.minted) => {
      const [first, ...rest] = compare;
      if (first === undefined) throw new Error("a case names at least one comparison");
      return checkRow6TextTrees([{ ...entry, compare: [first, ...rest], minted }], statesById);
    };
    const without = (pointer: string) =>
      entry.compare.filter((cmp) => !("pointer" in cmp) || cmp.pointer !== pointer);
    expect(failures(entry.compare)).toEqual([]);
    for (const pointer of ["/ask/question_tree", "/ask/answer/selected_trees"]) {
      expect(failures(without(pointer))).toEqual([
        `threads-order-ask: display tree ${pointer} has no value comparison at it or above it`,
      ]);
    }
    const above: AnswerComparison = { kind: "value", pointer: "/ask/answer" };
    expect(failures([...without("/ask/answer/selected_trees"), above])).toEqual([]);
    expect(failures(entry.compare, [...entry.minted, "/ask/answer/selected_trees/0"])).toEqual([
      "threads-order-ask: display tree /ask/answer/selected_trees overlaps minted /ask/answer/selected_trees/0, which a value comparison does not read",
    ]);

    const event = {
      id: 1,
      type: "comment.created",
      payload: { body: "Stored text." },
      trees: { "payload.body": tree },
    };
    const lengthOnly = eventTreeFailures(event, {
      compare: [{ kind: "length", pointer: "" }],
      minted: [],
    });
    expect(lengthOnly).toHaveLength(1);
    expect(lengthOnly[0]).toContain(
      ": display tree /0/trees/payload.body has no value comparison at it or above it"
    );
    expect(
      eventTreeFailures(event, {
        compare: [{ kind: "value", pointer: "/0/trees/payload.body" }],
        minted: [],
      })
    ).toEqual([]);
  });

  // trees() of `inventory/layout-stress.ts` builds these two entries' comparisons; a list of
  // trees (`selected_trees`) is one of the places it compares by value.
  test("an entry's trees() comparisons fail a wrong tree in a list of trees", () => {
    const wrong = {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: "Another option." }] }],
    };
    for (const [id, pointer] of [
      ["layout-stress-issue-asks", "/1/answer/selected_trees/0"],
      ["layout-rule-answered", "/rows/0/answer/selected_trees/0"],
    ] as const) {
      const { entry, answer } = fixedEntry(id);
      if (answer.kind !== "http" || answer.format !== "json") {
        throw new Error(`${id} must answer JSON`);
      }
      const { status } = answer;
      const served = (body: unknown) => ({
        status,
        contentType: "application/json",
        body: new TextEncoder().encode(JSON.stringify(body)),
      });
      expect(compareAnswer(answer, entry, served(answer.body))).toEqual([]);
      const changed = served(replacedAt(answer.body, pointer, wrong));
      const differences = compareAnswer(answer, entry, changed);
      expect(differences).toHaveLength(1);
      expect(differences[0]?.pointer.startsWith(`${pointer}/`)).toBe(true);
    }
  });
});

describe("the inventory's row controls", () => {
  test("holds accept HTTP entries and reject document and live entries", () => {
    const entries = ["http", "doc", "live"].map((kind) => {
      const entry = inventory.find((entry) => entry.kind === kind);
      if (entry === undefined) throw new Error(`No ${kind} inventory entry`);
      return entry;
    });
    for (const entry of entries) {
      const row: RowSpec = {
        file: "zz-readback.stub.e2e.ts",
        title: "held entry boundary",
        state: entry.state,
        entries: [{ hold: entry.id }],
      };
      const failures = checkRow9RowsValid([row], inventoryById, e2eDir);
      expect(failures).toEqual(
        entry.kind === "http"
          ? []
          : [
              `${row.file} › ${row.title}: cannot hold ${entry.kind} entry ${entry.id}; only HTTP entries can be held.`,
            ]
      );
    }
  });
});

describe("the indexes of inventory.ts, rows.ts and states.ts", () => {
  test("an index keeps each item of its own key and refuses a key two items share", () => {
    const first = { id: "proof" };
    const second = { id: "smoke" };
    expect([...uniqueIndex([first, second], (item) => item.id, "stub answer state id")]).toEqual([
      ["proof", first],
      ["smoke", second],
    ]);
    expect(() =>
      uniqueIndex([first, second, { id: "proof" }], (item) => item.id, "stub answer state id")
    ).toThrow("Duplicate stub answer state id: proof");
  });
});

describe("inventory guard counterexamples", () => {
  const makeDirectory = temporaryDirectories("stub-answer-invariants-");

  function sourceTree(files: Readonly<Record<string, string>>): string {
    const root = makeDirectory();
    for (const [path, content] of Object.entries(files)) {
      const full = join(root, path);
      mkdirSync(dirname(full), { recursive: true });
      writeFileSync(full, content);
    }
    return root;
  }

  test("catch-all regexes and wildcards cannot supply HTTP or socket answers", () => {
    const root = sourceTree({ "e2e/probe.stub.e2e.ts": "" });
    const file = join(root, "e2e/probe.stub.e2e.ts");
    for (const pattern of ["/.*/", 'new RegExp(".*")', '"*"', '"**/*"', '"/**"']) {
      for (const registration of [
        `page.route(${pattern}, route => route.fulfill({ json: {} }));`,
        `page.routeWebSocket(${pattern}, socket => socket.send("answer"));`,
      ]) {
        writeFileSync(file, registration);
        const failures = checkRow1Specs(join(root, "e2e"));
        expect(failures).toHaveLength(1);
        expect(failures[0]).toContain("probe.stub.e2e.ts:1 registers");
      }
    }
  });

  test("only positive asset equality and concrete asset/root-document routes are exempt", () => {
    const root = sourceTree({ "e2e/probe.stub.e2e.ts": "" });
    const file = join(root, "e2e/probe.stub.e2e.ts");
    const asset = 'const asset = await pageAssetPath(/src="([^"]+)"/, "script", origin);';
    for (const predicate of [
      "url => url.pathname === asset",
      "url => asset === url.pathname",
      "url => url.pathname == asset",
    ]) {
      writeFileSync(
        file,
        `${asset}\npage.route(${predicate}, route => route.fulfill({body:"asset"}));`
      );
      expect(checkRow1Specs(join(root, "e2e"))).toEqual([]);
    }
    for (const predicate of [
      "url => url.pathname !== asset",
      "url => url.pathname != asset",
      "url => url.pathname > asset",
      'url => url.searchParams.get("asset") === asset',
      "url => asset === url.search",
      "url => other.pathname === asset",
      "(url, request) => request.pathname === asset",
      "url => asset === asset",
    ]) {
      writeFileSync(file, `${asset}\npage.route(${predicate}, route => route.fulfill({json:{}}));`);
      expect(checkRow1Specs(join(root, "e2e"))).toHaveLength(1);
    }
    for (const source of [
      'page.route("**/assets/app.js", route => route.fulfill({body:"asset"}));',
      String.raw`page.route(/\/assets\/app-[^/]+\.js$/u, route => route.fulfill({body:"asset"}));`,
      'page.route("https://page.example/", route => route.fulfill({body:"document"}));',
      `const origin = "http://page.example"; page.route(\`\${origin}/\`, route => route.fulfill({body:"document"}));`,
      `const fonts = "/font-files/"; page.route(\`**\${fonts}**/*.ttf\`, route => route.fulfill({body:"font"}));`,
    ]) {
      writeFileSync(file, source);
      expect(checkRow1Specs(join(root, "e2e"))).toEqual([]);
    }
    for (const source of [
      "page.route(unknownPattern, route => route.fulfill({json:{}}));",
      `page.route(\`\${unknownOrigin}/\`, route => route.fulfill({json:{}}));`,
      `const origin = "http://page.example/api/v1"; page.route(\`\${origin}/\`, route => route.fulfill({json:{}}));`,
      'page.route("http://other.example/api/v1/inbox", route => route.fulfill({json:{}}));',
    ]) {
      writeFileSync(file, source);
      expect(checkRow1Specs(join(root, "e2e"))).toHaveLength(1);
    }
  });

  test("every HTTP path must pass through or abort rather than retain or answer the route", () => {
    const root = sourceTree({ "e2e/probe.stub.e2e.ts": "" });
    const file = join(root, "e2e/probe.stub.e2e.ts");
    for (const handler of [
      "route => route.fallback()",
      "async route => { observed++; await route.continue(); }",
      "route => { if (watching) return route.fallback(); return route.continue(); }",
      "route => watching ? route.abort() : route.fallback()",
      "async route => { if (watching) { await route.abort(); return; } await route.fallback(); }",
      "async route => { if (watching) return route.fallback(); await until; await route.abort().catch(() => undefined); }",
    ]) {
      writeFileSync(file, `page.route("*", ${handler});`);
      expect(checkRow1Specs(join(root, "e2e"))).toEqual([]);
    }
    for (const handler of [
      "route => { if (watching) return route.fallback(); held.push(route); }",
      "route => { if (watching) { held.resolve(route); return; } route.continue(); }",
      "route => { if (watching) route.continue(); else held = route; }",
      "route => { if (watching) route.fallback(); }",
      "route => { setTimeout(() => route.fallback()); }",
      "route => otherRoute.continue()",
      "route => { if (watching) return route.fallback(); return route.fulfill({json:{}}); }",
    ]) {
      writeFileSync(file, `page.route("*", ${handler});`);
      expect(checkRow1Specs(join(root, "e2e"))).toHaveLength(1);
    }
  });

  test("shared-helper scans follow re-exports and cycles but never parse imported JSON as TypeScript", () => {
    const root = sourceTree({
      "e2e/probe.stub.e2e.ts": 'import "./shared";',
      "e2e/shared.ts": 'export * from "./nested/helper";',
      "e2e/nested/helper.ts":
        'import "../shared"; import data from "./trees.json"; export { data };',
      "e2e/nested/trees.json": '{"routeFromHAR":"__recordings__"}',
    });
    const dir = join(root, "e2e");
    expect(checkRow2Helpers(dir, join(dir, "stub/stub-test.ts"))).toEqual([]);
    writeFileSync(
      join(dir, "nested/helper.ts"),
      "page.route(/.*/, route => { if (watching) return route.continue(); held.push(route); });"
    );
    const failures = checkRow2Helpers(dir, join(dir, "stub/stub-test.ts"));
    expect(failures).toHaveLength(1);
    expect(failures[0]).toContain("nested/helper.ts:1 registers");
  });

  test("doc comparisons and minted pointers resolve against the built ProseMirror JSON", async () => {
    const entry = inventory.find((candidate) => candidate.kind === "doc");
    if (entry === undefined || entry.kind !== "doc") throw new Error("UNKNOWN: no doc entry");
    expect(
      await checkRow3EntriesComplete(
        [
          {
            ...entry,
            compare: [
              { kind: "value", pointer: "" },
              { kind: "length", pointer: "/content" },
            ],
            minted: [...entry.minted, "/content/0/attrs/blockId"],
          },
        ],
        statesById
      )
    ).toEqual([]);
    for (const pointer of ["/content/999/text", "content", "/missing"]) {
      expect(
        await checkRow3EntriesComplete(
          [
            {
              ...entry,
              compare: [{ kind: "value", pointer }],
              minted: [],
            },
          ],
          statesById
        )
      ).toEqual([`${entry.id}: doc compare pointer ${JSON.stringify(pointer)} not found`]);
      expect(
        await checkRow3EntriesComplete(
          [
            {
              ...entry,
              minted: [pointer],
            },
          ],
          statesById
        )
      ).toEqual([`${entry.id}: doc minted pointer ${JSON.stringify(pointer)} not found`]);
    }
    for (const kind of ["bytes", "empty"] as const) {
      expect(
        await checkRow3EntriesComplete(
          [
            {
              ...entry,
              compare: [{ kind }],
              minted: [],
            },
          ],
          statesById
        )
      ).toEqual([`${entry.id}: doc entry cannot use ${kind} comparison`]);
    }
  });

  test("the GitHub proxy refuses queries on both pull-request and issue reads", () => {
    const entry = inventoryById.get("layout-stress-pull-1");
    if (entry === undefined || entry.kind !== "http") throw new Error("UNKNOWN: no GitHub pull");
    const state = statesById.get(entry.state);
    if (state === undefined) throw new Error("UNKNOWN: no GitHub state");
    const request = entry.request(state.fixed);
    const queries: Array<HttpEntryRequest["query"]> = [
      undefined,
      {},
      { per_page: "100" },
      { arbitrary: "" },
    ];
    for (const path of [
      "/api/github/rest/repos/acme/web/pulls/7",
      "/api/github/rest/repos/acme/web/issues/7",
    ]) {
      for (const query of queries) {
        const changed = { ...entry, request: () => ({ ...request, path, query }) };
        const failures = checkRow4EntriesFitKind([changed], statesById, []);
        if (query === undefined || Object.keys(query).length === 0) {
          expect(failures).toEqual([]);
        } else {
          expect(failures).toHaveLength(1);
          expect(failures[0]).toContain(`${entry.id}: GitHub pull request or issue query`);
        }
      }
    }
  });

  test("an empty event text carries no map entry, including an empty or null tree", () => {
    for (const [payload, path] of [
      [{ body: "" }, "payload.body"],
      [{ options: [{ label: "" }] }, "payload.options.0.label"],
      [{ reason: "" }, "payload.reason"],
    ] as const) {
      const event = { id: 1, type: "comment.created", payload };
      expect(eventTreeFailures(event)).toEqual([]);
      expect(eventTreeFailures({ ...event, trees: {} })).toEqual([]);
      for (const tree of [
        undefined,
        null,
        { type: "doc", content: [] },
        { type: "doc", content: [{ type: "paragraph" }] },
      ]) {
        const failures = eventTreeFailures({ ...event, trees: { [path]: tree } });
        expect(failures).toHaveLength(1);
        expect(failures[0]).toContain(`carries a display tree for empty ${path}`);
      }
    }
    for (const name of ["", "spec.md"]) {
      expect(
        eventTreeFailures({
          id: 1,
          type: "artifact.created",
          payload: { name, artifact: { name } },
          trees: {},
        })
      ).toEqual([]);
    }
  });

  test("captured answers in transitive helpers are refused without banning diagnostics or filename strings", () => {
    const root = sourceTree({
      "e2e/probe.stub.e2e.ts": 'import "./shared";',
      "e2e/shared.ts": 'export * from "./nested/helper";',
      "e2e/nested/helper.ts": "",
      "e2e/__tests__/fixtures/server-answers/issue.answer.json":
        '{"routeFromHAR":"__recordings__"}',
    });
    const helper = join(root, "e2e/nested/helper.ts");
    for (const source of [
      'const filename = "issue.answer.json"; const description = "__tests__/fixtures"; export { filename, description };',
      'import {writeFileSync} from "node:fs"; writeFileSync("fresh.answer.json", JSON.stringify(serverAnswer));',
      'import {readFileSync, writeFileSync} from "node:fs"; const filename = "fresh.answer.json"; readFileSync("settings.json"); writeFileSync(filename, serverCapture);',
      'import {readFileSync} from "node:fs"; function readSettings() { const path = "settings.json"; readFileSync(path); } function diagnostics() { const path = "fresh.answer.json"; return path; }',
    ]) {
      writeFileSync(helper, source);
      expect(checkRow7NoRecordings(root)).toEqual([]);
    }
    for (const source of [
      'import capture from "../__tests__/fixtures/server-answers/issue.answer.json";',
      'export {default} from "../__tests__/fixtures/server-answers/issue.answer.json";',
      'import {readFileSync} from "node:fs"; const path = new URL("../__tests__/fixtures/server-answers/issue.answer.json", import.meta.url); readFileSync(path);',
      'import {readFileSync} from "node:fs"; function captured() { const path = "issue.answer.json"; readFileSync(path); } function other() { const path = "settings.json"; return path; }',
      'import {readFile as readCapture} from "node:fs/promises"; await readCapture("../__tests__/fixtures/server-answers/issue.answer.json");',
      'const capture = Bun.file("../__tests__/fixtures/server-answers/issue.answer.json"); await capture.json();',
      'await import("../__tests__/fixtures/server-answers/issue.answer.json");',
      'require("../__tests__/fixtures/server-answers/issue.answer.json");',
    ]) {
      writeFileSync(helper, source);
      expect(checkRow7NoRecordings(root)).toEqual([
        "e2e/nested/helper.ts reads unit-test fixtures",
      ]);
    }
    writeFileSync(helper, 'export const filename = "issue.answer.json";');
    expect(checkRow7NoRecordings(root)).toEqual([]);
  });
});
