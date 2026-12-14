import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join, posix } from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";

import { rowsOfListing } from "../configurations";
import { rowLimit } from "./bounded-subprocess";
import { listing } from "./playwright-listing";

const document = readFileSync(new URL("../../docs/accessibility.md", import.meta.url), "utf8");
const webSource = fileURLToPath(new URL("../../web/src", import.meta.url));

// List the four areas' paths apart from the document so each list checks the other.
const areas = {
  Shell: [
    "app.tsx",
    "features/shell",
    "features/writes/PendingWritesIndicator.tsx",
    "features/inbox/DraftsNotKept.tsx",
  ],
  Inbox: [
    "features/inbox",
    "features/conversation/PendingSendTurn.tsx",
    "components/SelectionBar.tsx",
  ],
  "Ask card": [
    "features/ask-body",
    "components/QueryError.tsx",
    "components/LoadingSkeleton.tsx",
    "components/CopyButton.tsx",
    "components/MultiSelect.tsx",
    "components/PeoplePicker.tsx",
    "features/writes/LateStatus.tsx",
    "features/writes/KeptWriteNotice.tsx",
  ],
  "Spec tab": [
    "features/issue/SpecToolbar.tsx",
    "features/doc",
    "features/writes/LandedWithoutAnswer.tsx",
    "features/refs/RefPickerList.tsx",
    "features/artifacts/ArtifactUpload.tsx",
    "features/margin",
    "features/conversation/MentionComposer.tsx",
    "features/conversation/ComposerSendState.tsx",
    "features/conversation/ComposerLateStatus.tsx",
    "features/conversation/KeptDraftOffers.tsx",
    "features/decision-card/DecisionCard.tsx",
  ],
};

const primitives: Readonly<Record<string, string>> = {
  QueryError: "components/QueryError.tsx",
  LoadingSkeleton: "components/LoadingSkeleton.tsx",
  CopyButton: "components/CopyButton.tsx",
  MultiSelect: "components/MultiSelect.tsx",
  PeoplePicker: "components/PeoplePicker.tsx",
  LateStatus: "features/writes/LateStatus.tsx",
  DrawnBar: "components/SelectionBar.tsx",
  SelectionBar: "components/SelectionBar.tsx",
  RowWriteNote: "features/inbox/Inbox.tsx",
  RefPickerList: "features/refs/RefPickerList.tsx",
  DraftUploadStatus: "features/artifacts/ArtifactUpload.tsx",
  ArtifactUploadRow: "features/artifacts/ArtifactUpload.tsx",
  KeptWriteNotice: "features/writes/KeptWriteNotice.tsx",
  KeptNoteNotice: "features/writes/KeptWriteNotice.tsx",
};

// These components stand outside the areas and forward `sr` to a primitive, so each call of one
// in the areas binds an id.
const primitiveHosts: Readonly<Record<string, string>> = {
  CopyRefButton: "features/refs/CopyRefButton.tsx",
  MentionField: "features/conversation/MentionField.tsx",
};

const required = [
  "focus-inbox",
  "focus-ask-card",
  "focus-spec-tab",
  "focus-after-answer",
  "focus-after-dismiss",
  "focus-after-snooze",
  "focus-after-approval",
  "off-answer",
  "off-approval",
  "off-comment",
  "off-document-edit",
  "off-message",
  "off-hand-on",
  "off-snooze",
  "off-dismiss",
];

const sampleValues = {
  time: "09:45",
  n: 2,
  band: "Waiting on agents",
  key: "INFRA-1",
  reason: "Forbidden",
  what: "your answer",
  made: "saved",
  count: 2,
  label: "INFRA-1 set to done",
  others: 2,
  going: "Snoozing",
  noun: "message",
  into: "your message",
} as const;

const documentLines = document.split(/\r?\n/);
const contractLines = documentLines.flatMap((text, index) => {
  if (!text.startsWith("- [")) return [];
  const notes: string[] = [];
  for (let next = index + 1; documentLines[next]?.startsWith("  ") === true; next += 1)
    notes.push(documentLines[next]);
  return [
    {
      text,
      line: index + 1,
      notes,
      parsed: /^- \[((?:sr|focus|off)-[a-z0-9-]+)\] (\S.*)$/.exec(text),
    },
  ];
});
const ids = new Set(contractLines.flatMap(({ parsed }) => (parsed === null ? [] : [parsed[1]])));
const noIds = "UNKNOWN: docs/accessibility.md has no contract ids";

function filesInArea(area: string): string[] {
  const sections = document.split(new RegExp(`^## ${area}\\r?$`, "m"));
  expect(sections, `Expected one ${area} section`).toHaveLength(2);
  const inventory = sections[1].split(/^## /m)[0].match(/^Files: .*$/gm) ?? [];
  const [fileList] = inventory;
  if (fileList === undefined || inventory.length !== 1) {
    throw new Error(`${area} needs one Files: line`);
  }
  expect(fileList, `${area}: list each path in backticks`).toMatch(
    /^Files: `[^`]+`(?:, `[^`]+`)*\.$/
  );
  return [...fileList.matchAll(/`([^`]+)`/g)].map((match) => match[1]);
}

function areaSources(): string[] {
  const tsx = new Bun.Glob("**/*.tsx");
  const paths = new Set<string>();
  for (const scope of Object.values(areas).flat()) {
    if (scope.endsWith(".tsx")) paths.add(scope);
    else
      for (const file of tsx.scanSync({ cwd: join(webSource, scope) }))
        paths.add(`${scope}/${file}`);
  }
  return [...paths].filter((file) => !/(?:\.test\.|\.stories\.|-fixture\.)/.test(file)).sort();
}

type OpeningTag = ts.JsxOpeningElement | ts.JsxSelfClosingElement;

function attribute(tag: OpeningTag, name: string): ts.JsxAttribute | undefined {
  return tag.attributes.properties.find(
    (prop): prop is ts.JsxAttribute => ts.isJsxAttribute(prop) && prop.name.getText() === name
  );
}

function isLiveRole(value: ts.Expression | ts.JsxAttributeValue | undefined): boolean {
  if (value === undefined) return false;
  if (ts.isStringLiteralLike(value)) return value.text === "status" || value.text === "alert";
  if (
    ts.isJsxExpression(value) ||
    ts.isParenthesizedExpression(value) ||
    ts.isAsExpression(value)
  ) {
    return isLiveRole(value.expression);
  }
  if (ts.isConditionalExpression(value))
    return isLiveRole(value.whenTrue) || isLiveRole(value.whenFalse);
  if (ts.isBinaryExpression(value)) {
    switch (value.operatorToken.kind) {
      case ts.SyntaxKind.AmpersandAmpersandToken:
      case ts.SyntaxKind.CommaToken:
        return isLiveRole(value.right);
      case ts.SyntaxKind.BarBarToken:
      case ts.SyntaxKind.QuestionQuestionToken:
        return isLiveRole(value.left) || isLiveRole(value.right);
    }
  }
  return false;
}

function isPrimitiveRegion(file: string, tag: OpeningTag): boolean {
  for (let node: ts.Node | undefined = tag.parent; node !== undefined; node = node.parent) {
    if (ts.isFunctionDeclaration(node)) return primitives[node.name?.text ?? ""] === file;
  }
  return false;
}

const sources = new Map<string, ts.SourceFile>();

function sourceOf(file: string): ts.SourceFile {
  let source = sources.get(file);
  if (source === undefined) {
    source = ts.createSourceFile(
      file,
      readFileSync(join(webSource, file), "utf8"),
      ts.ScriptTarget.Latest,
      true
    );
    sources.set(file, source);
  }
  return source;
}

function forwardsSr(tag: OpeningTag, prop: "sr" | "data-sr"): boolean {
  const value = attribute(tag, prop)?.initializer;
  return (
    value !== undefined &&
    ts.isJsxExpression(value) &&
    value.expression !== undefined &&
    ts.isIdentifier(value.expression) &&
    value.expression.text === "sr"
  );
}

/** Each component a call of which binds the `sr` it passes, with its file. */
const forwarders: Readonly<Record<string, string>> = { ...primitives, ...primitiveHosts };

interface Site {
  readonly where: string;
  readonly file: string;
  readonly prop: "sr" | "data-sr";
  readonly id: string | undefined;
  readonly forwards: boolean;
  /** The region's own tag, or the primitive call's. */
  readonly tag: OpeningTag;
}

function regionsIn(file: string): Site[] {
  const source = sourceOf(file);
  const sites: Site[] = [];
  const visit = (node: ts.Node): void => {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const tag = node;
      const name = tag.tagName.getText(source);
      const role = attribute(tag, "role")?.initializer;
      const live = attribute(tag, "aria-live");
      const liveRole = isLiveRole(role);
      const region = name === "output" || live !== undefined || liveRole;
      function add(prop: "sr" | "data-sr", description: string): void {
        const value = attribute(tag, prop)?.initializer;
        const { line } = source.getLineAndCharacterOfPosition(tag.getStart(source));
        sites.push({
          where: `${file}:${line + 1} ${description}`,
          file,
          prop,
          id: value !== undefined && ts.isStringLiteral(value) ? value.text : undefined,
          forwards: forwardsSr(tag, prop) && isPrimitiveRegion(file, tag),
          tag,
        });
      }
      if (region)
        add(
          "data-sr",
          [`<${name}>`, liveRole ? `role=${role?.getText(source)}` : "", live?.getText(source)]
            .filter(Boolean)
            .join(" ")
        );
      // A picker with no error source cannot draw an alert. Still check explicitly bound ids
      // (the Inbox field filters) and spreads, which could supply an error.
      const pickerWithoutError =
        name === "MultiSelect" &&
        attribute(tag, "error") === undefined &&
        attribute(tag, "sr") === undefined &&
        !tag.attributes.properties.some(ts.isJsxSpreadAttribute);
      if (Object.hasOwn(forwarders, name) && !pickerWithoutError) add("sr", `<${name}>`);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return sites;
}

/** The roles a region's tag can give it: each literal `role`, `output` for `<output>`, and, with
 *  no `role`, `status` for a polite `aria-live` and `alert` for an assertive one. */
function regionRoles(tag: OpeningTag): Set<string> {
  const roles = new Set<string>();
  const literals = (value: ts.Node, read: (text: string) => string | undefined): void => {
    if (ts.isStringLiteralLike(value)) {
      const role = read(value.text);
      if (role !== undefined) roles.add(role);
    }
    ts.forEachChild(value, (child) => literals(child, read));
  };
  const role = attribute(tag, "role")?.initializer;
  const live = attribute(tag, "aria-live")?.initializer;
  if (role !== undefined)
    literals(role, (text) => (text === "status" || text === "alert" ? text : undefined));
  else if (live !== undefined)
    literals(live, (text) => ({ polite: "status", assertive: "alert" })[text]);
  if (tag.tagName.getText() === "output") roles.add("output");
  return roles;
}

const forwardedRoleCache = new Map<string, Set<string>>();

/** The roles the region a forwarder passes `sr` to can take, through the forwarders it calls. */
function forwardedRoles(name: string): Set<string> {
  const cached = forwardedRoleCache.get(name);
  if (cached !== undefined) return cached;
  const roles = new Set<string>();
  forwardedRoleCache.set(name, roles);
  for (const tag of forwardingTags(name)) {
    const taken = forwardsSr(tag, "data-sr")
      ? regionRoles(tag)
      : forwardedRoles(tag.tagName.getText());
    for (const role of taken) roles.add(role);
  }
  return roles;
}

const wordsModulePath = String.raw`(?:[\w-]+\/)*(?:[\w-]+-)?words(?:-[\w-]+)?\.ts`;
const wordsModule = new RegExp(`^${wordsModulePath}$`);

/** The file a relative import of `file` names, or `undefined` for a package. */
function importedFile(file: string, specifier: string): string | undefined {
  if (!specifier.startsWith(".")) return undefined;
  const path = posix.join(posix.dirname(file), specifier);
  return [`${path}.ts`, `${path}.tsx`, `${path}/index.ts`, `${path}/index.tsx`].find((candidate) =>
    existsSync(join(webSource, candidate))
  );
}

type Declared =
  | { readonly kind: "import"; readonly specifier: string; readonly name: string }
  | {
      readonly kind: "variable";
      readonly declaration: ts.VariableDeclaration;
      readonly local: boolean;
    }
  | { readonly kind: "function" }
  | {
      readonly kind: "parameter";
      readonly owner: ts.SignatureDeclaration;
      readonly parameter: ts.ParameterDeclaration;
      /** The parameter's own name, or the element of its top-level pattern that binds the name. */
      readonly binding: ts.Identifier | ts.BindingElement;
    };

function binding(
  name: ts.BindingName,
  text: string
): ts.Identifier | ts.BindingElement | undefined {
  if (ts.isIdentifier(name)) return name.text === text ? name : undefined;
  for (const element of name.elements) {
    if (!ts.isOmittedExpression(element) && binding(element.name, text) !== undefined)
      return element;
  }
  return undefined;
}

/** What the name `identifier` reads is declared as, in the scopes around it. */
function declarationOf(identifier: ts.Identifier): Declared | undefined {
  const text = identifier.text;
  for (
    let scope: ts.Node | undefined = identifier.parent;
    scope !== undefined;
    scope = scope.parent
  ) {
    if (ts.isFunctionLike(scope)) {
      for (const parameter of scope.parameters) {
        const bound = binding(parameter.name, text);
        if (bound !== undefined)
          return { kind: "parameter", owner: scope, parameter, binding: bound };
      }
    }
    if (
      !ts.isBlock(scope) &&
      !ts.isSourceFile(scope) &&
      !ts.isCaseClause(scope) &&
      !ts.isDefaultClause(scope)
    )
      continue;
    for (const statement of scope.statements) {
      if (ts.isVariableStatement(statement)) {
        for (const declaration of statement.declarationList.declarations)
          if (binding(declaration.name, text) !== undefined)
            return { kind: "variable", declaration, local: !ts.isSourceFile(scope) };
      } else if (ts.isFunctionDeclaration(statement) && statement.name?.text === text) {
        return { kind: "function" };
      } else if (
        ts.isImportDeclaration(statement) &&
        ts.isStringLiteral(statement.moduleSpecifier)
      ) {
        const clause = statement.importClause;
        if (clause === undefined || clause.isTypeOnly) continue;
        const specifier = statement.moduleSpecifier.text;
        if (clause.name?.text === text) return { kind: "import", specifier, name: "default" };
        const named = clause.namedBindings;
        if (named !== undefined && ts.isNamespaceImport(named) && named.name.text === text)
          return { kind: "import", specifier, name: "*" };
        if (named !== undefined && ts.isNamedImports(named)) {
          for (const element of named.elements)
            if (!element.isTypeOnly && element.name.text === text)
              return {
                kind: "import",
                specifier,
                name: (element.propertyName ?? element.name).text,
              };
        }
      }
    }
  }
  return undefined;
}

/** A component as its calls name it: `path#Export`. */
function componentKey(file: string, tagName: ts.Identifier): string | undefined {
  const declared = declarationOf(tagName);
  if (declared?.kind === "import") {
    const target = importedFile(file, declared.specifier);
    return target === undefined ? undefined : `${target}#${declared.name}`;
  }
  if (declared?.kind === "function" || (declared?.kind === "variable" && !declared.local))
    return `${file}#${tagName.text}`;
  return undefined;
}

let componentCalls: Map<string, { readonly file: string; readonly tag: OpeningTag }[]> | undefined;

/** Every JSX call in the areas of the component `key` (`componentKey`). */
function callsOf(key: string): readonly { readonly file: string; readonly tag: OpeningTag }[] {
  if (componentCalls === undefined) {
    const calls = new Map<string, { readonly file: string; readonly tag: OpeningTag }[]>();
    for (const file of areaSources()) {
      const visit = (node: ts.Node): void => {
        if (
          (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) &&
          ts.isIdentifier(node.tagName)
        ) {
          const called = componentKey(file, node.tagName);
          if (called !== undefined)
            calls.set(called, [...(calls.get(called) ?? []), { file, tag: node }]);
        }
        ts.forEachChild(node, visit);
      };
      visit(sourceOf(file));
    }
    componentCalls = calls;
  }
  return componentCalls.get(key) ?? [];
}

function isRead(identifier: ts.Identifier): boolean {
  const { parent } = identifier;
  if (ts.isShorthandPropertyAssignment(parent)) return true;
  if (ts.isPropertyAccessExpression(parent)) return parent.expression === identifier;
  if (ts.isBindingElement(parent) && parent.propertyName === identifier) return false;
  return !("name" in parent && parent.name === identifier);
}

/** `identifier`'s export and the members read off it, up to the first one read at run time. */
function memberChain(identifier: ts.Identifier, exported: string): string[] {
  const chain = exported === "*" ? [] : [exported];
  let node: ts.Node = identifier;
  while (ts.isPropertyAccessExpression(node.parent) && node.parent.expression === node) {
    chain.push(node.parent.name.text);
    node = node.parent;
  }
  return chain;
}

interface Reach {
  readonly words: Set<string>;
  readonly seen: Set<ts.Node>;
  /** A forwarder whose own props the walk collects (`drawnProps`), rather than follow to its
   *  calls. */
  readonly propsOf?: { readonly key: string; readonly props: Set<string> };
}

const comparisons = new Set([
  ts.SyntaxKind.EqualsEqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsEqualsToken,
  ts.SyntaxKind.EqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsToken,
  ts.SyntaxKind.LessThanToken,
  ts.SyntaxKind.LessThanEqualsToken,
  ts.SyntaxKind.GreaterThanToken,
  ts.SyntaxKind.GreaterThanEqualsToken,
  ts.SyntaxKind.InstanceOfKeyword,
  ts.SyntaxKind.InKeyword,
]);

/** Adds to `reach.words` each words-module reference (`path#Export.member`) that `node` of `file`
 *  draws: one it reads, where its value can be drawn; through a const of a function around it,
 *  each one the const's value draws; and through a prop of the component around it, each one
 *  drawn by what every call of that component in the areas passes for the prop, or by the prop's
 *  default. A condition, a comparison and a hook's arguments draw nothing, nor does an attribute
 *  of an element of the page other than its spoken ones, nor an event handler, key, ref, class or
 *  style of a component; a call of a forwarder draws only the props its region draws
 *  (`drawnProps`). */
function reachedWords(file: string, node: ts.Node, reach: Reach): void {
  const visit = (child: ts.Node): void => {
    if (ts.isTypeNode(child) || ts.isTypeOfExpression(child)) return;
    if (ts.isPrefixUnaryExpression(child) && child.operator === ts.SyntaxKind.ExclamationToken)
      return;
    if (ts.isConditionalExpression(child)) {
      visit(child.whenTrue);
      visit(child.whenFalse);
      return;
    }
    if (ts.isBinaryExpression(child)) {
      if (comparisons.has(child.operatorToken.kind)) return;
      if (child.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) {
        visit(child.right);
        return;
      }
    }
    if (ts.isCallExpression(child)) {
      const callee = child.expression;
      const name = ts.isPropertyAccessExpression(callee) ? callee.name : callee;
      if (ts.isIdentifier(name) && /^use[A-Z]/.test(name.text)) return;
    }
    if (ts.isJsxElement(child) || ts.isJsxSelfClosingElement(child)) {
      const tag = ts.isJsxElement(child) ? child.openingElement : child;
      const name = tag.tagName.getText();
      const drawn = Object.hasOwn(forwarders, name) ? drawnProps(name) : undefined;
      for (const property of tag.attributes.properties) {
        if (!ts.isJsxAttribute(property) || property.initializer === undefined) continue;
        const prop = property.name.getText();
        const spoken =
          drawn !== undefined
            ? drawn.has(prop)
            : /^[a-z]/.test(name)
              ? /^(?:aria-label|title|alt)$/.test(prop)
              : !/^(?:on[A-Z]\w*|key|ref|className|style)$/.test(prop);
        if (spoken) visit(property.initializer);
      }
      if (ts.isJsxElement(child) && (drawn === undefined || drawn.has("children")))
        for (const inner of child.children) visit(inner);
      return;
    }
    if (ts.isIdentifier(child) && isRead(child)) reachFrom(file, child, reach);
    ts.forEachChild(child, visit);
  };
  visit(node);
}

function reachFrom(file: string, identifier: ts.Identifier, reach: Reach): void {
  const declared = declarationOf(identifier);
  if (declared?.kind === "import") {
    const module = importedFile(file, declared.specifier);
    const chain = memberChain(identifier, declared.name);
    if (module !== undefined && wordsModule.test(module) && chain.length > 0)
      reach.words.add(`${module}#${chain.join(".")}`);
  } else if (declared?.kind === "variable") {
    const { declaration, local } = declared;
    if (!local || declaration.initializer === undefined || reach.seen.has(declaration)) return;
    reach.seen.add(declaration);
    reachedWords(file, declaration.initializer, reach);
  } else if (declared?.kind === "parameter") {
    const { binding: element, owner, parameter } = declared;
    const component = ts.isFunctionDeclaration(owner)
      ? owner.name?.text
      : ts.isVariableDeclaration(owner.parent) && ts.isIdentifier(owner.parent.name)
        ? owner.parent.name.text
        : undefined;
    if (component === undefined || !/^[A-Z]/.test(component) || owner.parameters[0] !== parameter)
      return;
    const prop = ts.isBindingElement(element)
      ? (element.propertyName ?? element.name).getText()
      : ts.isPropertyAccessExpression(identifier.parent) &&
          identifier.parent.expression === identifier
        ? identifier.parent.name.text
        : undefined;
    if (prop === undefined) return;
    const key = `${file}#${component}`;
    if (reach.propsOf?.key === key) {
      reach.propsOf.props.add(prop);
      return;
    }
    let defaulted = false;
    for (const call of callsOf(key)) {
      const passed = attribute(call.tag, prop);
      if (passed === undefined) defaulted = true;
      else if (passed.initializer !== undefined && !reach.seen.has(passed)) {
        reach.seen.add(passed);
        reachedWords(call.file, passed.initializer, reach);
      }
    }
    if (defaulted && ts.isBindingElement(element) && element.initializer !== undefined)
      reachedWords(file, element.initializer, reach);
  }
}

/** The tags in the forwarder `name`'s function that take its `sr`: a region (`data-sr={sr}`), or
 *  a call of another forwarder (`sr={sr}`). */
function forwardingTags(name: string): OpeningTag[] {
  const file = forwarders[name];
  const declaration = sourceOf(file).statements.find(
    (statement) => ts.isFunctionDeclaration(statement) && statement.name?.text === name
  );
  if (declaration === undefined) throw new Error(`${file}: no function ${name}`);
  const tags: OpeningTag[] = [];
  const visit = (node: ts.Node): void => {
    if (
      (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) &&
      (forwardsSr(node, "data-sr") ||
        (Object.hasOwn(forwarders, node.tagName.getText()) && forwardsSr(node, "sr")))
    )
      tags.push(node);
    ts.forEachChild(node, visit);
  };
  visit(declaration);
  return tags;
}

const drawnPropCache = new Map<string, Set<string>>();

/** The props of the forwarder `name` whose values the region it forwards `sr` to draws. */
function drawnProps(name: string): Set<string> {
  const cached = drawnPropCache.get(name);
  if (cached !== undefined) return cached;
  const props = new Set<string>();
  drawnPropCache.set(name, props);
  const file = forwarders[name];
  const reach = {
    words: new Set<string>(),
    seen: new Set<ts.Node>(),
    propsOf: { key: `${file}#${name}`, props },
  };
  for (const tag of forwardingTags(name))
    reachedWords(file, ts.isJsxOpeningElement(tag) ? tag.parent : tag, reach);
  return props;
}

/** `reached` (`path#Export.member…`) as far as its module holds it: the export, then each member
 *  of an object under it, up to the first that is none (a string's method); `undefined` where
 *  that is no words (a number, or a type). */
async function wordsNamed(reached: string): Promise<string | undefined> {
  const [path, chain] = reached.split("#");
  // The region's source names the module at run time.
  let value: unknown = await import(join(webSource, path));
  const kept: string[] = [];
  for (const part of chain.split(".")) {
    if (typeof value !== "object" || value === null || !Object.hasOwn(value, part)) break;
    value = (value as Record<string, unknown>)[part];
    kept.push(part);
  }
  const words =
    typeof value === "string" ||
    typeof value === "function" ||
    (typeof value === "object" && value !== null);
  return kept.length === 0 || !words ? undefined : `${path}#${kept.join(".")}`;
}

function sampleValue(name: string, where: string): string | number {
  if (!Object.hasOwn(sampleValues, name))
    throw new Error(`${where}: no sample value for {${name}}`);
  return sampleValues[name as keyof typeof sampleValues];
}

const codeAndQuote = /`([^`]+)`(?:: ("(?:[^"\\]|\\.)*"))?/g;
const reference = new RegExp(
  String.raw`^(${wordsModulePath})#([\w$]+(?:\.[\w$]+)*)(?:\(([\w, ]*)\))?$`
);
const srHeader =
  /^`((?:[\w-]+\/)*[\w-]+\.tsx)`(?: \(`[^`]+`\))? — role `(status|alert|output)` \(politeness `(?:polite|assertive)`\) — words from /;
// Words Dispatch or a host supplies at run time, such as a refusal's reason: no module holds them.
const supplied = /^supplied\(([\w, ]*)\)$/;

async function checkWords(body: string, id: string, line: number): Promise<void> {
  const where = `docs/accessibility.md:${line} [${id}]`;
  const references = [...body.matchAll(codeAndQuote)].filter(
    (match) => match[1].includes("#") || supplied.test(match[1])
  );
  if (id.startsWith("sr-")) {
    const header = srHeader.exec(body);
    if (
      header === null ||
      references.length === 0 ||
      body.slice(header[0].length) !== references.map(([pair]) => pair).join(" | ")
    ) {
      throw new Error(
        `${where}: give the file, role, politeness and words, with states separated by ' | '`
      );
    }
  }
  for (const [, name, quote] of references) {
    const context = `${where} ${name}`;
    const parsed = reference.exec(name);
    const runtime = supplied.exec(name);
    if ((parsed === null && runtime === null) || quote === undefined)
      throw new Error(
        `${context}: expected a words-module reference or supplied words followed by a double-quoted string`
      );
    const quoted = JSON.parse(quote) as string;
    const args = runtime === null ? parsed?.[3] : runtime[1];
    const argumentsInOrder =
      args === undefined || args === "" ? [] : args.split(",").map((argument) => argument.trim());
    const placeholders = [...quoted.matchAll(/\{([\w]+)\}/g)].map((match) => match[1]);
    if (runtime !== null || parsed === null) {
      expect(new Set(placeholders), context).toEqual(new Set(argumentsInOrder));
      continue;
    }
    const [, path, exportPath] = parsed;
    // The document selects the module at runtime.
    let actual: unknown = await import(join(webSource, path));
    for (const part of exportPath.split(".")) {
      if (typeof actual !== "object" || actual === null || !Object.hasOwn(actual, part)) {
        throw new Error(`${context}: no such export or member`);
      }
      actual = (actual as Record<string, unknown>)[part];
    }
    if (args === undefined) {
      expect(typeof actual, context).toBe("string");
      expect(actual, context).toBe(quoted);
      continue;
    }
    if (typeof actual !== "function") throw new Error(`${context}: expected a template function`);
    expect(new Set(placeholders), context).toEqual(new Set(argumentsInOrder));
    const expected = quoted.replace(/\{([\w]+)\}/g, (_, argument: string) =>
      String(sampleValue(argument, context))
    );
    expect(
      actual(...argumentsInOrder.map((argument) => sampleValue(argument, context))),
      context
    ).toBe(expected);
  }
}

test("docs/accessibility.md states WCAG 2.2 level AA and uses unique valid bracketed ids", () => {
  expect(document).toContain("WCAG 2.2 level AA");
  for (const { parsed, text, line } of contractLines) {
    expect(
      parsed,
      `docs/accessibility.md:${line}: malformed contract line: ${text}`
    ).not.toBeNull();
    const [, id, body] = parsed ?? [];
    if (id?.startsWith("focus-")) {
      expect(
        body,
        `docs/accessibility.md:${line}: give the context and focus order or destination`
      ).toMatch(/^\S.* — \S.*$/);
    }
    if (id?.startsWith("off-")) {
      expect(body, `docs/accessibility.md:${line}: describe the press and read offline`).toMatch(
        /^press offline: \S.*; read offline: \S.*$/
      );
    }
  }
  if (ids.size === 0) throw new Error(noIds);
  expect(ids.size, "docs/accessibility.md repeats a contract id").toBe(contractLines.length);
});

test("every live region in the area paths has a data-sr id in docs/accessibility.md, and no fixture leaks in", () => {
  for (const [area, paths] of Object.entries(areas))
    expect(filesInArea(area).sort(), area).toEqual([...paths].sort());
  const sites = areaSources().flatMap(regionsIn);
  const regions = sites.filter(({ prop }) => prop === "data-sr").length;
  if (regions === 0) throw new Error("UNKNOWN: the area paths contain no live regions");
  const seen = new Set<string>();
  const unbound: string[] = [];
  for (const { where, prop, id, forwards } of sites) {
    if (forwards) continue;
    if (id === undefined || !id.startsWith("sr-") || !ids.has(id)) {
      unbound.push(
        `${where}: ${prop}${id === undefined ? ' needs a literal "sr-…" id' : `="${id}" is not a documented sr id`}`
      );
    } else {
      seen.add(id);
    }
  }
  const unused = [...ids].filter((id) => id.startsWith("sr-") && !seen.has(id));
  if (unbound.length > 0 || unused.length > 0) {
    throw new Error(
      [
        `Found ${regions} live regions and ${sites.length - regions} primitive calls.`,
        ...unbound,
        ...unused.map((id) => `[${id}]: no JSX binding in the area paths`),
      ].join("\n")
    );
  }
});

test("each bound region's sr line names its file and role, and states every words-module export it reaches", async () => {
  const lines = new Map(
    contractLines.flatMap(({ line, notes, parsed }) =>
      parsed === null ? [] : [[parsed[1], { body: parsed[2], line, notes }] as const]
    )
  );
  const problems: string[] = [];
  let checked = 0;
  for (const site of areaSources().flatMap(regionsIn)) {
    const contract = site.id === undefined ? undefined : lines.get(site.id);
    const header = contract === undefined ? null : srHeader.exec(contract.body);
    if (site.forwards || contract === undefined || header === null) continue;
    checked += 1;
    const [, named, role] = header;
    const where = `${site.where} [${site.id}] (docs/accessibility.md:${contract.line})`;
    // A second site of an id stands in a note under its line.
    if (named !== site.file && !contract.notes.some((note) => note.includes(`\`${site.file}\``)))
      problems.push(`${where}: the line and its notes do not name ${site.file}`);
    const roles =
      site.prop === "data-sr" ? regionRoles(site.tag) : forwardedRoles(site.tag.tagName.getText());
    if (!roles.has(role))
      problems.push(
        `${where}: role \`${role}\`, where the site takes ${[...roles].join(" or ") || "no live role"}`
      );
    const stated = [...contract.body.matchAll(codeAndQuote)].flatMap(([, name]) =>
      name.includes("#") ? [name.replace(/\(.*$/, "")] : []
    );
    const reach = { words: new Set<string>(), seen: new Set<ts.Node>() };
    reachedWords(site.file, ts.isJsxOpeningElement(site.tag) ? site.tag.parent : site.tag, reach);
    const missing = new Set<string>();
    for (const word of reach.words) {
      const name = await wordsNamed(word);
      // A dynamic member (`WORDS[kind]`) is stated by any member of its object.
      if (name !== undefined && !stated.some((ref) => ref === name || ref.startsWith(`${name}.`)))
        missing.add(name);
    }
    for (const name of missing) problems.push(`${where}: the line does not state ${name}`);
  }
  if (checked === 0) throw new Error("UNKNOWN: no region is bound to an sr line");
  if (problems.length > 0) throw new Error(problems.join("\n"));
});

test("every quoted word or template in docs/accessibility.md matches its named words-module export", async () => {
  for (const { parsed, line } of contractLines) {
    if (parsed !== null) await checkWords(parsed[2], parsed[1], line);
  }
});

test("every required focus- and off- member is present", () => {
  const missing = required.filter((id) => !ids.has(id));
  if (missing.length > 0)
    throw new Error(`${ids.size === 0 ? `${noIds}\n` : ""}Missing ids: ${missing.join(", ")}`);
});

test(
  "every id in docs/accessibility.md appears in at least one listed chromium Playwright row",
  async () => {
    const rows = rowsOfListing(
      await listing(import.meta.url, "e2e/playwright.config.ts", {}, ["--project=chromium"])
    );
    if (ids.size === 0) throw new Error(noIds);
    const chromium = rows.filter((row) => row.project === "chromium");
    if (chromium.length === 0) throw new Error("UNKNOWN: Playwright listed no chromium rows");
    const missing = [...ids].filter((id) => !chromium.some((row) => row.title.includes(`[${id}]`)));
    expect(missing, "Contract ids with no listed chromium row").toEqual([]);
  },
  rowLimit("listing")
);
