import { join, resolve } from "node:path";
import * as ts from "typescript";

import {
  type CensusSourceFile,
  type CensusTree,
  collectModuleSpecifiers,
  type OpenApiDocument,
} from "./program";

export type CensusGroup = "wire" | "reads";
export type KindRole = "breach" | "inventory";

export interface CensusKindSpec {
  readonly id: string;
  readonly group: CensusGroup;
  readonly role: KindRole;
  /** One sentence that says what the kind counts, which the report gives after its count. */
  readonly description: string;
}

export interface CensusHit {
  readonly file: string;
  readonly line: number;
  readonly symbol: string;
}

export interface CensusResult {
  readonly group: CensusGroup;
  readonly filesRead: number;
  readonly productionFilesCount: number;
  readonly allPackageFilesCount: number;
  readonly unknownReasons: readonly string[];
  readonly hits: Readonly<Record<string, readonly CensusHit[]>>;
  readonly counts: Readonly<Record<string, number>>;
  /** Inventory emitted under `wire`: `fetch` calls whose URL traces to no literal at all. */
  readonly fetchUrlNotRead: readonly CensusHit[];
}

export const CENSUS_KINDS: readonly CensusKindSpec[] = [
  // wire (12)
  {
    description: "A type assertion whose operand is typed as any, unknown, or a Promise of either.",
    group: "wire",
    id: "assertion-of-any-or-unknown",
    role: "breach",
  },
  {
    description:
      "An interface or object type literal that matches an OpenAPI schema or an operation's parameters without deriving from a generated type.",
    group: "wire",
    id: "hand-written-wire-type",
    role: "breach",
  },
  {
    description:
      "A /api/v1 or /api/v2 string or template literal in a production file outside web/src/api.",
    group: "wire",
    id: "api-path-literal",
    role: "breach",
  },
  {
    description: "A /api/ or /auth/ string or template literal in e2e/api.ts.",
    group: "wire",
    id: "e2e-api-route-literal",
    role: "breach",
  },
  {
    description:
      "A fetch call to a path under /api/ or /auth/ outside web/src/api/client.ts, in any file of the package, tests included.",
    group: "wire",
    id: "fetch-to-dispatch",
    role: "breach",
  },
  {
    description: "A non-private method of DispatchApiClient other than send.",
    group: "wire",
    id: "client-route-method",
    role: "breach",
  },
  {
    description: "A name exported by web/src/api/types.ts.",
    group: "wire",
    id: "api-types-export",
    role: "breach",
  },
  {
    description: "An import of shape from features/writes/tab-storage.ts outside that file.",
    group: "wire",
    id: "tab-storage-shape-import",
    role: "breach",
  },
  {
    description: "A production import of zod or zod/*.",
    group: "wire",
    id: "zod-import",
    role: "breach",
  },
  {
    description:
      "A production import of an entry point of the ajv package, not of a checker generated from it.",
    group: "wire",
    id: "ajv-import",
    role: "breach",
  },
  {
    description: "The file web/src/api/types.ts, counted 1 while it exists and 0 once it is gone.",
    group: "wire",
    id: "api-types-file",
    role: "breach",
  },
  {
    description:
      "The file web/src/api/hand-written-shapes.md, counted 1 while it exists and 0 once it is gone.",
    group: "wire",
    id: "hand-written-shapes-file",
    role: "breach",
  },
  // reads (7, timer-read is inventory)
  {
    description:
      "An array literal that a queryKey property takes in a production file, as its value or as a branch of ?:, ?? or || in its value.",
    group: "reads",
    id: "query-key-literal",
    role: "breach",
  },
  {
    description:
      "An import of api from web/src/api/client.ts in a production file that defines no write kind.",
    group: "reads",
    id: "api-singleton-import",
    role: "breach",
  },
  {
    description:
      "A refresh rule in web/src/api/event-refresh.ts: an entry of a record keyed by EventType, a comparison of event.type or a case label with an event type, or an object with a queryKey.",
    group: "reads",
    id: "event-refresh-rule",
    role: "breach",
  },
  {
    description: "An import of a module under web/src/features by a file under web/src/api.",
    group: "reads",
    id: "api-imports-feature",
    role: "breach",
  },
  {
    description: "A read of the property event_head in a production file.",
    group: "reads",
    id: "event-head-read",
    role: "breach",
  },
  {
    description: "A use of SharedWorker in a production file.",
    group: "reads",
    id: "shared-worker",
    role: "breach",
  },
  {
    description:
      "A read that refetches on a timer (a refetchInterval, or a timer whose callback calls fetchQuery, prefetchQuery, ensureQueryData, refetchQueries, an ownQuery owner's read or a client method whose every request is a GET), listed with its route where the census finds one; it is an inventory, not a breach.",
    group: "reads",
    id: "timer-read",
    role: "inventory",
  },
];

/** The inventory that `wire` lists beside its kinds (`CensusResult.fetchUrlNotRead`), with the
 *  sentence the report gives after its count. */
export const FETCH_URL_NOT_READ = {
  description:
    "A fetch call whose URL the census traces to no literal, so that it cannot tell whether the call reaches Dispatch; it is an inventory, not a breach.",
  id: "fetch-url-not-read",
} as const;

export function kindsForGroup(group: CensusGroup): readonly CensusKindSpec[] {
  return CENSUS_KINDS.filter((k) => k.group === group);
}

function lineOf(sf: ts.SourceFile, node: ts.Node): number {
  return sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
}

function compactText(sf: ts.SourceFile, node: ts.Node, maxLen = 120): string {
  const collapsed = node.getText(sf).replace(/\s+/g, " ").trim();
  return collapsed.length <= maxLen ? collapsed : `${collapsed.slice(0, maxLen - 1)}…`;
}

function isModuleSpecifierNode(node: ts.Node): boolean {
  const parent = node.parent;
  if (parent === undefined) return false;
  if (
    (ts.isImportDeclaration(parent) || ts.isExportDeclaration(parent)) &&
    parent.moduleSpecifier === node
  ) {
    return true;
  }
  if (
    ts.isCallExpression(parent) &&
    parent.expression.kind === ts.SyntaxKind.ImportKeyword &&
    parent.arguments[0] === node
  ) {
    return true;
  }
  if (
    ts.isLiteralTypeNode(parent) &&
    parent.parent !== undefined &&
    ts.isImportTypeNode(parent.parent)
  ) {
    return true;
  }
  return false;
}

function resolveImportRel(
  tree: CensusTree,
  fromAbs: string,
  specifier: string
): string | undefined {
  const resolved = ts.resolveModuleName(
    specifier,
    fromAbs,
    tree.compilerOptions,
    tree.host,
    tree.resolutionCache
  );
  const fileName = resolved.resolvedModule?.resolvedFileName;
  if (fileName === undefined) return undefined;
  const abs = resolve(fileName);
  if (!abs.startsWith(`${tree.packageDir}/`) || abs.includes("/node_modules/")) return undefined;
  return tree.relPath(abs);
}

function sortHits(hits: CensusHit[]): CensusHit[] {
  return hits.sort(
    (a, b) => a.file.localeCompare(b.file) || a.line - b.line || a.symbol.localeCompare(b.symbol)
  );
}

// ---------------------------------------------------------------------------
// 1. assertion-of-any-or-unknown

function isAnyOrUnknown(type: ts.Type): boolean {
  return (type.flags & (ts.TypeFlags.Any | ts.TypeFlags.Unknown)) !== 0;
}

function isAnyOrUnknownOrPromiseOfEither(
  checker: ts.TypeChecker,
  type: ts.Type,
  depth = 0
): boolean {
  if (depth > 3) return false;
  if (isAnyOrUnknown(type)) return true;
  if (type.isUnion()) {
    return type.types.some((member) => isAnyOrUnknownOrPromiseOfEither(checker, member, depth + 1));
  }
  const symName = type.getSymbol()?.getName();
  if (symName === "Promise" || symName === "PromiseLike") {
    const typeArgs = checker.getTypeArguments(type as ts.TypeReference);
    if (typeArgs.length > 0 && isAnyOrUnknownOrPromiseOfEither(checker, typeArgs[0], depth + 1)) {
      return true;
    }
    const awaited = checker.getAwaitedType(type);
    if (awaited !== undefined && awaited !== type && isAnyOrUnknown(awaited)) {
      return true;
    }
  }
  return false;
}

function scanAssertionsOfAnyOrUnknown(tree: CensusTree): CensusHit[] {
  const hits: CensusHit[] = [];
  for (const { rel, sf } of tree.productionFiles) {
    const visit = (node: ts.Node): void => {
      if (ts.isAsExpression(node) || ts.isTypeAssertionExpression(node)) {
        const isAsConst =
          ts.isAsExpression(node) &&
          ts.isTypeReferenceNode(node.type) &&
          ts.isIdentifier(node.type.typeName) &&
          node.type.typeName.text === "const";
        if (!isAsConst) {
          const operandType = tree.checker.getTypeAtLocation(node.expression);
          if (isAnyOrUnknownOrPromiseOfEither(tree.checker, operandType)) {
            hits.push({
              file: rel,
              line: lineOf(sf, node),
              symbol: compactText(sf, node),
            });
          }
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 2. hand-written-wire-type

interface WirePropSet {
  readonly name: string;
  readonly props: ReadonlySet<string>;
}

interface WireSchemaIndex {
  readonly sets: readonly WirePropSet[];
  readonly byProp: ReadonlyMap<string, readonly number[]>;
}

function buildWireSchemaIndex(docs: readonly OpenApiDocument[]): WireSchemaIndex {
  const sets: WirePropSet[] = [];
  const seenKey = new Set<string>();
  const addSet = (name: string, props: readonly string[]): void => {
    const unique = new Set(props);
    if (unique.size < 2) return;
    const dedup = `${name}\0${[...unique].sort().join(",")}`;
    if (seenKey.has(dedup)) return;
    seenKey.add(dedup);
    sets.push({ name, props: unique });
  };

  for (const doc of docs) {
    if (doc.components?.schemas !== undefined) {
      for (const schemaName of Object.keys(doc.components.schemas).sort()) {
        const propsObj = doc.components.schemas[schemaName]?.properties;
        if (propsObj !== undefined) addSet(schemaName, Object.keys(propsObj));
      }
    }
    if (doc.paths !== undefined) {
      for (const pathKey of Object.keys(doc.paths).sort()) {
        const ops = doc.paths[pathKey];
        if (ops === undefined) continue;
        for (const method of Object.keys(ops).sort()) {
          const params = ops[method]?.parameters;
          if (params === undefined) continue;
          const names = params
            .map((p) => p.name)
            .filter((n): n is string => typeof n === "string" && n.length > 0);
          addSet(`${pathKey} ${method}`, names);
        }
      }
    }
  }

  const byPropMap = new Map<string, number[]>();
  for (let i = 0; i < sets.length; i++) {
    for (const prop of sets[i].props) {
      const list = byPropMap.get(prop);
      if (list === undefined) byPropMap.set(prop, [i]);
      else list.push(i);
    }
  }
  return { byProp: byPropMap, sets };
}

function matchWirePropSet(
  index: WireSchemaIndex,
  propNames: readonly string[]
): WirePropSet | undefined {
  if (propNames.length < 2) return undefined;
  let candidates: readonly number[] | undefined;
  for (const name of propNames) {
    const list = index.byProp.get(name);
    if (list === undefined || list.length === 0) return undefined;
    if (candidates === undefined || list.length < candidates.length) {
      candidates = list;
    }
  }
  if (candidates === undefined) return undefined;
  for (const idx of candidates) {
    const set = index.sets[idx];
    if (propNames.every((p) => set.props.has(p))) return set;
  }
  return undefined;
}

function isGeneratedTypeNode(
  checker: ts.TypeChecker,
  node: ts.Node,
  visited = new Set<ts.Symbol>()
): boolean {
  if (ts.isParenthesizedTypeNode(node)) {
    return isGeneratedTypeNode(checker, node.type, visited);
  }
  if (ts.isIndexedAccessTypeNode(node)) {
    return isGeneratedTypeNode(checker, node.objectType, visited);
  }
  if (ts.isIntersectionTypeNode(node) || ts.isUnionTypeNode(node)) {
    return node.types.some((t) => isGeneratedTypeNode(checker, t, visited));
  }
  if (ts.isTypeReferenceNode(node) || ts.isExpressionWithTypeArguments(node)) {
    if (node.typeArguments?.some((arg) => isGeneratedTypeNode(checker, arg, visited))) {
      return true;
    }
    const target = ts.isTypeReferenceNode(node) ? node.typeName : node.expression;
    let sym = checker.getSymbolAtLocation(target);
    if (sym !== undefined && (sym.flags & ts.SymbolFlags.Alias) !== 0) {
      sym = checker.getAliasedSymbol(sym);
    }
    if (sym === undefined || visited.has(sym)) return false;
    visited.add(sym);
    for (const decl of sym.declarations ?? []) {
      const fileName = decl.getSourceFile().fileName;
      if (fileName.endsWith(".generated.ts")) return true;
      if (ts.isTypeAliasDeclaration(decl) && isGeneratedTypeNode(checker, decl.type, visited)) {
        return true;
      }
      if (
        ts.isInterfaceDeclaration(decl) &&
        decl.heritageClauses?.some((hc) =>
          hc.types.some((t) => isGeneratedTypeNode(checker, t, visited))
        )
      ) {
        return true;
      }
    }
  }
  return false;
}

function propertySignatureNames(members: ts.NodeArray<ts.TypeElement>): string[] {
  const names: string[] = [];
  for (const member of members) {
    if (!ts.isPropertySignature(member) || member.name === undefined) continue;
    if (ts.isIdentifier(member.name) || ts.isStringLiteral(member.name)) {
      names.push(member.name.text);
    }
  }
  return names;
}

function isJoinedToGeneratedIntersection(
  checker: ts.TypeChecker,
  node: ts.TypeLiteralNode
): boolean {
  let current: ts.Node = node;
  while (current.parent !== undefined && ts.isParenthesizedTypeNode(current.parent)) {
    current = current.parent;
  }
  if (current.parent !== undefined && ts.isIntersectionTypeNode(current.parent)) {
    return current.parent.types.some(
      (branch) => branch !== current && isGeneratedTypeNode(checker, branch)
    );
  }
  return false;
}

function labelForTypeLiteral(node: ts.TypeLiteralNode, propNames: readonly string[]): string {
  const parent = node.parent;
  if (parent !== undefined && ts.isTypeAliasDeclaration(parent)) {
    return parent.name.text;
  }
  if (
    parent !== undefined &&
    (ts.isPropertySignature(parent) ||
      ts.isVariableDeclaration(parent) ||
      ts.isParameter(parent)) &&
    ts.isIdentifier(parent.name)
  ) {
    return parent.name.text;
  }
  return `{ ${propNames.slice(0, 4).join(", ")}${propNames.length > 4 ? ", …" : ""} }`;
}

function scanHandWrittenWireTypes(tree: CensusTree): CensusHit[] {
  const index = buildWireSchemaIndex(tree.openapiDocs);
  if (index.sets.length === 0) return [];
  const hits: CensusHit[] = [];

  for (const { rel, sf } of tree.productionFiles) {
    // The prop-set match is cheap and rarely hits, so the checker's walk of generated types runs
    // only behind it.
    const visit = (node: ts.Node): void => {
      if (ts.isInterfaceDeclaration(node)) {
        const match = matchWirePropSet(index, propertySignatureNames(node.members));
        if (
          match !== undefined &&
          !(
            node.heritageClauses?.some((hc) =>
              hc.types.some((t) => isGeneratedTypeNode(tree.checker, t))
            ) ?? false
          )
        ) {
          hits.push({
            file: rel,
            line: lineOf(sf, node),
            symbol: `${node.name.text} (${match.name})`,
          });
        }
      } else if (ts.isTypeLiteralNode(node)) {
        const props = propertySignatureNames(node.members);
        const match = matchWirePropSet(index, props);
        if (match !== undefined && !isJoinedToGeneratedIntersection(tree.checker, node)) {
          hits.push({
            file: rel,
            line: lineOf(sf, node),
            symbol: `${labelForTypeLiteral(node, props)} (${match.name})`,
          });
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 3. api-path-literal & 4. e2e-api-route-literal

/** `/api/v1` or `/api/v2` as a path anywhere in a text: its own `/` starts it, and the text's end
 *  or a character that cannot continue a path segment ends it, which is any but RFC 3986's
 *  unreserved characters (a letter, a digit, `-`, `.`, `_`, `~`). So a route glob and a whole URL
 *  count, and `/api/v10` and `/myapi/v1` do not. */
const API_VERSION_PATH = /\/api\/v[12](?![\w.~-])/;

/** Whether `node` is a string or template literal one of whose parts `predicate` accepts. Each of
 *  a template's head, middle and tail parts is read, so a path after a substitution counts, and
 *  the template counts once however many of its parts hold one. */
function literalHolds(node: ts.Node, predicate: (text: string) => boolean): boolean {
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
    return predicate(node.text);
  }
  return (
    ts.isTemplateExpression(node) &&
    (predicate(node.head.text) || node.templateSpans.some((span) => predicate(span.literal.text)))
  );
}

function scanPathLiterals(
  files: readonly CensusSourceFile[],
  predicate: (text: string) => boolean
): CensusHit[] {
  const hits: CensusHit[] = [];
  for (const { rel, sf } of files) {
    const visit = (node: ts.Node): void => {
      if (literalHolds(node, predicate) && !isModuleSpecifierNode(node)) {
        hits.push({
          file: rel,
          line: lineOf(sf, node),
          symbol: compactText(sf, node),
        });
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 5. fetch-to-dispatch + fetch-url-not-read inventory
// Reads every `.ts`/`.tsx` file of `packages/dispatch` outside `node_modules` and build outputs,
// streaming non-program files one AST at a time so peak memory stays well under 2 GiB.

type CalleeRef =
  | { readonly kind: "local"; readonly fnId: string }
  | { readonly kind: "imported"; readonly targetRel: string; readonly exportedName: string }
  | { readonly kind: "method"; readonly rel: string; readonly name: string };

type UrlExpr =
  | { readonly kind: "literal"; readonly value: string }
  | { readonly kind: "concat"; readonly parts: readonly UrlExpr[] }
  | { readonly kind: "branch"; readonly options: readonly UrlExpr[] }
  | {
      readonly kind: "param";
      readonly fnId: string;
      readonly index: number;
      readonly prop?: string;
    }
  | { readonly kind: "constRef"; readonly rel: string; readonly name: string }
  | { readonly kind: "call"; readonly callee: CalleeRef; readonly args: readonly UrlExpr[] }
  | { readonly kind: "object"; readonly props: Readonly<Record<string, UrlExpr>> }
  | { readonly kind: "unknown" };

interface FnSummary {
  readonly id: string;
  readonly returnExprs: UrlExpr[];
}

interface OutgoingCall {
  readonly callee: CalleeRef;
  readonly args: readonly UrlExpr[];
}

interface FetchCallSite {
  readonly file: string;
  readonly line: number;
  readonly symbol: string;
  readonly urlExpr: UrlExpr;
}

interface FetchFileSummary {
  readonly rel: string;
  readonly exportsToFnId: Map<string, string>;
  readonly reexports: Map<string, { readonly targetRel: string; readonly exportedName: string }>;
  readonly starExports: string[];
  readonly consts: Map<string, UrlExpr>;
  readonly functions: Map<string, FnSummary>;
  readonly methodsByName: Map<string, string[]>;
  readonly outgoingCalls: OutgoingCall[];
  readonly fetchCalls: FetchCallSite[];
}

/** Names whose `fetch`, `setTimeout`, `setInterval` and `SharedWorker` members are the global
 *  ones: the global object under each of its names, and `Bun`, whose `fetch` is the global one. */
const GLOBAL_OBJECTS: Record<string, true> = {
  Bun: true,
  globalThis: true,
  self: true,
  window: true,
};

function isShadowedInScope(name: string, start: ts.Node): boolean {
  let current: ts.Node | undefined = start.parent;
  while (current !== undefined) {
    if (ts.isFunctionLike(current)) {
      for (const param of current.parameters) {
        if (bindingContainsName(param.name, name)) return true;
      }
      if (
        (ts.isFunctionDeclaration(current) || ts.isFunctionExpression(current)) &&
        current.name?.text === name
      ) {
        return true;
      }
    }
    if (ts.isBlock(current) || ts.isSourceFile(current) || ts.isModuleBlock(current)) {
      for (const stmt of current.statements) {
        if (ts.isVariableStatement(stmt)) {
          for (const decl of stmt.declarationList.declarations) {
            if (bindingContainsName(decl.name, name)) return true;
          }
        } else if (ts.isFunctionDeclaration(stmt) && stmt.name?.text === name) {
          return true;
        } else if (ts.isImportDeclaration(stmt) && stmt.importClause !== undefined) {
          if (stmt.importClause.name?.text === name) return true;
          const nb = stmt.importClause.namedBindings;
          if (nb !== undefined) {
            if (ts.isNamespaceImport(nb) && nb.name.text === name) return true;
            if (ts.isNamedImports(nb) && nb.elements.some((el) => el.name.text === name)) {
              return true;
            }
          }
        }
      }
    }
    current = current.parent;
  }
  return false;
}

function bindingContainsName(name: ts.BindingName, target: string): boolean {
  if (ts.isIdentifier(name)) return name.text === target;
  for (const el of name.elements) {
    if (ts.isOmittedExpression(el)) continue;
    if (bindingContainsName(el.name, target)) return true;
  }
  return false;
}

function isGlobalFetchCall(node: ts.CallExpression): boolean {
  const callee = node.expression;
  if (ts.isIdentifier(callee) && callee.text === "fetch") {
    return !isShadowedInScope("fetch", callee);
  }
  if (
    ts.isPropertyAccessExpression(callee) &&
    callee.name.text === "fetch" &&
    ts.isIdentifier(callee.expression) &&
    GLOBAL_OBJECTS[callee.expression.text] === true
  ) {
    return !isShadowedInScope(callee.expression.text, callee.expression);
  }
  return false;
}

function hasExportModifier(node: ts.Node): boolean {
  if (!ts.canHaveModifiers(node)) return false;
  return ts.getModifiers(node)?.some((m) => m.kind === ts.SyntaxKind.ExportKeyword) ?? false;
}

function extractFetchFileSummary(
  tree: CensusTree,
  abs: string,
  rel: string,
  sf: ts.SourceFile
): FetchFileSummary {
  const imports = new Map<string, { readonly targetRel: string; readonly exportedName: string }>();
  const exportsToFnId = new Map<string, string>();
  const reexports = new Map<
    string,
    { readonly targetRel: string; readonly exportedName: string }
  >();
  const starExports: string[] = [];
  const consts = new Map<string, UrlExpr>();
  const functions = new Map<string, FnSummary>();
  const methodsByName = new Map<string, string[]>();
  const localFnIds = new Map<string, string>();
  const outgoingCalls: OutgoingCall[] = [];
  const fetchCalls: FetchCallSite[] = [];
  const fnNodeToId = new Map<ts.Node, string>();

  // Pass 1: collect imports, re-exports, and top-level/named function declarations.
  const registerFn = (
    node: ts.FunctionLikeDeclaration,
    name: string,
    exported: boolean
  ): string => {
    const id = `${rel}#${name}`;
    const uniqueId = functions.has(id) ? `${id}@${lineOf(sf, node)}` : id;
    fnNodeToId.set(node, uniqueId);
    functions.set(uniqueId, { id: uniqueId, returnExprs: [] });
    if (!localFnIds.has(name)) {
      localFnIds.set(name, uniqueId);
    }
    if (exported) {
      exportsToFnId.set(name, uniqueId);
    }
    return uniqueId;
  };

  for (const stmt of sf.statements) {
    if (ts.isImportDeclaration(stmt) && ts.isStringLiteralLike(stmt.moduleSpecifier)) {
      const targetRel = resolveImportRel(tree, abs, stmt.moduleSpecifier.text);
      if (targetRel === undefined || stmt.importClause === undefined) continue;
      if (stmt.importClause.name !== undefined) {
        imports.set(stmt.importClause.name.text, { exportedName: "default", targetRel });
      }
      const nb = stmt.importClause.namedBindings;
      if (nb !== undefined && ts.isNamedImports(nb)) {
        for (const el of nb.elements) {
          imports.set(el.name.text, {
            exportedName: (el.propertyName ?? el.name).text,
            targetRel,
          });
        }
      }
    } else if (ts.isExportDeclaration(stmt)) {
      const targetRel =
        stmt.moduleSpecifier !== undefined && ts.isStringLiteralLike(stmt.moduleSpecifier)
          ? resolveImportRel(tree, abs, stmt.moduleSpecifier.text)
          : undefined;
      if (stmt.exportClause === undefined) {
        if (targetRel !== undefined) starExports.push(targetRel);
      } else if (ts.isNamedExports(stmt.exportClause)) {
        for (const el of stmt.exportClause.elements) {
          const orig = (el.propertyName ?? el.name).text;
          if (targetRel !== undefined) {
            reexports.set(el.name.text, { exportedName: orig, targetRel });
          }
        }
      }
    } else if (ts.isFunctionDeclaration(stmt) && stmt.name !== undefined) {
      registerFn(stmt, stmt.name.text, hasExportModifier(stmt));
    } else if (ts.isVariableStatement(stmt)) {
      const exported = hasExportModifier(stmt);
      for (const decl of stmt.declarationList.declarations) {
        if (
          ts.isIdentifier(decl.name) &&
          decl.initializer !== undefined &&
          (ts.isArrowFunction(decl.initializer) || ts.isFunctionExpression(decl.initializer))
        ) {
          registerFn(decl.initializer, decl.name.text, exported);
        }
      }
    } else if (ts.isClassDeclaration(stmt)) {
      for (const member of stmt.members) {
        if (ts.isMethodDeclaration(member) && ts.isIdentifier(member.name)) {
          const mName = member.name.text;
          const id = registerFn(member, `${stmt.name?.text ?? "Class"}.${mName}`, false);
          const list = methodsByName.get(mName);
          if (list === undefined) methodsByName.set(mName, [id]);
          else list.push(id);
        }
      }
    }
  }

  // Also register nested named functions / const-bound arrow functions for local helper tracing.
  const registerNested = (node: ts.Node): void => {
    if (ts.isFunctionDeclaration(node) && node.name !== undefined && !fnNodeToId.has(node)) {
      registerFn(node, node.name.text, false);
    } else if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer !== undefined &&
      (ts.isArrowFunction(node.initializer) || ts.isFunctionExpression(node.initializer)) &&
      !fnNodeToId.has(node.initializer)
    ) {
      registerFn(node.initializer, node.name.text, false);
    }
    ts.forEachChild(node, registerNested);
  };
  registerNested(sf);

  // Also capture local `export { fn as alias }` statements.
  for (const stmt of sf.statements) {
    if (
      ts.isExportDeclaration(stmt) &&
      stmt.moduleSpecifier === undefined &&
      stmt.exportClause !== undefined &&
      ts.isNamedExports(stmt.exportClause)
    ) {
      for (const el of stmt.exportClause.elements) {
        const localName = (el.propertyName ?? el.name).text;
        const fnId = localFnIds.get(localName);
        if (fnId !== undefined) exportsToFnId.set(el.name.text, fnId);
      }
    }
  }

  // Helper to resolve an identifier to a local const initializer, parameter, or top-level const.
  interface LocalScope {
    readonly fnId?: string;
    readonly params: Map<string, { readonly index: number; readonly prop?: string }>;
    readonly locals: Map<string, UrlExpr>;
    readonly parent?: LocalScope;
  }

  const resolveCallee = (expr: ts.Expression): CalleeRef | undefined => {
    if (ts.isIdentifier(expr)) {
      const localId = localFnIds.get(expr.text);
      if (localId !== undefined) return { fnId: localId, kind: "local" };
      const imp = imports.get(expr.text);
      if (imp !== undefined) {
        return { exportedName: imp.exportedName, kind: "imported", targetRel: imp.targetRel };
      }
    } else if (
      ts.isPropertyAccessExpression(expr) &&
      expr.expression.kind === ts.SyntaxKind.ThisKeyword
    ) {
      return { kind: "method", name: expr.name.text, rel };
    }
    return undefined;
  };

  const toUrlExpr = (expr: ts.Expression, scope: LocalScope): UrlExpr => {
    if (
      ts.isParenthesizedExpression(expr) ||
      ts.isAsExpression(expr) ||
      ts.isSatisfiesExpression(expr) ||
      ts.isNonNullExpression(expr)
    ) {
      return toUrlExpr(expr.expression, scope);
    }
    if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) {
      return { kind: "literal", value: expr.text };
    }
    if (ts.isTemplateExpression(expr)) {
      const parts: UrlExpr[] = [];
      if (expr.head.text.length > 0) parts.push({ kind: "literal", value: expr.head.text });
      for (const span of expr.templateSpans) {
        parts.push(toUrlExpr(span.expression, scope));
        if (span.literal.text.length > 0) parts.push({ kind: "literal", value: span.literal.text });
      }
      return { kind: "concat", parts };
    }
    if (ts.isBinaryExpression(expr)) {
      if (expr.operatorToken.kind === ts.SyntaxKind.PlusToken) {
        return {
          kind: "concat",
          parts: [toUrlExpr(expr.left, scope), toUrlExpr(expr.right, scope)],
        };
      }
      if (
        expr.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken ||
        expr.operatorToken.kind === ts.SyntaxKind.BarBarToken
      ) {
        return {
          kind: "branch",
          options: [toUrlExpr(expr.left, scope), toUrlExpr(expr.right, scope)],
        };
      }
    }
    if (ts.isConditionalExpression(expr)) {
      return {
        kind: "branch",
        options: [toUrlExpr(expr.whenTrue, scope), toUrlExpr(expr.whenFalse, scope)],
      };
    }
    if (
      ts.isNewExpression(expr) &&
      ts.isIdentifier(expr.expression) &&
      expr.expression.text === "URL" &&
      expr.arguments !== undefined &&
      expr.arguments.length > 0
    ) {
      return toUrlExpr(expr.arguments[0], scope);
    }
    if (ts.isObjectLiteralExpression(expr)) {
      const props: Record<string, UrlExpr> = {};
      for (const prop of expr.properties) {
        if (
          ts.isPropertyAssignment(prop) &&
          (ts.isIdentifier(prop.name) || ts.isStringLiteral(prop.name))
        ) {
          props[prop.name.text] = toUrlExpr(prop.initializer, scope);
        } else if (ts.isShorthandPropertyAssignment(prop)) {
          props[prop.name.text] = toUrlExpr(prop.name, scope);
        }
      }
      return { kind: "object", props };
    }
    if (ts.isIdentifier(expr)) {
      const name = expr.text;
      for (let s: LocalScope | undefined = scope; s !== undefined; s = s.parent) {
        const local = s.locals.get(name);
        if (local !== undefined) return local;
        const param = s.params.get(name);
        if (param !== undefined && s.fnId !== undefined) {
          return { fnId: s.fnId, index: param.index, kind: "param", prop: param.prop };
        }
      }
      const imp = imports.get(name);
      if (imp !== undefined) {
        return { kind: "constRef", name: imp.exportedName, rel: imp.targetRel };
      }
      if (consts.has(name)) {
        return { kind: "constRef", name, rel };
      }
      return { kind: "unknown" };
    }
    if (ts.isPropertyAccessExpression(expr)) {
      const base = toUrlExpr(expr.expression, scope);
      if (base.kind === "param" && base.prop === undefined) {
        return { fnId: base.fnId, index: base.index, kind: "param", prop: expr.name.text };
      }
      if (base.kind === "object" && base.props[expr.name.text] !== undefined) {
        return base.props[expr.name.text];
      }
      return { kind: "unknown" };
    }
    if (ts.isCallExpression(expr)) {
      const callee = resolveCallee(expr.expression);
      if (callee !== undefined) {
        return {
          args: expr.arguments.map((a) => toUrlExpr(a, scope)),
          callee,
          kind: "call",
        };
      }
    }
    return { kind: "unknown" };
  };

  // Top-level const initializers (first pass before walking functions).
  const rootScope: LocalScope = { locals: new Map(), params: new Map() };
  for (const stmt of sf.statements) {
    if (ts.isVariableStatement(stmt)) {
      for (const decl of stmt.declarationList.declarations) {
        if (
          ts.isIdentifier(decl.name) &&
          decl.initializer !== undefined &&
          !ts.isArrowFunction(decl.initializer) &&
          !ts.isFunctionExpression(decl.initializer)
        ) {
          const val = toUrlExpr(decl.initializer, rootScope);
          consts.set(decl.name.text, val);
          rootScope.locals.set(decl.name.text, val);
        }
      }
    }
  }

  let anonCounter = 0;
  const walk = (node: ts.Node, scope: LocalScope): void => {
    if (ts.isFunctionLike(node)) {
      // Every function is a scope of its own. An unnamed one (a callback, an object's method) gets
      // an id no call names, so its parameters trace to no caller and its returns to no call,
      // rather than to the enclosing function's or to an outer binding of the same name.
      const fnId = fnNodeToId.get(node) ?? `${rel}#<fn${anonCounter++}>`;
      const params = new Map<string, { readonly index: number; readonly prop?: string }>();
      for (let i = 0; i < node.parameters.length; i++) {
        const paramName = node.parameters[i].name;
        if (ts.isIdentifier(paramName)) {
          params.set(paramName.text, { index: i });
        } else if (ts.isObjectBindingPattern(paramName)) {
          for (const el of paramName.elements) {
            if (ts.isIdentifier(el.name)) {
              const prop =
                el.propertyName !== undefined &&
                (ts.isIdentifier(el.propertyName) || ts.isStringLiteral(el.propertyName))
                  ? el.propertyName.text
                  : el.name.text;
              params.set(el.name.text, { index: i, prop });
            }
          }
        }
      }
      const nextScope: LocalScope = { fnId, locals: new Map(), params, parent: scope };
      if ("body" in node && node.body !== undefined) {
        const body = node.body;
        if (!ts.isBlock(body)) {
          const fnSummary = functions.get(fnId);
          if (fnSummary !== undefined) {
            fnSummary.returnExprs.push(toUrlExpr(body, nextScope));
          }
        }
        walk(body, nextScope);
      }
      return;
    }

    if (ts.isBlock(node)) {
      const blockScope: LocalScope = {
        fnId: scope.fnId,
        locals: new Map(),
        params: new Map(),
        parent: scope,
      };
      for (const stmt of node.statements) {
        walk(stmt, blockScope);
      }
      return;
    }

    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer !== undefined
    ) {
      if (!ts.isArrowFunction(node.initializer) && !ts.isFunctionExpression(node.initializer)) {
        scope.locals.set(node.name.text, toUrlExpr(node.initializer, scope));
      }
    }

    if (ts.isReturnStatement(node) && node.expression !== undefined && scope.fnId !== undefined) {
      const fnSummary = functions.get(scope.fnId);
      if (fnSummary !== undefined) {
        fnSummary.returnExprs.push(toUrlExpr(node.expression, scope));
      }
    }

    if (ts.isCallExpression(node)) {
      if (isGlobalFetchCall(node)) {
        const urlArg = node.arguments[0];
        const urlExpr: UrlExpr =
          urlArg !== undefined ? toUrlExpr(urlArg, scope) : { kind: "unknown" };
        fetchCalls.push({
          file: rel,
          line: lineOf(sf, node),
          symbol: compactText(sf, node),
          urlExpr,
        });
      } else {
        const callee = resolveCallee(node.expression);
        if (callee !== undefined) {
          outgoingCalls.push({
            args: node.arguments.map((a) => toUrlExpr(a, scope)),
            callee,
          });
        }
      }
    }

    ts.forEachChild(node, (child) => walk(child, scope));
  };

  walk(sf, rootScope);

  return {
    consts,
    exportsToFnId,
    fetchCalls,
    functions,
    methodsByName,
    outgoingCalls,
    reexports,
    rel,
    starExports,
  };
}

function isDispatchPathLiteral(value: string): boolean {
  return value.includes("/api/") || value.includes("/auth/");
}

/** The calls of `fetch-to-dispatch`, the `fetch-url-not-read` inventory, and a reason the census
 *  cannot complete for each file it lists and cannot read, whose calls would be left out. */
function scanFetchToDispatch(tree: CensusTree): {
  readonly hits: CensusHit[];
  readonly notRead: CensusHit[];
  readonly unknownReasons: string[];
} {
  const unknownReasons: string[] = [];
  const summaries = new Map<string, FetchFileSummary>();
  let streamedCount = 0;
  for (const abs of tree.allPackageFiles) {
    const rel = tree.relPath(abs);
    let sf = tree.program.getSourceFile(abs);
    if (sf === undefined) {
      const text = tree.readFile(abs);
      if (text === undefined) {
        unknownReasons.push(`cannot read ${rel}, a file fetch-to-dispatch reads`);
        continue;
      }
      sf = ts.createSourceFile(
        abs,
        text,
        // No kind reads JSDoc, as the program's own files are parsed without it.
        {
          jsDocParsingMode: ts.JSDocParsingMode.ParseNone,
          languageVersion: ts.ScriptTarget.ES2022,
        },
        true,
        abs.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
      );
      streamedCount++;
      if (streamedCount % 150 === 0) Bun.gc(true);
    }
    summaries.set(rel, extractFetchFileSummary(tree, abs, rel, sf));
  }

  /** Follows `exportedName` of `targetRel` through re-exports and `export *` to the file that
   *  declares it, and returns what `pick` finds there. */
  const resolveExported = <T>(
    targetRel: string,
    exportedName: string,
    pick: (summary: FetchFileSummary, name: string) => T | undefined,
    seen = new Set<string>()
  ): T | undefined => {
    const key = `${targetRel}#${exportedName}`;
    if (seen.has(key)) return undefined;
    seen.add(key);
    const summary = summaries.get(targetRel);
    if (summary === undefined) return undefined;
    const direct = pick(summary, exportedName);
    if (direct !== undefined) return direct;
    const re = summary.reexports.get(exportedName);
    if (re !== undefined) return resolveExported(re.targetRel, re.exportedName, pick, seen);
    for (const star of summary.starExports) {
      const found = resolveExported(star, exportedName, pick, seen);
      if (found !== undefined) return found;
    }
    return undefined;
  };

  const resolveCalleeFnIds = (ref: CalleeRef): readonly string[] => {
    if (ref.kind === "local") return [ref.fnId];
    if (ref.kind === "imported") {
      const id = resolveExported(ref.targetRel, ref.exportedName, (s, name) =>
        s.exportsToFnId.get(name)
      );
      return id === undefined ? [] : [id];
    }
    return summaries.get(ref.rel)?.methodsByName.get(ref.name) ?? [];
  };

  // Index every call site by target fnId so parameter tracing is O(callers).
  const callsByFnId = new Map<string, (readonly UrlExpr[])[]>();
  const allFunctions = new Map<string, FnSummary>();
  for (const summary of summaries.values()) {
    for (const [id, fn] of summary.functions) allFunctions.set(id, fn);
    for (const call of summary.outgoingCalls) {
      for (const targetId of resolveCalleeFnIds(call.callee)) {
        const list = callsByFnId.get(targetId);
        if (list === undefined) callsByFnId.set(targetId, [call.args]);
        else list.push(call.args);
      }
    }
  }

  interface EvalOutcome {
    hasDispatch: boolean;
    hasAnyLiteral: boolean;
  }

  const mergeOutcome = (a: EvalOutcome, b: EvalOutcome): EvalOutcome => ({
    hasAnyLiteral: a.hasAnyLiteral || b.hasAnyLiteral,
    hasDispatch: a.hasDispatch || b.hasDispatch,
  });

  const substituteParams = (
    expr: UrlExpr,
    targetFnId: string,
    args: readonly UrlExpr[]
  ): UrlExpr => {
    switch (expr.kind) {
      case "literal":
      case "constRef":
      case "unknown":
        return expr;
      case "param": {
        if (expr.fnId !== targetFnId) return expr;
        const arg = args[expr.index];
        if (arg === undefined) return { kind: "unknown" };
        if (expr.prop !== undefined) {
          if (arg.kind === "object" && arg.props[expr.prop] !== undefined) {
            return arg.props[expr.prop];
          }
          if (arg.kind === "param" && arg.prop === undefined) {
            return { fnId: arg.fnId, index: arg.index, kind: "param", prop: expr.prop };
          }
          return { kind: "unknown" };
        }
        return arg;
      }
      case "concat":
        return {
          kind: "concat",
          parts: expr.parts.map((p) => substituteParams(p, targetFnId, args)),
        };
      case "branch":
        return {
          kind: "branch",
          options: expr.options.map((o) => substituteParams(o, targetFnId, args)),
        };
      case "call":
        return {
          args: expr.args.map((a) => substituteParams(a, targetFnId, args)),
          callee: expr.callee,
          kind: "call",
        };
      case "object": {
        const props: Record<string, UrlExpr> = {};
        for (const [k, v] of Object.entries(expr.props)) {
          props[k] = substituteParams(v, targetFnId, args);
        }
        return { kind: "object", props };
      }
    }
  };

  const MAX_CALL_HOPS = 4;

  const evalUrl = (
    expr: UrlExpr,
    callHops: number,
    inlineDepth: number,
    seenParams: Set<string>,
    seenConsts: Set<string>
  ): EvalOutcome => {
    switch (expr.kind) {
      case "unknown":
      case "object":
        return { hasAnyLiteral: false, hasDispatch: false };
      case "literal":
        return {
          hasAnyLiteral: expr.value.length > 0,
          hasDispatch: isDispatchPathLiteral(expr.value),
        };
      case "concat": {
        let out: EvalOutcome = { hasAnyLiteral: false, hasDispatch: false };
        for (const part of expr.parts) {
          out = mergeOutcome(out, evalUrl(part, callHops, inlineDepth, seenParams, seenConsts));
          if (out.hasDispatch) return out;
        }
        return out;
      }
      case "branch": {
        let out: EvalOutcome = { hasAnyLiteral: false, hasDispatch: false };
        for (const option of expr.options) {
          out = mergeOutcome(out, evalUrl(option, callHops, inlineDepth, seenParams, seenConsts));
          if (out.hasDispatch) return out;
        }
        return out;
      }
      case "constRef": {
        const key = `${expr.rel}#${expr.name}`;
        if (seenConsts.has(key)) return { hasAnyLiteral: false, hasDispatch: false };
        const nextConsts = new Set(seenConsts);
        nextConsts.add(key);
        const target = resolveExported(expr.rel, expr.name, (s, name) => s.consts.get(name));
        if (target === undefined) return { hasAnyLiteral: false, hasDispatch: false };
        return evalUrl(target, callHops, inlineDepth, seenParams, nextConsts);
      }
      case "call": {
        if (inlineDepth >= 4) return { hasAnyLiteral: false, hasDispatch: false };
        let out: EvalOutcome = { hasAnyLiteral: false, hasDispatch: false };
        const fnIds = resolveCalleeFnIds(expr.callee);
        for (const fnId of fnIds) {
          const fn = allFunctions.get(fnId);
          if (fn === undefined) continue;
          for (const ret of fn.returnExprs) {
            const sub = substituteParams(ret, fnId, expr.args);
            out = mergeOutcome(
              out,
              evalUrl(sub, callHops, inlineDepth + 1, seenParams, seenConsts)
            );
            if (out.hasDispatch) return out;
          }
        }
        return out;
      }
      case "param": {
        if (callHops >= MAX_CALL_HOPS) return { hasAnyLiteral: false, hasDispatch: false };
        const key = `${expr.fnId}#${expr.index}#${expr.prop ?? ""}`;
        if (seenParams.has(key)) return { hasAnyLiteral: false, hasDispatch: false };
        const nextParams = new Set(seenParams);
        nextParams.add(key);
        const callers = callsByFnId.get(expr.fnId) ?? [];
        let out: EvalOutcome = { hasAnyLiteral: false, hasDispatch: false };
        for (const callerArgs of callers) {
          out = mergeOutcome(
            out,
            evalUrl(
              substituteParams(expr, expr.fnId, callerArgs),
              callHops + 1,
              inlineDepth,
              nextParams,
              seenConsts
            )
          );
          if (out.hasDispatch) return out;
        }
        return out;
      }
    }
  };

  const hits: CensusHit[] = [];
  const notRead: CensusHit[] = [];
  for (const summary of summaries.values()) {
    if (summary.rel === "web/src/api/client.ts") continue;
    for (const call of summary.fetchCalls) {
      const outcome = evalUrl(call.urlExpr, 0, 0, new Set(), new Set());
      if (outcome.hasDispatch) {
        hits.push({ file: call.file, line: call.line, symbol: call.symbol });
      } else if (!outcome.hasAnyLiteral) {
        notRead.push({ file: call.file, line: call.line, symbol: call.symbol });
      }
    }
  }
  return { hits: sortHits(hits), notRead: sortHits(notRead), unknownReasons };
}

// ---------------------------------------------------------------------------
// 6. client-route-method

function scanClientRouteMethods(tree: CensusTree): CensusHit[] {
  const hits: CensusHit[] = [];
  for (const { rel, sf } of tree.productionFiles) {
    const visit = (node: ts.Node): void => {
      if (ts.isClassDeclaration(node) && node.name?.text === "DispatchApiClient") {
        for (const member of node.members) {
          if (!ts.isMethodDeclaration(member)) continue;
          if (ts.isPrivateIdentifier(member.name)) continue;
          const isPrivate =
            ts.getModifiers(member)?.some((m) => m.kind === ts.SyntaxKind.PrivateKeyword) ?? false;
          if (isPrivate) continue;
          const name = member.name.getText(sf);
          if (name === "send") continue;
          hits.push({ file: rel, line: lineOf(sf, member), symbol: name });
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 7. api-types-export

function scanApiTypesExports(tree: CensusTree): CensusHit[] {
  const typesAbs = join(tree.packageDir, "web/src/api/types.ts");
  const sf = tree.program.getSourceFile(typesAbs);
  if (sf === undefined) return [];

  // Map exported specifier names to their line in `types.ts` for accurate line reporting on re-exports.
  const lineByExportName = new Map<string, number>();
  for (const stmt of sf.statements) {
    if (
      ts.isExportDeclaration(stmt) &&
      stmt.exportClause !== undefined &&
      ts.isNamedExports(stmt.exportClause)
    ) {
      for (const el of stmt.exportClause.elements) {
        lineByExportName.set(el.name.text, lineOf(sf, el));
      }
    } else if (
      (ts.isInterfaceDeclaration(stmt) ||
        ts.isTypeAliasDeclaration(stmt) ||
        ts.isFunctionDeclaration(stmt) ||
        ts.isClassDeclaration(stmt) ||
        ts.isEnumDeclaration(stmt)) &&
      stmt.name !== undefined &&
      hasExportModifier(stmt)
    ) {
      lineByExportName.set(stmt.name.text, lineOf(sf, stmt));
    } else if (ts.isVariableStatement(stmt) && hasExportModifier(stmt)) {
      for (const decl of stmt.declarationList.declarations) {
        if (ts.isIdentifier(decl.name)) {
          lineByExportName.set(decl.name.text, lineOf(sf, decl));
        }
      }
    }
  }

  const modSym = tree.checker.getSymbolAtLocation(sf);
  if (modSym === undefined) return [];
  const hits: CensusHit[] = [];
  for (const exp of tree.checker.getExportsOfModule(modSym)) {
    const name = exp.getName();
    let line = lineByExportName.get(name);
    if (line === undefined) {
      const localDecl = exp.declarations?.find(
        (d) => resolve(d.getSourceFile().fileName) === resolve(typesAbs)
      );
      line = localDecl !== undefined ? lineOf(sf, localDecl) : 1;
    }
    hits.push({ file: "web/src/api/types.ts", line, symbol: name });
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 8. tab-storage-shape-import

function scanTabStorageShapeImports(tree: CensusTree): CensusHit[] {
  const targetRel = "web/src/features/writes/tab-storage.ts";
  const hits: CensusHit[] = [];
  for (const { abs, rel, sf } of tree.productionFiles) {
    if (rel === targetRel) continue;
    for (const stmt of sf.statements) {
      if (!ts.isImportDeclaration(stmt) || !ts.isStringLiteralLike(stmt.moduleSpecifier)) continue;
      if (resolveImportRel(tree, abs, stmt.moduleSpecifier.text) !== targetRel) continue;
      const nb = stmt.importClause?.namedBindings;
      if (nb !== undefined && ts.isNamedImports(nb)) {
        for (const el of nb.elements) {
          if ((el.propertyName ?? el.name).text === "shape") {
            hits.push({ file: rel, line: lineOf(sf, el), symbol: "shape" });
          }
        }
      } else if (nb !== undefined && ts.isNamespaceImport(nb)) {
        const nsName = nb.name.text;
        const visit = (node: ts.Node): void => {
          if (
            ts.isPropertyAccessExpression(node) &&
            ts.isIdentifier(node.expression) &&
            node.expression.text === nsName &&
            node.name.text === "shape"
          ) {
            hits.push({ file: rel, line: lineOf(sf, node), symbol: `${nsName}.shape` });
          }
          ts.forEachChild(node, visit);
        };
        visit(sf);
      }
    }
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 9. zod-import & 10. ajv-import

function scanPackageSpecifierImports(tree: CensusTree, pkgName: string): CensusHit[] {
  const prefix = `${pkgName}/`;
  const hits: CensusHit[] = [];
  for (const { rel, sf } of tree.productionFiles) {
    for (const spec of collectModuleSpecifiers(sf)) {
      if (spec.text === pkgName || spec.text.startsWith(prefix)) {
        hits.push({ file: rel, line: lineOf(sf, spec), symbol: spec.text });
      }
    }
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 11. api-types-file & 12. hand-written-shapes-file

function scanFileExists(tree: CensusTree, rel: string): CensusHit[] {
  return tree.fileExists(join(tree.packageDir, rel))
    ? [{ file: rel, line: 1, symbol: "exists" }]
    : [];
}

// ---------------------------------------------------------------------------
// 13. query-key-literal

function unwrapAssertions(expr: ts.Expression): ts.Expression {
  let current = expr;
  while (
    ts.isParenthesizedExpression(current) ||
    ts.isAsExpression(current) ||
    ts.isSatisfiesExpression(current) ||
    ts.isTypeAssertionExpression(current)
  ) {
    current = current.expression;
  }
  return current;
}

/** Each value `expr` can take that is an array literal, as written with its assertions: `expr`
 *  itself, or a branch of a `?:`, `??` or `||` in it, so a key that chooses between literals
 *  counts each of them. */
function arrayLiteralBranches(expr: ts.Expression): ts.Expression[] {
  const value = unwrapAssertions(expr);
  if (ts.isArrayLiteralExpression(value)) return [expr];
  if (ts.isConditionalExpression(value)) {
    return [...arrayLiteralBranches(value.whenTrue), ...arrayLiteralBranches(value.whenFalse)];
  }
  if (
    ts.isBinaryExpression(value) &&
    (value.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken ||
      value.operatorToken.kind === ts.SyntaxKind.BarBarToken)
  ) {
    return [...arrayLiteralBranches(value.left), ...arrayLiteralBranches(value.right)];
  }
  return [];
}

function scanQueryKeyLiterals(tree: CensusTree): CensusHit[] {
  const hits: CensusHit[] = [];
  for (const { rel, sf } of tree.productionFiles) {
    const visit = (node: ts.Node): void => {
      if (
        ts.isPropertyAssignment(node) &&
        ((ts.isIdentifier(node.name) && node.name.text === "queryKey") ||
          (ts.isStringLiteral(node.name) && node.name.text === "queryKey"))
      ) {
        for (const literal of arrayLiteralBranches(node.initializer)) {
          hits.push({
            file: rel,
            line: lineOf(sf, node),
            symbol: compactText(sf, literal),
          });
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 14. api-singleton-import

function fileCallsDefineWriteKind(sf: ts.SourceFile): boolean {
  let found = false;
  const visit = (node: ts.Node): void => {
    if (found) return;
    if (ts.isCallExpression(node)) {
      const callee = node.expression;
      if (
        (ts.isIdentifier(callee) && callee.text === "defineWriteKind") ||
        (ts.isPropertyAccessExpression(callee) && callee.name.text === "defineWriteKind")
      ) {
        found = true;
        return;
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  return found;
}

function scanApiSingletonImports(tree: CensusTree): CensusHit[] {
  const clientRel = "web/src/api/client.ts";
  const hits: CensusHit[] = [];
  for (const { abs, rel, sf } of tree.productionFiles) {
    if (rel === clientRel) continue;
    const fileHits: CensusHit[] = [];
    for (const stmt of sf.statements) {
      if (!ts.isImportDeclaration(stmt) || !ts.isStringLiteralLike(stmt.moduleSpecifier)) continue;
      if (stmt.importClause?.isTypeOnly === true) continue;
      if (resolveImportRel(tree, abs, stmt.moduleSpecifier.text) !== clientRel) continue;
      const nb = stmt.importClause?.namedBindings;
      if (nb !== undefined && ts.isNamedImports(nb)) {
        for (const el of nb.elements) {
          if (!el.isTypeOnly && (el.propertyName ?? el.name).text === "api") {
            fileHits.push({ file: rel, line: lineOf(sf, el), symbol: "api" });
          }
        }
      }
    }
    // A write-kind module may import `api`; the walk that finds one runs only behind an import.
    if (fileHits.length > 0 && !fileCallsDefineWriteKind(sf)) hits.push(...fileHits);
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 15. event-refresh-rule

function enclosingOwnerName(node: ts.Node): string {
  let current: ts.Node | undefined = node.parent;
  while (current !== undefined) {
    if (ts.isFunctionDeclaration(current) && current.name !== undefined) {
      return current.name.text;
    }
    if (ts.isMethodDeclaration(current) && ts.isIdentifier(current.name)) {
      return current.name.text;
    }
    if (ts.isVariableDeclaration(current) && ts.isIdentifier(current.name)) {
      return current.name.text;
    }
    current = current.parent;
  }
  return "<top-level>";
}

function typeNodeIsEventTypeRecord(node: ts.TypeNode | undefined): boolean {
  if (node === undefined) return false;
  if (ts.isParenthesizedTypeNode(node)) return typeNodeIsEventTypeRecord(node.type);
  if (!ts.isTypeReferenceNode(node) || !ts.isIdentifier(node.typeName)) return false;
  const name = node.typeName.text;
  if ((name === "Partial" || name === "Readonly") && node.typeArguments?.length === 1) {
    return typeNodeIsEventTypeRecord(node.typeArguments[0]);
  }
  if (name === "Record" && node.typeArguments !== undefined && node.typeArguments.length >= 1) {
    const keyArg = node.typeArguments[0];
    if (
      ts.isTypeReferenceNode(keyArg) &&
      ts.isIdentifier(keyArg.typeName) &&
      keyArg.typeName.text === "EventType"
    ) {
      return true;
    }
  }
  return false;
}

function isEventTypeRecordObject(obj: ts.ObjectLiteralExpression): boolean {
  const parent = obj.parent;
  if (parent === undefined) return false;
  if (ts.isVariableDeclaration(parent) && parent.initializer === obj) {
    return typeNodeIsEventTypeRecord(parent.type);
  }
  if (
    (ts.isSatisfiesExpression(parent) || ts.isAsExpression(parent)) &&
    parent.expression === obj
  ) {
    return typeNodeIsEventTypeRecord(parent.type);
  }
  return false;
}

function isEventTypeAccess(expr: ts.Expression, sf: ts.SourceFile): boolean {
  return (
    ts.isPropertyAccessExpression(expr) &&
    expr.name.text === "type" &&
    (expr.expression.getText(sf) === "event" || expr.expression.getText(sf).endsWith(".event"))
  );
}

function scanEventRefreshRules(tree: CensusTree): CensusHit[] {
  const target = tree.productionFiles.find((f) => f.rel === "web/src/api/event-refresh.ts");
  if (target === undefined) return [];
  const { rel, sf } = target;
  const hits: CensusHit[] = [];

  const visit = (node: ts.Node): void => {
    // 1. Object literal with a `queryKey` property.
    if (ts.isObjectLiteralExpression(node)) {
      const hasQueryKey = node.properties.some(
        (p) =>
          (ts.isPropertyAssignment(p) &&
            ((ts.isIdentifier(p.name) && p.name.text === "queryKey") ||
              (ts.isStringLiteral(p.name) && p.name.text === "queryKey"))) ||
          (ts.isShorthandPropertyAssignment(p) && p.name.text === "queryKey")
      );
      if (hasQueryKey) {
        hits.push({
          file: rel,
          line: lineOf(sf, node),
          symbol: `queryKey in ${enclosingOwnerName(node)}`,
        });
      }
      // 4. Property of an object literal typed as a record keyed by EventType.
      if (isEventTypeRecordObject(node)) {
        const owner = enclosingOwnerName(node);
        for (const prop of node.properties) {
          if (ts.isPropertyAssignment(prop)) {
            const keyText =
              ts.isStringLiteral(prop.name) || ts.isIdentifier(prop.name)
                ? prop.name.text
                : prop.name.getText(sf);
            hits.push({
              file: rel,
              line: lineOf(sf, prop),
              symbol: `record ${owner}[${keyText}]`,
            });
          }
        }
      }
    }

    // 2. `case` label that names an event type (inside a switch over `event.type` or dotted event literal).
    if (ts.isCaseClause(node) && ts.isStringLiteralLike(node.expression)) {
      const switchStmt = node.parent?.parent;
      const switchesOnEventType =
        switchStmt !== undefined &&
        ts.isSwitchStatement(switchStmt) &&
        isEventTypeAccess(switchStmt.expression, sf);
      if (switchesOnEventType || node.expression.text.includes(".")) {
        hits.push({
          file: rel,
          line: lineOf(sf, node),
          symbol: `case "${node.expression.text}" in ${enclosingOwnerName(node)}`,
        });
      }
    }

    // 3. Comparison of `event.type` with a string literal.
    if (
      ts.isBinaryExpression(node) &&
      (node.operatorToken.kind === ts.SyntaxKind.EqualsEqualsEqualsToken ||
        node.operatorToken.kind === ts.SyntaxKind.ExclamationEqualsEqualsToken ||
        node.operatorToken.kind === ts.SyntaxKind.EqualsEqualsToken ||
        node.operatorToken.kind === ts.SyntaxKind.ExclamationEqualsToken)
    ) {
      const op = node.operatorToken.getText(sf);
      if (isEventTypeAccess(node.left, sf) && ts.isStringLiteralLike(node.right)) {
        hits.push({
          file: rel,
          line: lineOf(sf, node),
          symbol: `event.type ${op} "${node.right.text}" in ${enclosingOwnerName(node)}`,
        });
      } else if (isEventTypeAccess(node.right, sf) && ts.isStringLiteralLike(node.left)) {
        hits.push({
          file: rel,
          line: lineOf(sf, node),
          symbol: `event.type ${op} "${node.left.text}" in ${enclosingOwnerName(node)}`,
        });
      }
    }

    ts.forEachChild(node, visit);
  };
  visit(sf);
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 16. api-imports-feature

function scanApiImportsFeature(tree: CensusTree): CensusHit[] {
  const hits: CensusHit[] = [];
  for (const { abs, rel, sf } of tree.productionFiles) {
    if (!rel.startsWith("web/src/api/")) continue;
    for (const spec of collectModuleSpecifiers(sf)) {
      const targetRel = resolveImportRel(tree, abs, spec.text);
      if (targetRel?.startsWith("web/src/features/")) {
        hits.push({ file: rel, line: lineOf(sf, spec), symbol: spec.text });
      }
    }
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 17. event-head-read

function isInsideTypeContext(node: ts.Node): boolean {
  let current: ts.Node | undefined = node.parent;
  while (current !== undefined) {
    if (
      ts.isTypeNode(current) ||
      ts.isInterfaceDeclaration(current) ||
      ts.isTypeAliasDeclaration(current)
    ) {
      return true;
    }
    current = current.parent;
  }
  return false;
}

function scanEventHeadReads(tree: CensusTree): CensusHit[] {
  const hits: CensusHit[] = [];
  for (const { rel, sf } of tree.productionFiles) {
    const visit = (node: ts.Node): void => {
      if (
        ts.isPropertyAccessExpression(node) &&
        node.name.text === "event_head" &&
        !(
          node.parent !== undefined &&
          ts.isBinaryExpression(node.parent) &&
          node.parent.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
          node.parent.left === node
        )
      ) {
        hits.push({ file: rel, line: lineOf(sf, node), symbol: compactText(sf, node) });
      } else if (
        ts.isElementAccessExpression(node) &&
        ts.isStringLiteralLike(node.argumentExpression) &&
        node.argumentExpression.text === "event_head"
      ) {
        hits.push({ file: rel, line: lineOf(sf, node), symbol: compactText(sf, node) });
      } else if (
        ts.isBindingElement(node) &&
        node.parent !== undefined &&
        ts.isObjectBindingPattern(node.parent)
      ) {
        const keyName =
          node.propertyName !== undefined
            ? ts.isIdentifier(node.propertyName) || ts.isStringLiteral(node.propertyName)
              ? node.propertyName.text
              : undefined
            : ts.isIdentifier(node.name)
              ? node.name.text
              : undefined;
        // The key is compared first: the type-context test walks every ancestor.
        if (keyName === "event_head" && !isInsideTypeContext(node)) {
          hits.push({ file: rel, line: lineOf(sf, node), symbol: "{ event_head }" });
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 18. shared-worker

function scanSharedWorker(tree: CensusTree): CensusHit[] {
  const hits: CensusHit[] = [];
  for (const { rel, sf } of tree.productionFiles) {
    const visit = (node: ts.Node): void => {
      if (ts.isIdentifier(node) && node.text === "SharedWorker") {
        const parent = node.parent;
        const isDeclarationName =
          parent !== undefined &&
          ((ts.isVariableDeclaration(parent) && parent.name === node) ||
            (ts.isParameter(parent) && parent.name === node) ||
            (ts.isFunctionDeclaration(parent) && parent.name === node) ||
            (ts.isClassDeclaration(parent) && parent.name === node) ||
            (ts.isInterfaceDeclaration(parent) && parent.name === node) ||
            (ts.isTypeAliasDeclaration(parent) && parent.name === node) ||
            (ts.isPropertyAssignment(parent) && parent.name === node) ||
            (ts.isPropertySignature(parent) && parent.name === node));
        const isUnrelatedMember =
          parent !== undefined &&
          ts.isPropertyAccessExpression(parent) &&
          parent.name === node &&
          !(ts.isIdentifier(parent.expression) && GLOBAL_OBJECTS[parent.expression.text] === true);
        if (!isDeclarationName && !isUnrelatedMember) {
          hits.push({
            file: rel,
            line: lineOf(sf, node),
            symbol: compactText(sf, parent ?? node),
          });
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// 19. timer-read (inventory)

const QUERY_READ_METHODS: Record<string, true> = {
  ensureQueryData: true,
  fetchQuery: true,
  prefetchQuery: true,
  refetchQueries: true,
};

/** What the census reads of a method of `DispatchApiClient`. */
interface ClientRoute {
  /** The route the method's body names, where it names one. */
  readonly route: string | undefined;
  /** Whether the method sends a request and each request it sends is a GET, so that a call of it
   *  starts a read. */
  readonly read: boolean;
}

/** The request helpers of `DispatchApiClient` (web/src/api/client.ts), by the verb they send:
 *  `read` sends a GET; `post`, `put`, `patch` and `remove` write by their verb, through `send`,
 *  the one path every write takes. `json`, `response` and `exchange` send the `method` of their
 *  `init`, their second argument (`initSendsGet`). */
const CLIENT_REQUEST_HELPERS: Readonly<Record<string, "get" | "write" | "init">> = {
  exchange: "init",
  json: "init",
  patch: "write",
  post: "write",
  put: "write",
  read: "get",
  remove: "write",
  response: "init",
  send: "write",
};

/** Whether `init`, the `RequestInit` a request helper sends, sends a GET: it is absent, or names no
 *  `method`, or names GET. An object literal is read by its `method` property and its spreads, any
 *  other `init` by whether its type has a `method`. */
function initSendsGet(checker: ts.TypeChecker, init: ts.Expression | undefined): boolean {
  if (init === undefined) return true;
  const literal = unwrapAssertions(init);
  if (!ts.isObjectLiteralExpression(literal)) {
    return checker.getTypeAtLocation(literal).getProperty("method") === undefined;
  }
  return literal.properties.every((property) => {
    if (ts.isSpreadAssignment(property)) return initSendsGet(checker, property.expression);
    const name = property.name;
    if (!(ts.isIdentifier(name) || ts.isStringLiteral(name)) || name.text !== "method") return true;
    if (!ts.isPropertyAssignment(property)) return false;
    const value = unwrapAssertions(property.initializer);
    return ts.isStringLiteralLike(value) && value.text.toUpperCase() === "GET";
  });
}

/** Each method of `DispatchApiClient` that names a route or sends a request: its route, and
 *  whether each of its requests is a GET, by the request helper it calls (`this.read`,
 *  `this.post`, ...: `CLIENT_REQUEST_HELPERS`). */
function buildClientMethodRoutes(tree: CensusTree): Map<string, ClientRoute> {
  const routes = new Map<string, ClientRoute>();
  const clientFile = tree.productionFiles.find((f) => f.rel === "web/src/api/client.ts");
  if (clientFile === undefined) return routes;

  const visit = (node: ts.Node): void => {
    if (ts.isClassDeclaration(node) && node.name?.text === "DispatchApiClient") {
      for (const member of node.members) {
        if (!ts.isMethodDeclaration(member) || member.body === undefined) continue;
        if (!ts.isIdentifier(member.name)) continue;
        const methodName = member.name.text;
        let foundRoute: string | undefined;
        let requests = 0;
        let allGet = true;
        const readBody = (inner: ts.Node): void => {
          if (
            ts.isCallExpression(inner) &&
            ts.isPropertyAccessExpression(inner.expression) &&
            inner.expression.expression.kind === ts.SyntaxKind.ThisKeyword
          ) {
            const name = inner.expression.name.text;
            if (Object.hasOwn(CLIENT_REQUEST_HELPERS, name)) {
              const helper = CLIENT_REQUEST_HELPERS[name];
              requests += 1;
              if (
                helper === "write" ||
                (helper === "init" && !initSendsGet(tree.checker, inner.arguments[1]))
              ) {
                allGet = false;
              }
            }
          }
          if (
            foundRoute === undefined &&
            (ts.isStringLiteral(inner) ||
              ts.isNoSubstitutionTemplateLiteral(inner) ||
              ts.isTemplateHead(inner)) &&
            (inner.text.startsWith("/api/") || inner.text.startsWith("/auth/"))
          ) {
            foundRoute = inner.text;
          }
          ts.forEachChild(inner, readBody);
        };
        readBody(member.body);
        if (foundRoute !== undefined || requests > 0) {
          routes.set(methodName, { read: requests > 0 && allGet, route: foundRoute });
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(clientFile.sf);
  return routes;
}

function resolveIdentifierDecl(checker: ts.TypeChecker, node: ts.Node): ts.Declaration | undefined {
  let sym = checker.getSymbolAtLocation(node);
  if (sym !== undefined && (sym.flags & ts.SymbolFlags.Alias) !== 0) {
    sym = checker.getAliasedSymbol(sym);
  }
  return sym?.valueDeclaration ?? sym?.declarations?.[0];
}

function findObjectLiteralReturnedBy(
  decl: ts.Declaration | undefined
): ts.ObjectLiteralExpression | undefined {
  if (decl === undefined) return undefined;
  let body: ts.Node | undefined;
  if (ts.isFunctionDeclaration(decl) || ts.isMethodDeclaration(decl)) {
    body = decl.body;
  } else if (ts.isVariableDeclaration(decl) && decl.initializer !== undefined) {
    const init = unwrapAssertions(decl.initializer);
    if (ts.isObjectLiteralExpression(init)) return init;
    if (ts.isArrowFunction(init) || ts.isFunctionExpression(init)) {
      body = init.body;
    } else if (ts.isCallExpression(init) && init.arguments.length > 0) {
      const arg0 = unwrapAssertions(init.arguments[0]);
      if (ts.isObjectLiteralExpression(arg0)) return arg0;
    }
  }
  if (body === undefined) return undefined;
  if (!ts.isBlock(body)) {
    const unwrapped = unwrapAssertions(body as ts.Expression);
    if (ts.isObjectLiteralExpression(unwrapped)) return unwrapped;
    if (ts.isCallExpression(unwrapped) && unwrapped.arguments.length > 0) {
      const arg0 = unwrapAssertions(unwrapped.arguments[0]);
      if (ts.isObjectLiteralExpression(arg0)) return arg0;
    }
    return undefined;
  }
  let found: ts.ObjectLiteralExpression | undefined;
  const visit = (n: ts.Node): void => {
    if (found !== undefined) return;
    if (ts.isReturnStatement(n) && n.expression !== undefined) {
      const unwrapped = unwrapAssertions(n.expression);
      if (ts.isObjectLiteralExpression(unwrapped)) {
        found = unwrapped;
        return;
      }
      if (ts.isCallExpression(unwrapped) && unwrapped.arguments.length > 0) {
        const arg0 = unwrapAssertions(unwrapped.arguments[0]);
        if (ts.isObjectLiteralExpression(arg0)) {
          found = arg0;
          return;
        }
      }
    }
    ts.forEachChild(n, visit);
  };
  visit(body);
  return found;
}

/** The first Dispatch route `node` reaches: a client method's route, a route literal, or one in a
 *  local helper it calls (up to two hops). */
function extractRouteFromSubtree(
  checker: ts.TypeChecker,
  node: ts.Node,
  clientRoutes: ReadonlyMap<string, ClientRoute>,
  depth = 0,
  seen = new Set<ts.Node>()
): string | undefined {
  if (seen.has(node)) return undefined;
  seen.add(node);
  let route: string | undefined;
  const visit = (n: ts.Node): void => {
    if (route !== undefined) return;
    if (ts.isCallExpression(n)) {
      if (ts.isPropertyAccessExpression(n.expression)) {
        route = clientRoutes.get(n.expression.name.text)?.route;
        if (route !== undefined) return;
      } else if (ts.isIdentifier(n.expression) && depth < 2) {
        const decl = resolveIdentifierDecl(checker, n.expression);
        if (
          decl !== undefined &&
          !decl.getSourceFile().isDeclarationFile &&
          !decl.getSourceFile().fileName.includes("/node_modules/")
        ) {
          route = extractRouteFromSubtree(checker, decl, clientRoutes, depth + 1, seen);
          if (route !== undefined) return;
        }
      }
    }
    if (ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n) || ts.isTemplateHead(n)) {
      if (n.text.startsWith("/api/") || n.text.startsWith("/auth/")) {
        route = n.text;
        return;
      }
    }
    ts.forEachChild(n, visit);
  };
  visit(node);
  return route;
}

function hasGithubMeta(obj: ts.ObjectLiteralExpression): boolean {
  for (const prop of obj.properties) {
    if (
      ts.isPropertyAssignment(prop) &&
      ts.isIdentifier(prop.name) &&
      prop.name.text === "meta" &&
      ts.isObjectLiteralExpression(unwrapAssertions(prop.initializer))
    ) {
      const metaObj = unwrapAssertions(prop.initializer) as ts.ObjectLiteralExpression;
      for (const mp of metaObj.properties) {
        if (
          ts.isPropertyAssignment(mp) &&
          ts.isIdentifier(mp.name) &&
          mp.name.text === "github" &&
          mp.initializer.kind === ts.SyntaxKind.TrueKeyword
        ) {
          return true;
        }
      }
    }
  }
  return false;
}

function extractRouteFromQueryObject(
  checker: ts.TypeChecker,
  obj: ts.ObjectLiteralExpression,
  clientRoutes: ReadonlyMap<string, ClientRoute>,
  depth = 0
): { route?: string; isGithub: boolean } {
  let isGithub = hasGithubMeta(obj);

  // Check direct `queryFn` property first.
  for (const prop of obj.properties) {
    if (
      ts.isPropertyAssignment(prop) &&
      ts.isIdentifier(prop.name) &&
      prop.name.text === "queryFn"
    ) {
      const route = extractRouteFromSubtree(checker, prop.initializer, clientRoutes);
      if (route !== undefined) {
        return { isGithub: isGithub || route.startsWith("/api/github/"), route };
      }
    }
    if (
      ts.isMethodDeclaration(prop) &&
      ts.isIdentifier(prop.name) &&
      prop.name.text === "queryFn"
    ) {
      const route = extractRouteFromSubtree(checker, prop, clientRoutes);
      if (route !== undefined) {
        return { isGithub: isGithub || route.startsWith("/api/github/"), route };
      }
    }
  }

  // Follow one spread of a `queryOptions` factory (e.g. `...agentsQuery()`) or shared object (`...GITHUB`).
  if (depth < 2) {
    for (const prop of obj.properties) {
      if (!ts.isSpreadAssignment(prop)) continue;
      const spreadExpr = unwrapAssertions(prop.expression);
      let targetDecl: ts.Declaration | undefined;
      if (ts.isCallExpression(spreadExpr)) {
        targetDecl = resolveIdentifierDecl(checker, spreadExpr.expression);
      } else if (ts.isIdentifier(spreadExpr)) {
        targetDecl = resolveIdentifierDecl(checker, spreadExpr);
      }
      const targetObj = findObjectLiteralReturnedBy(targetDecl);
      if (targetObj !== undefined) {
        if (hasGithubMeta(targetObj)) isGithub = true;
        const inner = extractRouteFromQueryObject(checker, targetObj, clientRoutes, depth + 1);
        if (inner.isGithub) isGithub = true;
        if (inner.route !== undefined) {
          return { ...inner, isGithub: isGithub || inner.route.startsWith("/api/github/") };
        }
      }
    }
  }

  return { isGithub };
}

function isTimerCall(node: ts.CallExpression): string | undefined {
  const callee = node.expression;
  if (ts.isIdentifier(callee) && (callee.text === "setInterval" || callee.text === "setTimeout")) {
    return callee.text;
  }
  if (
    ts.isPropertyAccessExpression(callee) &&
    (callee.name.text === "setInterval" || callee.name.text === "setTimeout") &&
    ts.isIdentifier(callee.expression) &&
    GLOBAL_OBJECTS[callee.expression.text] === true
  ) {
    return callee.name.text;
  }
  return undefined;
}

function analyzeCallbackForRead(
  checker: ts.TypeChecker,
  node: ts.Node,
  clientRoutes: ReadonlyMap<string, ClientRoute>,
  depth = 0,
  seen = new Set<ts.Node>()
): { kind: string; route?: string } | undefined {
  if (depth > 3 || seen.has(node)) return undefined;
  seen.add(node);

  // Direct identifier passed as callback (e.g. `setInterval(pollFn, 61_000)`).
  if (ts.isIdentifier(node)) {
    const decl = resolveIdentifierDecl(checker, node);
    if (decl !== undefined) {
      return analyzeCallbackForRead(checker, decl, clientRoutes, depth + 1, seen);
    }
    return undefined;
  }

  // `owner.read` passed directly as callback (`setTimeout(owner.read, ms)` in StepsTab.tsx).
  if (ts.isPropertyAccessExpression(node) && node.name.text === "read") {
    const ownerDecl = resolveIdentifierDecl(checker, node.expression);
    if (
      ownerDecl !== undefined &&
      ts.isVariableDeclaration(ownerDecl) &&
      ownerDecl.initializer !== undefined &&
      ts.isCallExpression(ownerDecl.initializer) &&
      ts.isIdentifier(ownerDecl.initializer.expression) &&
      ownerDecl.initializer.expression.text === "ownQuery"
    ) {
      // Try extracting the route from the query factory passed to ownQuery's 2nd arg.
      let route: string | undefined;
      const keyArg = ownerDecl.initializer.arguments[1];
      if (keyArg !== undefined) {
        const findFactory = (k: ts.Node): void => {
          if (route !== undefined) return;
          if (ts.isCallExpression(k)) {
            const factoryDecl = resolveIdentifierDecl(checker, k.expression);
            const obj = findObjectLiteralReturnedBy(factoryDecl);
            if (obj !== undefined) {
              route = extractRouteFromQueryObject(checker, obj, clientRoutes).route;
            }
          }
          ts.forEachChild(k, findFactory);
        };
        findFactory(keyArg);
      }
      return { kind: "ownQuery", route };
    }
  }

  // Walk function/arrow body for read-starting calls.
  let root: ts.Node = node;
  if (ts.isVariableDeclaration(node) && node.initializer !== undefined) {
    root = node.initializer;
  }

  let match: { kind: string; route?: string } | undefined;
  const visit = (n: ts.Node): void => {
    if (match !== undefined) return;
    if (ts.isCallExpression(n)) {
      const callee = n.expression;
      // 1. `api.<method>(...)` of a method whose every request is a GET: a call of a write starts
      //    no read, and the walk goes on into its arguments.
      if (ts.isPropertyAccessExpression(callee)) {
        const mName = callee.name.text;
        if (ts.isIdentifier(callee.expression) && callee.expression.text === "api") {
          const method = clientRoutes.get(mName);
          if (method?.read === true) {
            match = { kind: `api.${mName}`, route: method.route };
            return;
          }
        }
        if (QUERY_READ_METHODS[mName] === true) {
          let route: string | undefined;
          const arg0 = n.arguments[0];
          if (arg0 !== undefined) {
            const unwrapped = unwrapAssertions(arg0);
            if (ts.isObjectLiteralExpression(unwrapped)) {
              route = extractRouteFromQueryObject(checker, unwrapped, clientRoutes).route;
            } else if (ts.isCallExpression(unwrapped)) {
              const obj = findObjectLiteralReturnedBy(
                resolveIdentifierDecl(checker, unwrapped.expression)
              );
              if (obj !== undefined) {
                route = extractRouteFromQueryObject(checker, obj, clientRoutes).route;
              }
            }
          }
          match = { kind: mName, route };
          return;
        }
        if (mName === "read") {
          const ownMatch = analyzeCallbackForRead(checker, callee, clientRoutes, depth + 1, seen);
          if (ownMatch !== undefined) {
            match = ownMatch;
            return;
          }
        }
      } else if (ts.isIdentifier(callee)) {
        if (QUERY_READ_METHODS[callee.text] === true) {
          match = { kind: callee.text };
          return;
        }
        // Follow local/imported helper call up to 3 hops.
        if (depth < 3) {
          const decl = resolveIdentifierDecl(checker, callee);
          if (
            decl !== undefined &&
            !decl.getSourceFile().isDeclarationFile &&
            !decl.getSourceFile().fileName.includes("/node_modules/")
          ) {
            const inner = analyzeCallbackForRead(checker, decl, clientRoutes, depth + 1, seen);
            if (inner !== undefined) {
              match = inner;
              return;
            }
          }
        }
      }
    }
    ts.forEachChild(n, visit);
  };
  visit(root);
  return match;
}

function scanTimerReads(tree: CensusTree): CensusHit[] {
  const clientRoutes = buildClientMethodRoutes(tree);
  const hits: CensusHit[] = [];

  // Map shared config variable declarations (e.g. `const GITHUB = { refetchInterval: ... }`)
  // to all spread sites across production files so each consumer query gets listed with its route.
  const spreadsByDecl = new Map<
    ts.Declaration,
    { rel: string; sf: ts.SourceFile; obj: ts.ObjectLiteralExpression }[]
  >();
  for (const { rel, sf } of tree.productionFiles) {
    const findSpreads = (node: ts.Node): void => {
      if (
        ts.isSpreadAssignment(node) &&
        ts.isIdentifier(node.expression) &&
        node.parent !== undefined &&
        ts.isObjectLiteralExpression(node.parent)
      ) {
        const decl = resolveIdentifierDecl(tree.checker, node.expression);
        if (decl !== undefined) {
          const list = spreadsByDecl.get(decl);
          const entry = { obj: node.parent, rel, sf };
          if (list === undefined) spreadsByDecl.set(decl, [entry]);
          else list.push(entry);
        }
      }
      ts.forEachChild(node, findSpreads);
    };
    findSpreads(sf);
  }

  /** The objects that spread the variable `obj` is the value of, or undefined when `obj` is no
   *  variable's value or nothing spreads it. */
  const spreadConsumersOf = (obj: ts.ObjectLiteralExpression) => {
    let holder: ts.Node | undefined = obj.parent;
    while (
      holder !== undefined &&
      (ts.isAsExpression(holder) ||
        ts.isSatisfiesExpression(holder) ||
        ts.isParenthesizedExpression(holder))
    ) {
      holder = holder.parent;
    }
    if (holder === undefined || !ts.isVariableDeclaration(holder)) return undefined;
    const consumers = spreadsByDecl.get(holder);
    return consumers !== undefined && consumers.length > 0 ? consumers : undefined;
  };
  const refetchSymbol = (isGithub: boolean, route: string | undefined): string =>
    `refetchInterval${isGithub ? " [GitHub]" : ""} ${route ?? "<unknown-route>"}`;

  for (const { rel, sf } of tree.productionFiles) {
    const visit = (node: ts.Node): void => {
      // Part A: `refetchInterval` property in an object literal.
      if (
        ts.isPropertyAssignment(node) &&
        ((ts.isIdentifier(node.name) && node.name.text === "refetchInterval") ||
          (ts.isStringLiteral(node.name) && node.name.text === "refetchInterval")) &&
        node.initializer.kind !== ts.SyntaxKind.FalseKeyword &&
        node.parent !== undefined &&
        ts.isObjectLiteralExpression(node.parent)
      ) {
        const direct = extractRouteFromQueryObject(tree.checker, node.parent, clientRoutes);
        // A `refetchInterval` on a shared config variable (like `GITHUB`) with no queryFn of its
        // own is listed at each object that spreads it, with that object's route.
        const consumers = direct.route === undefined ? spreadConsumersOf(node.parent) : undefined;
        if (consumers === undefined) {
          hits.push({
            file: rel,
            line: lineOf(sf, node),
            symbol: refetchSymbol(direct.isGithub, direct.route),
          });
        }
        for (const consumer of consumers ?? []) {
          const info = extractRouteFromQueryObject(tree.checker, consumer.obj, clientRoutes);
          hits.push({
            file: consumer.rel,
            line: lineOf(consumer.sf, consumer.obj),
            symbol: refetchSymbol(direct.isGithub || info.isGithub, info.route),
          });
        }
      }

      // Part B: `setInterval` / `setTimeout` whose callback starts a read.
      if (ts.isCallExpression(node)) {
        const timerKind = isTimerCall(node);
        if (timerKind !== undefined && node.arguments.length > 0) {
          const readMatch = analyzeCallbackForRead(tree.checker, node.arguments[0], clientRoutes);
          if (readMatch !== undefined) {
            const isGh = readMatch.route?.startsWith("/api/github/") ?? false;
            const tag = isGh ? " [GitHub]" : "";
            const routeText = readMatch.route !== undefined ? ` ${readMatch.route}` : "";
            hits.push({
              file: rel,
              line: lineOf(sf, node),
              symbol: `${timerKind} (${readMatch.kind})${tag}${routeText}`,
            });
          }
        }
      }

      ts.forEachChild(node, visit);
    };
    visit(sf);
  }
  return sortHits(hits);
}

// ---------------------------------------------------------------------------
// Entry point: run all kinds of one group against a built `CensusTree`.

export function runCensus(tree: CensusTree, group: CensusGroup): CensusResult {
  const hits: Record<string, readonly CensusHit[]> = {};
  const counts: Record<string, number> = {};
  let fetchUrlNotRead: readonly CensusHit[] = [];
  const unknownReasons = [...tree.unknownReasons];

  if (group === "wire") {
    const fetchResult = scanFetchToDispatch(tree);
    fetchUrlNotRead = fetchResult.notRead;
    unknownReasons.push(...fetchResult.unknownReasons);

    hits["assertion-of-any-or-unknown"] = scanAssertionsOfAnyOrUnknown(tree);
    hits["hand-written-wire-type"] = scanHandWrittenWireTypes(tree);
    hits["api-path-literal"] = scanPathLiterals(
      tree.productionFiles.filter((f) => !f.rel.startsWith("web/src/api/")),
      (text) => API_VERSION_PATH.test(text)
    );
    hits["e2e-api-route-literal"] = scanPathLiterals(
      tree.productionFiles.filter((f) => f.rel === "e2e/api.ts"),
      isDispatchPathLiteral
    );
    hits["fetch-to-dispatch"] = fetchResult.hits;
    hits["client-route-method"] = scanClientRouteMethods(tree);
    hits["api-types-export"] = scanApiTypesExports(tree);
    hits["tab-storage-shape-import"] = scanTabStorageShapeImports(tree);
    hits["zod-import"] = scanPackageSpecifierImports(tree, "zod");
    hits["ajv-import"] = scanPackageSpecifierImports(tree, "ajv");
    hits["api-types-file"] = scanFileExists(tree, "web/src/api/types.ts");
    hits["hand-written-shapes-file"] = scanFileExists(tree, "web/src/api/hand-written-shapes.md");
  } else {
    hits["query-key-literal"] = scanQueryKeyLiterals(tree);
    hits["api-singleton-import"] = scanApiSingletonImports(tree);
    hits["event-refresh-rule"] = scanEventRefreshRules(tree);
    hits["api-imports-feature"] = scanApiImportsFeature(tree);
    hits["event-head-read"] = scanEventHeadReads(tree);
    hits["shared-worker"] = scanSharedWorker(tree);
    hits["timer-read"] = scanTimerReads(tree);
  }

  for (const kind of kindsForGroup(group)) {
    counts[kind.id] = hits[kind.id]?.length ?? 0;
  }

  const filesRead = group === "wire" ? tree.allPackageFiles.length : tree.productionFiles.length;

  return {
    allPackageFilesCount: tree.allPackageFiles.length,
    counts,
    fetchUrlNotRead,
    filesRead,
    group,
    hits,
    productionFilesCount: tree.productionFiles.length,
    unknownReasons,
  };
}
