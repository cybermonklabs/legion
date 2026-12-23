import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import {
  DISPATCH_READING_SURFACES,
  DISPATCH_WRITING_BOXES,
  type DispatchReadingSurface,
  type DispatchReadingSurfaceRow,
  type DispatchWritingBoxRow,
} from "@legion/contracts";
import * as ts from "typescript";

import { stripComments } from "../../__tests__/strip-comments";
import { pairField, pairSchema, TREE_HOLDERS, TREE_PAIRS } from "../../__tests__/tree-pairs";

const REPO_ROOT = join(import.meta.dir, "..", "..", "..", "..", "..", "..");

const SCANNED_ROOTS = ["packages/dispatch/web/src", "packages/proof-editor/src"];

const SHARED_FIELD = "packages/dispatch/web/src/features/conversation/MentionField.tsx";

const EDITOR_LIBRARY = "packages/proof-editor/src/lib.ts";

interface Construct {
  readonly name: string;
  readonly calls: readonly string[];
  readonly elements: readonly string[];
}

const EDITOR_MOUNT: Construct = {
  calls: ["createProofEditor", "constructProofEditor"],
  elements: ["ComposerPrimitive.Input"],
  name: "an editor mount",
};

const SHARED_FIELD_ELEMENTS: readonly string[] = ["MentionField", "MentionComposer"];

const WRITING_CONSTRUCTS: readonly Construct[] = [
  { calls: [], elements: ["textarea"], name: "a textarea element" },
  EDITOR_MOUNT,
  { calls: [], elements: SHARED_FIELD_ELEMENTS, name: "a mount of the shared field" },
];

interface ReadingConstruct {
  readonly name: string;
  readonly elements: readonly string[];
  readonly hooks: readonly string[];
}

const READING_CONSTRUCTS: readonly ReadingConstruct[] = [
  {
    elements: ["MarkdownBody", "MarkdownPreview", "PostBody", "PostPreview"],
    hooks: [],
    name: "a mount of the body or the preview renderer",
  },
  {
    elements: ["Unfurl", "UnfurlRead", "RefPreviewHost"],
    hooks: [],
    name: "a mount of the reference card",
  },
  {
    elements: ["PlainText"],
    hooks: ["usePlainHeadline", "useNodeLine"],
    name: "a mount of the plain-text projection",
  },
];

const READING_ELEMENTS = new Map(
  READING_CONSTRUCTS.flatMap((construct) =>
    construct.elements.map((element) => [element, construct] as const)
  )
);

const READING_HOOKS = new Map(
  READING_CONSTRUCTS.flatMap((construct) =>
    construct.hooks.map((hook) => [hook, construct] as const)
  )
);

const CONSTRUCT_TEXT_ATTRIBUTES: readonly string[] = ["body", "markdown", "referenceText"];

const SOURCE_TAKERS: ReadonlySet<string> = new Set([
  "MarkdownBody",
  "MarkdownPreview",
  "PlainText",
  "PostBody",
  "PostPreview",
  "Unfurl",
  "usePlainHeadline",
]);

const PLAIN_ATTRIBUTES: readonly string[] = ["alt", "aria-label", "label", "placeholder", "title"];

const UNDRAWN_ATTRIBUTES: readonly string[] = [
  "className",
  "defaultValue",
  "href",
  "htmlFor",
  "id",
  "key",
  "ref",
  "style",
  "to",
  "value",
];

const RAW_DRAW_ROOT = "packages/dispatch/web/src";

const READER_MODULES: readonly string[] = [
  "packages/dispatch/web/src/features/refs/MarkdownBody.tsx",
  "packages/dispatch/web/src/features/refs/MarkdownPreview.tsx",
  "packages/dispatch/web/src/features/refs/markdown-engine.ts",
  "packages/dispatch/web/src/features/refs/plain-text.tsx",
  "packages/dispatch/web/src/features/refs/tree-fragment.ts",
  "packages/dispatch/web/src/features/refs/head-refs.ts",
];

const API_CONTRACT = "packages/contracts/src/dispatch-api.generated.ts";

interface HandNamedText {
  readonly field: string;
  readonly what: string;
  readonly tree?: { readonly file: string; readonly written: string };
  readonly schemas?: readonly string[];
}

const HAND_NAMED_TEXTS: readonly HandNamedText[] = [
  {
    field: "ask_question",
    what: "The question a reply answers, as the reply's own event carries it. Its tree rides in the event's `trees` under its payload path, on every event list the page reads and on every live frame (`event_trees.go`), and the event line reads it from there (`eventProse`).",
    tree: {
      file: "packages/dispatch/web/src/features/activity/activity-model.ts",
      written: "payload.ask_question",
    },
  },
  {
    field: "heading",
    what: "A decision's heading: an ask's question, else the words of the first block of the decision's own content that holds any. The server sends no tree beside it; its tree is that block of the decision's `text_tree`, or the `text_tree` of an ask's entry, which holds the question (`decisionHeadingTree`). A risk's `heading` is another text, which its own schemas tree (`RiskRead.heading`).",
    schemas: ["Decision"],
    tree: {
      file: "packages/dispatch/web/src/features/issue/DecisionsPanel.tsx",
      written: "headingTree",
    },
  },
  {
    field: "negative_control",
    what: "A check's negative control, and a check result's: what its writer says would fail. The server sends no tree of it.",
  },
  {
    field: "quote",
    what: "An anchor's quote: the document's own text where a comment or an ask was left. The server sends no tree of it.",
  },
  {
    field: "summary",
    what: "A document version's summary: the line its writer gave the version. The server sends no tree of it.",
  },
];

interface DeletedReader {
  readonly what: string;
  readonly module?: string;
  readonly names: readonly string[];
}

const DELETED_READERS: readonly DeletedReader[] = [
  {
    module: "inbox/question-line",
    names: ["questionLine"],
    what: "the second reader of an ask's question line",
  },
  {
    names: ["composerReferences", "ComposerReference"],
    what: "the composer's own reader of a draft's references",
  },
  { module: "refs/ReferencePicker", names: [], what: "the Ctrl+K reference dialog" },
];

function collectSourceFiles(root: string): string[] {
  const files: string[] = [];
  const walk = (relative: string): void => {
    for (const entry of readdirSync(join(REPO_ROOT, relative), { withFileTypes: true })) {
      const child = `${relative}/${entry.name}`;
      if (entry.isDirectory()) {
        if (entry.name !== "__tests__") {
          walk(child);
        }
        continue;
      }
      const isSource = entry.name.endsWith(".ts") || entry.name.endsWith(".tsx");
      const isTest =
        entry.name.endsWith(".test.ts") ||
        entry.name.endsWith(".test.tsx") ||
        entry.name.endsWith(".coverage.ts") ||
        /-fixtures?\.tsx?$/u.test(entry.name);
      if (isSource && !isTest) {
        files.push(child);
      }
    }
  };
  walk(root);
  return files;
}

const SCANNED_FILES = SCANNED_ROOTS.flatMap(collectSourceFiles).sort();

const TEXT_BY_FILE = new Map(
  SCANNED_FILES.map((file) => [file, readFileSync(join(REPO_ROOT, file), "utf8")] as const)
);

function parseSource(file: string, source: string): ts.SourceFile {
  const kind = file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  return ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, kind);
}

const TREE_BY_FILE = new Map(
  SCANNED_FILES.map((file) => [file, parseSource(file, TEXT_BY_FILE.get(file) ?? "")] as const)
);

const LINES_BY_FILE = new Map(
  [...TEXT_BY_FILE].map(([file, text]) => [file, stripComments(text, file).split("\n")] as const)
);

function tagNameOf(tag: ts.JsxTagNameExpression): string {
  if (ts.isIdentifier(tag)) {
    return tag.text;
  }
  if (ts.isPropertyAccessExpression(tag)) {
    return `${tagNameOf(tag.expression)}.${tag.name.text}`;
  }
  if (ts.isJsxNamespacedName(tag)) {
    return `${tag.namespace.text}:${tag.name.text}`;
  }
  return "this";
}

function calleeNameOf(callee: ts.Expression): string | undefined {
  const at = uncast(callee);
  if (ts.isIdentifier(at)) {
    return at.text;
  }
  if (ts.isPropertyAccessExpression(at)) {
    return at.name.text;
  }
  if (ts.isElementAccessExpression(at)) {
    const key = uncast(at.argumentExpression);
    return ts.isStringLiteralLike(key) ? key.text : undefined;
  }
  return undefined;
}

function constructSitesOf(tree: ts.SourceFile, constructs: readonly Construct[]): Site[] {
  const file = tree.fileName;
  const sites = new Map<string, Site>();
  const add = (construct: Construct, position: number): void => {
    const at = `${file}:${tree.getLineAndCharacterOfPosition(position).line + 1}`;
    sites.set(`${at} ${construct.name}`, { at, construct: construct.name, file });
  };
  const openings = constructs.map((construct) =>
    construct.elements.length === 0
      ? undefined
      : new RegExp(
          construct.elements
            .map((element) => `<${element.replace(/[\\^$.*+?()[\]{}|]/g, "\\$&")}\\b`)
            .join("|"),
          "g"
        )
  );
  const visit = (node: ts.Node): void => {
    const tag =
      ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)
        ? tagNameOf(node.tagName)
        : undefined;
    const callee =
      ts.isCallExpression(node) || ts.isNewExpression(node)
        ? calleeNameOf(node.expression)
        : undefined;
    const written =
      ts.isStringLiteralLike(node) || ts.isTemplateLiteralToken(node)
        ? node.getText(tree)
        : undefined;
    constructs.forEach((construct, index) => {
      const isIt =
        (tag !== undefined &&
          construct.elements.some(
            (element) =>
              tag === element || (tag.startsWith(element) && /^\W/u.test(tag.slice(element.length)))
          )) ||
        (callee !== undefined && construct.calls.includes(callee));
      if (isIt) {
        add(construct, node.getStart(tree));
      }
      const opening = openings[index];
      if (written !== undefined && opening !== undefined) {
        for (const match of written.matchAll(opening)) {
          add(construct, node.getStart(tree) + (match.index ?? 0));
        }
      }
    });
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return [...sites.values()];
}

function holdsAny(file: string, constructs: readonly Construct[]): boolean {
  const tree = TREE_BY_FILE.get(file);
  return tree !== undefined && constructSitesOf(tree, constructs).length > 0;
}

function writesWord(file: string, word: string): boolean {
  return TEXT_BY_FILE.get(file)?.includes(word) === true;
}

interface Picks {
  readonly mounts: ReadonlySet<string>;
  readonly calls: ReadonlySet<string>;
}

function writingBoxCall(node: ts.Node | undefined): string | undefined {
  if (
    node === undefined ||
    !ts.isCallExpression(node) ||
    !ts.isIdentifier(node.expression) ||
    node.expression.text !== "dispatchWritingBox"
  ) {
    return undefined;
  }
  const [box] = node.arguments;
  return box !== undefined && ts.isStringLiteral(box) ? box.text : undefined;
}

function picksOf(file: string, source: string): Picks {
  const tree = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  const calls = new Set<string>();
  const held = new Map<string, string>();
  const mounts: ts.JsxOpeningLikeElement[] = [];
  const visit = (node: ts.Node): void => {
    const call = writingBoxCall(node);
    if (call !== undefined) {
      calls.add(call);
    }
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      (ts.getCombinedNodeFlags(node) & ts.NodeFlags.Const) !== 0
    ) {
      const box = writingBoxCall(node.initializer);
      if (box !== undefined) {
        held.set(node.name.text, box);
      }
    }
    if (
      (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) &&
      SHARED_FIELD_ELEMENTS.includes(node.tagName.getText(tree))
    ) {
      mounts.push(node);
    }
    ts.forEachChild(node, visit);
  };
  visit(tree);
  const picked = new Set<string>();
  for (const mount of mounts) {
    for (const attribute of mount.attributes.properties) {
      if (!ts.isJsxAttribute(attribute) || attribute.initializer === undefined) {
        continue;
      }
      const name = attribute.name.getText(tree);
      const value = attribute.initializer;
      let box: string | undefined;
      if (name === "box" && ts.isStringLiteral(value)) {
        box = value.text;
      } else if (name === "writing" && ts.isJsxExpression(value)) {
        const { expression } = value;
        box =
          expression !== undefined && ts.isIdentifier(expression)
            ? held.get(expression.text)
            : writingBoxCall(expression);
      }
      if (box !== undefined) {
        picked.add(box);
      }
    }
  }
  return { calls, mounts: picked };
}

const PICKS_BY_FILE = new Map<string, Picks>();

function picksBox(file: string, box: string, editor: boolean): boolean {
  let picks = PICKS_BY_FILE.get(file);
  if (picks === undefined) {
    picks = picksOf(file, TEXT_BY_FILE.get(file) ?? "");
    PICKS_BY_FILE.set(file, picks);
  }
  return picks.mounts.has(box) || (editor && picks.calls.has(box));
}

interface Site {
  readonly at: string;
  readonly construct: string;
  readonly file: string;
}

const WRITING_SITES = [...TREE_BY_FILE.values()]
  .filter((tree) => tree.fileName !== SHARED_FIELD && tree.fileName !== EDITOR_LIBRARY)
  .flatMap((tree) => constructSitesOf(tree, WRITING_CONSTRUCTS));

const WRITING_FILES = new Set(DISPATCH_WRITING_BOXES.flatMap((row) => row.files));

function lineOf(tree: ts.SourceFile, node: ts.Node): number {
  return tree.getLineAndCharacterOfPosition(node.getStart(tree)).line + 1;
}

interface Mount {
  readonly at: string;
  readonly construct: string;
  readonly file: string;
  readonly sourced: boolean | undefined;
  readonly surface: string | undefined;
}

function handsRecord(value: ts.Expression | undefined): boolean {
  return value !== undefined && !(ts.isIdentifier(value) && value.text === "undefined");
}

function elementSource(element: ts.JsxOpeningLikeElement, tree: ts.SourceFile): boolean {
  return element.attributes.properties.some((property) => {
    if (ts.isJsxSpreadAttribute(property)) {
      return true;
    }
    if (!ts.isJsxAttribute(property) || property.name.getText(tree) !== "source") {
      return false;
    }
    const value = property.initializer;
    return handsRecord(value !== undefined && ts.isJsxExpression(value) ? value.expression : value);
  });
}

function hookSource(call: ts.CallExpression): boolean {
  const options = call.arguments[call.arguments.length - 1];
  if (call.arguments.length < 3 || options === undefined) {
    return false;
  }
  if (!ts.isObjectLiteralExpression(options)) {
    return true;
  }
  return options.properties.some((property) => {
    if (ts.isSpreadAssignment(property)) {
      return true;
    }
    if (property.name === undefined || !ts.isIdentifier(property.name)) {
      return false;
    }
    if (property.name.text !== "source") {
      return false;
    }
    return ts.isShorthandPropertyAssignment(property)
      ? true
      : ts.isPropertyAssignment(property) && handsRecord(property.initializer);
  });
}

const HANDED_ON = Symbol("handed on");

function surfaceOf(value: ts.Expression | undefined): string | typeof HANDED_ON | undefined {
  if (value === undefined) {
    return undefined;
  }
  if (ts.isStringLiteral(value) || ts.isNoSubstitutionTemplateLiteral(value)) {
    return value.text;
  }
  return ts.isIdentifier(value) && value.text === "surface" ? HANDED_ON : undefined;
}

function elementSurface(
  element: ts.JsxOpeningLikeElement,
  tree: ts.SourceFile
): string | typeof HANDED_ON | undefined {
  const attribute = element.attributes.properties.find(
    (property): property is ts.JsxAttribute =>
      ts.isJsxAttribute(property) && property.name.getText(tree) === "surface"
  );
  const value = attribute?.initializer;
  return surfaceOf(value !== undefined && ts.isJsxExpression(value) ? value.expression : value);
}

function hookSurface(call: ts.CallExpression): string | typeof HANDED_ON | undefined {
  const options = call.arguments[call.arguments.length - 1];
  if (options === undefined || !ts.isObjectLiteralExpression(options)) {
    return undefined;
  }
  for (const property of options.properties) {
    if (property.name === undefined || !ts.isIdentifier(property.name)) {
      continue;
    }
    if (property.name.text !== "surface") {
      continue;
    }
    if (ts.isShorthandPropertyAssignment(property)) {
      return HANDED_ON;
    }
    return ts.isPropertyAssignment(property) ? surfaceOf(property.initializer) : undefined;
  }
  return undefined;
}

function functionNameOf(node: ts.Node): string | undefined {
  for (let at: ts.Node | undefined = node.parent; at !== undefined; at = at.parent) {
    if (ts.isFunctionDeclaration(at)) {
      return at.name?.text;
    }
    if (
      (ts.isArrowFunction(at) || ts.isFunctionExpression(at)) &&
      ts.isVariableDeclaration(at.parent) &&
      ts.isIdentifier(at.parent.name)
    ) {
      return at.parent.name.text;
    }
  }
  return undefined;
}

function mountsOf(tree: ts.SourceFile): Mount[] {
  const file = tree.fileName;
  const mounts: Mount[] = [];
  const visit = (node: ts.Node): void => {
    let construct: ReadingConstruct | undefined;
    let surface: string | typeof HANDED_ON | undefined;
    let sourced: boolean | undefined;
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const tag = node.tagName.getText(tree);
      construct = READING_ELEMENTS.get(tag);
      surface = construct === undefined ? undefined : elementSurface(node, tree);
      sourced = SOURCE_TAKERS.has(tag) ? elementSource(node, tree) : undefined;
    } else if (ts.isCallExpression(node) && ts.isIdentifier(node.expression)) {
      construct = READING_HOOKS.get(node.expression.text);
      surface = construct === undefined ? undefined : hookSurface(node);
      sourced = SOURCE_TAKERS.has(node.expression.text) ? hookSource(node) : undefined;
    }
    if (construct !== undefined) {
      const name = functionNameOf(node) ?? "";
      const handedOn =
        surface === HANDED_ON && (READING_ELEMENTS.has(name) || READING_HOOKS.has(name));
      if (!handedOn) {
        mounts.push({
          at: `${file}:${lineOf(tree, node)}`,
          construct: construct.name,
          file,
          sourced,
          surface: typeof surface === "string" ? surface : undefined,
        });
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return mounts;
}

const MOUNTS = [...TREE_BY_FILE.values()].flatMap(mountsOf);

function mountComplaint(mount: Mount): string {
  if (mount.surface === undefined) {
    return `${mount.at}: ${mount.construct} names no row of DISPATCH_READING_SURFACES in its surface`;
  }
  const row = DISPATCH_READING_SURFACES.find((candidate) => candidate.surface === mount.surface);
  if (row === undefined) {
    return `${mount.at}: ${mount.construct} names ${mount.surface}, which is no row of DISPATCH_READING_SURFACES`;
  }
  return row.files.includes(mount.file)
    ? mount.at
    : `${mount.at}: ${mount.construct} names ${mount.surface}, whose row does not name ${mount.file}`;
}

function sourceComplaint(mount: Mount): string {
  if (mount.sourced !== false || !rowTakesSource(mount.surface)) {
    return mount.at;
  }
  return `${mount.at}: ${mount.construct} draws ${mount.surface}, whose text is a record, and hands it no source`;
}

function rowTakesSource(surface: string | undefined): boolean {
  const row = DISPATCH_READING_SURFACES.find((candidate) => candidate.surface === surface);
  return row?.record === true && row.cannotCarry?.forms.includes("question-id") !== true;
}

interface SourceForward {
  readonly component: string;
  readonly ref: PropRef;
  readonly surface: string;
}

function forwardedSourceComplaints(trees: readonly ts.SourceFile[]): string[] {
  const forwards: SourceForward[] = [];
  const known = new Set<string>();
  const learn = (node: ts.Node, value: ts.Expression | undefined, surface: string): boolean => {
    const component = componentOf(node);
    if (value === undefined || component === undefined) {
      return false;
    }
    let added = false;
    for (const ref of propsHanded(value, component)) {
      const key = `${component.name}.${ref.prop}.${ref.member ?? ""}`;
      if (!known.has(key)) {
        known.add(key);
        forwards.push({ component: component.name, ref, surface });
        added = true;
      }
    }
    return added;
  };
  const elementsOf = (tree: ts.SourceFile): ts.JsxOpeningLikeElement[] => {
    const elements: ts.JsxOpeningLikeElement[] = [];
    const visit = (node: ts.Node): void => {
      if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
        elements.push(node);
      }
      ts.forEachChild(node, visit);
    };
    visit(tree);
    return elements;
  };
  const elements = trees.flatMap((tree) => elementsOf(tree).map((node) => ({ node, tree })));
  for (const { node, tree } of elements) {
    const surface = elementSurface(node, tree);
    if (
      SOURCE_TAKERS.has(node.tagName.getText(tree)) &&
      typeof surface === "string" &&
      rowTakesSource(surface)
    ) {
      learn(node, attributesOf(node, tree).values.get("source"), surface);
    }
  }
  for (let added = true; added; ) {
    added = false;
    for (const { node, tree } of elements) {
      for (const forward of forwards.filter(
        (each) => each.component === node.tagName.getText(tree)
      )) {
        added =
          learn(node, attributesOf(node, tree).values.get(forward.ref.prop), forward.surface) ||
          added;
      }
    }
  }
  const complaints: string[] = [];
  for (const { node, tree } of elements) {
    const tag = node.tagName.getText(tree);
    for (const forward of forwards.filter((each) => each.component === tag)) {
      const at = `${tree.fileName}:${lineOf(tree, node)}`;
      const handed = handedAt(attributesOf(node, tree), forward.ref);
      complaints.push(
        handed.some((each) => each.kind !== "none")
          ? at
          : `${at}: ${tag} hands its ${forward.ref.prop} on as the source of ${forward.surface}, whose text is a record, and is mounted here with none`
      );
    }
  }
  return complaints;
}

interface ContractTexts {
  readonly pairs: readonly string[];
  readonly declared: ReadonlyMap<string, ReadonlySet<string>>;
  readonly holders: ReadonlyMap<string, ReadonlySet<string>>;
}

function schemasNamed(type: ts.TypeNode, contract: ts.SourceFile): string[] {
  if (ts.isTypeLiteralNode(type)) return [];
  if (ts.isIndexedAccessTypeNode(type)) {
    const schema = /^components\["schemas"\]\["(\w+)"\]$/.exec(type.getText(contract))?.[1];
    return schema === undefined ? [] : [schema];
  }
  const named: string[] = [];
  ts.forEachChild(type, (child) => {
    if (ts.isTypeNode(child)) named.push(...schemasNamed(child, contract));
  });
  return named;
}

function readContract(): ContractTexts {
  const source = readFileSync(join(REPO_ROOT, API_CONTRACT), "utf8");
  const contract = parseSource(API_CONTRACT, source);
  const pairs = new Set<string>();
  const declared = new Map<string, ReadonlySet<string>>();
  const bySchema = new Map<string, string[]>();
  const properties: [string, string[]][] = [];
  const visit = (node: ts.Node, inSchemas: boolean): void => {
    if (ts.isTypeLiteralNode(node) || ts.isInterfaceDeclaration(node)) {
      const names = new Set(
        node.members.flatMap((member) =>
          member.name !== undefined &&
          (ts.isIdentifier(member.name) || ts.isStringLiteral(member.name))
            ? [member.name.text]
            : []
        )
      );
      const stored = [...names].filter(
        (name) => names.has(`${name}_tree`) || names.has(`${name}_trees`)
      );
      const owner = node.parent;
      if (
        ts.isPropertySignature(owner) &&
        (ts.isIdentifier(owner.name) || ts.isStringLiteral(owner.name))
      ) {
        declared.set(owner.name.text, names);
        for (const field of stored) {
          pairs.add(`${owner.name.text}.${field}`);
        }
        if (stored.length > 0) {
          bySchema.set(owner.name.text, stored);
        }
      }
    }
    let inside = inSchemas;
    if (
      ts.isPropertySignature(node) &&
      node.type !== undefined &&
      (ts.isIdentifier(node.name) || ts.isStringLiteral(node.name))
    ) {
      if (inSchemas) {
        properties.push([node.name.text, schemasNamed(node.type, contract)]);
      }
      inside ||=
        node.name.text === "schemas" &&
        ts.isInterfaceDeclaration(node.parent) &&
        node.parent.name.text === "components";
    }
    ts.forEachChild(node, (child) => visit(child, inside));
  };
  visit(contract, false);
  const holders = new Map<string, Set<string>>();
  for (const [name, schemas] of properties) {
    for (const schema of schemas) {
      for (const field of bySchema.get(schema) ?? []) {
        holders.set(field, (holders.get(field) ?? new Set<string>()).add(name));
      }
    }
  }
  return { declared, holders, pairs: [...pairs].sort() };
}

const CONTRACT_TEXTS = readContract();

const STORED_PROSE_FIELDS = new Set([
  ...TREE_PAIRS.map(pairField),
  ...HAND_NAMED_TEXTS.map((text) => text.field),
]);

const HELD_FIELDS: readonly string[] = Object.keys(TREE_HOLDERS);

const HELD_FIELD_HOLDERS = new Set(
  HELD_FIELDS.flatMap((field) => [...(CONTRACT_TEXTS.holders.get(field) ?? [])])
);

const MAPPING_METHODS: readonly string[] = ["flatMap", "map"];

const TEXT_METHODS: readonly string[] = [
  "filter",
  "join",
  "replace",
  "replaceAll",
  "slice",
  "substring",
  "trim",
  "trimEnd",
  "trimStart",
];

interface RawDraw {
  readonly at: string;
  readonly attributeLine: number | undefined;
  readonly field: string;
  readonly file: string;
  readonly line: number;
  readonly pattern: string;
  readonly written: string;
}

function drawLabel(draw: RawDraw): string {
  return `${draw.at} ${draw.field} ${draw.pattern}`;
}

function drawnLeaves(expression: ts.Expression): ts.Expression[] {
  if (ts.isArrayLiteralExpression(expression)) {
    return expression.elements.flatMap(drawnLeaves);
  }
  if (isCast(expression)) {
    return drawnLeaves(expression.expression);
  }
  if (ts.isConditionalExpression(expression)) {
    return [...drawnLeaves(expression.whenTrue), ...drawnLeaves(expression.whenFalse)];
  }
  if (ts.isBinaryExpression(expression)) {
    const operator = expression.operatorToken.kind;
    if (
      operator === ts.SyntaxKind.QuestionQuestionToken ||
      operator === ts.SyntaxKind.BarBarToken ||
      operator === ts.SyntaxKind.PlusToken
    ) {
      return [...drawnLeaves(expression.left), ...drawnLeaves(expression.right)];
    }
    if (operator === ts.SyntaxKind.AmpersandAmpersandToken) {
      return drawnLeaves(expression.right);
    }
  }
  if (
    ts.isCallExpression(expression) &&
    ts.isPropertyAccessExpression(expression.expression) &&
    TEXT_METHODS.includes(expression.expression.name.text)
  ) {
    return drawnLeaves(expression.expression.expression);
  }
  return [expression];
}

const PROJECTED = Symbol("projected");

interface Through {
  readonly through: string;
}

interface Props {
  readonly props: string;
}

interface ProseRecord {
  readonly record: string;
}

type Held = string | typeof PROJECTED | Through | Props | ProseRecord;

const PROSE_RECORDS: ReadonlyMap<string, readonly string[]> = new Map([
  ["FocusedNode", ["text", "tree"]],
  ["NodeChip", ["reading.tree"]],
  ["ParentLine", ["text", "tree"]],
  ["TreeNode", ["text", "tree"]],
]);

function recordOf(type: ts.TypeNode | undefined): string | undefined {
  if (type === undefined) return undefined;
  if (ts.isTypeReferenceNode(type) && ts.isIdentifier(type.typeName)) {
    return PROSE_RECORDS.has(type.typeName.text) ? type.typeName.text : undefined;
  }
  return undefined;
}

function declaredRecord(parameter: ts.ParameterDeclaration, prop: string): string | undefined {
  const literal = parameter.type;
  if (literal === undefined || !ts.isTypeLiteralNode(literal)) return undefined;
  const member = literal.members.find(
    (one): one is ts.PropertySignature =>
      ts.isPropertySignature(one) &&
      (ts.isIdentifier(one.name) || ts.isStringLiteral(one.name)) &&
      one.name.text === prop
  );
  return recordOf(member?.type);
}

function isProjection(expression: ts.Expression): boolean {
  return (
    ts.isCallExpression(expression) &&
    ts.isIdentifier(expression.expression) &&
    READING_HOOKS.has(expression.expression.text)
  );
}

function boundNames(name: ts.BindingName): string[] {
  if (ts.isIdentifier(name)) {
    return [name.text];
  }
  return name.elements.flatMap((element) =>
    ts.isBindingElement(element) ? boundNames(element.name) : []
  );
}

function bindingRoot(element: ts.BindingElement): ts.Node {
  let at: ts.Node = element.parent;
  while (ts.isObjectBindingPattern(at) || ts.isArrayBindingPattern(at) || ts.isBindingElement(at)) {
    at = at.parent;
  }
  return at;
}

function scopeOf(node: ts.Node): ts.Node {
  let at: ts.Node = node.parent;
  while (!ts.isFunctionLike(at) && !ts.isSourceFile(at)) {
    at = at.parent;
  }
  return at;
}

function handedToConstruct(node: ts.Node, tree: ts.SourceFile): boolean {
  let child = node;
  let at: ts.Node | undefined = node.parent;
  while (at !== undefined) {
    if (ts.isCallExpression(at) && at.expression !== child && isProjection(at)) {
      return true;
    }
    if (
      ts.isJsxAttribute(at) &&
      CONSTRUCT_TEXT_ATTRIBUTES.includes(at.name.getText(tree)) &&
      READING_ELEMENTS.has(at.parent.parent.tagName.getText(tree))
    ) {
      return true;
    }
    child = at;
    at = at.parent;
  }
  return false;
}

interface MemberChain {
  readonly path: readonly (string | undefined)[];
  readonly root: ts.Identifier | undefined;
}

function memberChain(expression: ts.Expression): MemberChain {
  const path: (string | undefined)[] = [];
  let at = uncast(expression);
  for (;;) {
    if (ts.isPropertyAccessExpression(at)) {
      path.unshift(at.name.text);
    } else if (ts.isElementAccessExpression(at)) {
      const key = uncast(at.argumentExpression);
      path.unshift(ts.isStringLiteral(key) || ts.isNumericLiteral(key) ? key.text : undefined);
    } else {
      break;
    }
    at = uncast(at.expression);
  }
  return { path, root: ts.isIdentifier(at) ? at : undefined };
}

function importsOf(tree: ts.SourceFile): Map<string, string> {
  const names = new Map<string, string>();
  for (const statement of tree.statements) {
    if (!ts.isImportDeclaration(statement) || !ts.isStringLiteral(statement.moduleSpecifier)) {
      continue;
    }
    const bindings = statement.importClause?.namedBindings;
    if (bindings !== undefined && ts.isNamedImports(bindings)) {
      for (const element of bindings.elements) {
        names.set(element.name.text, statement.moduleSpecifier.text);
      }
    }
  }
  return names;
}

type Cast =
  | ts.AsExpression
  | ts.NonNullExpression
  | ts.ParenthesizedExpression
  | ts.SatisfiesExpression
  | ts.TypeAssertion;

function isCast(node: ts.Node): node is Cast {
  return (
    ts.isAsExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isParenthesizedExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isTypeAssertionExpression(node)
  );
}

function uncast(expression: ts.Expression): ts.Expression {
  let value = expression;
  while (isCast(value)) {
    value = value.expression;
  }
  return value;
}

function wordTablesOf(tree: ts.SourceFile): ReadonlyMap<string, ts.ObjectLiteralExpression> {
  const below = namesBoundBelowTop(tree);
  const written = writtenNames(tree);
  const literals = new Map<string, ts.ObjectLiteralExpression>();
  for (const statement of tree.statements) {
    if (
      !ts.isVariableStatement(statement) ||
      (statement.declarationList.flags & ts.NodeFlags.Const) === 0
    ) {
      continue;
    }
    for (const declaration of statement.declarationList.declarations) {
      const value =
        declaration.initializer === undefined ? undefined : uncast(declaration.initializer);
      const name = ts.isIdentifier(declaration.name) ? declaration.name.text : undefined;
      if (
        value !== undefined &&
        ts.isObjectLiteralExpression(value) &&
        name !== undefined &&
        !below.has(name) &&
        !written.has(name)
      ) {
        literals.set(name, value);
      }
    }
  }
  const whole = namesUsedWhole(tree, literals);
  return new Map([...literals].filter(([name]) => !whole.has(name)));
}

function namesBoundBelowTop(tree: ts.SourceFile): ReadonlySet<string> {
  const names = new Set<string>();
  const below = (node: ts.Node): void => {
    if (ts.isVariableDeclaration(node) || ts.isParameter(node)) {
      for (const name of boundNames(node.name)) names.add(name);
    } else if (
      (ts.isFunctionDeclaration(node) ||
        ts.isFunctionExpression(node) ||
        ts.isClassDeclaration(node) ||
        ts.isClassExpression(node)) &&
      node.name !== undefined
    ) {
      names.add(node.name.text);
    }
    ts.forEachChild(node, below);
  };
  for (const statement of tree.statements) {
    if (ts.isVariableStatement(statement)) {
      for (const declaration of statement.declarationList.declarations) {
        if (declaration.initializer !== undefined) below(declaration.initializer);
      }
    } else if (ts.isFunctionDeclaration(statement) || ts.isClassDeclaration(statement)) {
      ts.forEachChild(statement, (child) => {
        if (child !== statement.name) below(child);
      });
    } else {
      below(statement);
    }
  }
  return names;
}

function patternTargets(target: ts.Expression): ts.Expression[] {
  if (ts.isObjectLiteralExpression(target)) {
    return target.properties.flatMap((property): ts.Expression[] => {
      if (ts.isPropertyAssignment(property)) return patternTargets(property.initializer);
      if (ts.isShorthandPropertyAssignment(property)) return [property.name];
      if (ts.isSpreadAssignment(property)) return patternTargets(property.expression);
      return [];
    });
  }
  if (ts.isArrayLiteralExpression(target)) {
    return target.elements.flatMap((element) =>
      patternTargets(ts.isSpreadElement(element) ? element.expression : element)
    );
  }
  if (ts.isBinaryExpression(target) && target.operatorToken.kind === ts.SyntaxKind.EqualsToken) {
    return patternTargets(target.left);
  }
  return [target];
}

function writtenNames(tree: ts.SourceFile): ReadonlySet<string> {
  const names = new Set<string>();
  const write = (target: ts.Expression): void => {
    const root = memberChain(target).root;
    if (root !== undefined) names.add(root.text);
  };
  const visit = (node: ts.Node): void => {
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
      node.operatorToken.kind <= ts.SyntaxKind.LastAssignment
    ) {
      for (const target of patternTargets(node.left)) write(target);
    } else if (ts.isForInStatement(node) || ts.isForOfStatement(node)) {
      const target = node.initializer;
      if (!ts.isVariableDeclarationList(target)) {
        for (const each of patternTargets(target)) write(each);
      }
    } else if (
      (ts.isPrefixUnaryExpression(node) || ts.isPostfixUnaryExpression(node)) &&
      (node.operator === ts.SyntaxKind.PlusPlusToken ||
        node.operator === ts.SyntaxKind.MinusMinusToken)
    ) {
      write(node.operand);
    } else if (ts.isDeleteExpression(node)) {
      write(node.expression);
    }
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return names;
}

function namesUsedWhole(
  tree: ts.SourceFile,
  literals: ReadonlyMap<string, ts.ObjectLiteralExpression>
): ReadonlySet<string> {
  const names = new Set<string>();
  const visit = (node: ts.Node): void => {
    if (ts.isTypeNode(node)) return;
    if (ts.isIdentifier(node) && !namesNoValue(node)) {
      const read = memberReadOf(node);
      if (read === undefined || (passesOn(read) && !readsWordTable(memberChain(read), literals))) {
        names.add(node.text);
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return names;
}

function namesNoValue(name: ts.Identifier): boolean {
  const parent = name.parent;
  if (ts.isShorthandPropertyAssignment(parent)) return false;
  if (ts.isExportSpecifier(parent)) return (parent.propertyName ?? parent.name) !== name;
  if (ts.isBindingElement(parent) && parent.propertyName === name) return true;
  if (ts.isLabeledStatement(parent) || ts.isBreakOrContinueStatement(parent)) return true;
  return "name" in parent && parent.name === name;
}

function memberReadOf(name: ts.Identifier): ts.Expression | undefined {
  let at: ts.Node = name;
  let read: ts.Expression | undefined;
  for (;;) {
    const parent = at.parent;
    if (
      (ts.isPropertyAccessExpression(parent) || ts.isElementAccessExpression(parent)) &&
      parent.expression === at
    ) {
      read = parent;
    } else if (!isCast(parent)) {
      return read;
    }
    at = parent;
  }
}

function passesOn(value: ts.Expression): boolean {
  let at: ts.Node = value;
  for (;;) {
    const parent = at.parent;
    const binary = ts.isBinaryExpression(parent) ? parent : undefined;
    const operator = binary?.operatorToken.kind;
    const answers =
      isCast(parent) ||
      ts.isAwaitExpression(parent) ||
      (ts.isConditionalExpression(parent) && parent.condition !== at) ||
      operator === ts.SyntaxKind.QuestionQuestionToken ||
      operator === ts.SyntaxKind.BarBarToken ||
      (operator === ts.SyntaxKind.AmpersandAmpersandToken && binary?.right === at) ||
      (operator === ts.SyntaxKind.CommaToken && binary?.right === at);
    if (!answers) break;
    at = parent;
  }
  const holder = at.parent;
  if (ts.isCallExpression(holder) || ts.isNewExpression(holder)) {
    return holder.arguments?.some((argument) => argument === at) === true;
  }
  if (
    ts.isVariableDeclaration(holder) ||
    ts.isParameter(holder) ||
    ts.isBindingElement(holder) ||
    ts.isPropertyDeclaration(holder) ||
    ts.isPropertyAssignment(holder)
  ) {
    return holder.initializer === at;
  }
  if (ts.isBinaryExpression(holder)) {
    const operator = holder.operatorToken.kind;
    return (
      holder.right === at &&
      (operator === ts.SyntaxKind.EqualsToken ||
        operator === ts.SyntaxKind.AmpersandAmpersandEqualsToken ||
        operator === ts.SyntaxKind.BarBarEqualsToken ||
        operator === ts.SyntaxKind.QuestionQuestionEqualsToken)
    );
  }
  if (ts.isArrowFunction(holder)) return holder.body === at;
  if (ts.isJsxExpression(holder)) {
    const owner = holder.parent;
    return (
      ts.isJsxAttribute(owner) ||
      (ts.isJsxElement(owner) && !/^[a-z]/.test(owner.openingElement.tagName.getText()))
    );
  }
  if (ts.isTemplateSpan(holder)) {
    const template = holder.parent;
    return ts.isTaggedTemplateExpression(template.parent) && template.parent.template === template;
  }
  if (ts.isForOfStatement(holder)) return holder.expression === at;
  return (
    ts.isReturnStatement(holder) ||
    ts.isExportAssignment(holder) ||
    ts.isYieldExpression(holder) ||
    ts.isSpreadElement(holder) ||
    ts.isSpreadAssignment(holder) ||
    ts.isJsxSpreadAttribute(holder) ||
    ts.isArrayLiteralExpression(holder)
  );
}

function memberKey(name: ts.PropertyName): string | undefined {
  if (ts.isIdentifier(name) || ts.isStringLiteral(name) || ts.isNumericLiteral(name)) {
    return name.text;
  }
  return undefined;
}

function readsWordTable(
  chain: MemberChain,
  tables: ReadonlyMap<string, ts.ObjectLiteralExpression>
): boolean {
  const { path, root } = chain;
  const table = root === undefined ? undefined : tables.get(root.text);
  if (table === undefined) return false;
  let values: ts.Expression[] = [table];
  for (const key of path) {
    const next: ts.Expression[] = [];
    for (const value of values) {
      const object = uncast(value);
      if (!ts.isObjectLiteralExpression(object)) return false;
      for (const member of object.properties) {
        const named = member.name === undefined ? undefined : memberKey(member.name);
        if (key !== undefined && named !== undefined && named !== key) continue;
        if (!ts.isPropertyAssignment(member) || named === undefined) return false;
        next.push(member.initializer);
      }
    }
    if (next.length === 0) return false;
    values = next;
  }
  return values.every((value) => {
    const words = uncast(value);
    return ts.isStringLiteral(words) || ts.isNoSubstitutionTemplateLiteral(words);
  });
}

function ownerName(parameter: ts.ParameterDeclaration): string | undefined {
  const owner = parameter.parent;
  if (ts.isFunctionDeclaration(owner)) {
    return owner.name?.text;
  }
  const holder = owner.parent;
  return holder !== undefined && ts.isVariableDeclaration(holder) && ts.isIdentifier(holder.name)
    ? holder.name.text
    : undefined;
}

interface ProseAnswer {
  readonly field: string;
  readonly file: string;
}

function memoAnswers(expression: ts.Expression): ts.Expression[] {
  if (
    !ts.isCallExpression(expression) ||
    !ts.isIdentifier(expression.expression) ||
    expression.expression.text !== "useMemo"
  ) {
    return [];
  }
  const [factory] = expression.arguments;
  if (factory === undefined || !(ts.isArrowFunction(factory) || ts.isFunctionExpression(factory))) {
    return [];
  }
  if (!ts.isBlock(factory.body)) {
    return [factory.body];
  }
  const returned: ts.Expression[] = [];
  const visit = (node: ts.Node): void => {
    if (ts.isReturnStatement(node) && node.expression !== undefined) {
      returned.push(node.expression);
    } else if (!ts.isFunctionLike(node)) {
      ts.forEachChild(node, visit);
    }
  };
  visit(factory.body);
  return returned;
}

function proseAnswersOf(trees: readonly ts.SourceFile[]): Map<string, ProseAnswer> {
  const answers = new Map<string, ProseAnswer>();
  const answered = (
    expression: ts.Expression,
    locals: ReadonlyMap<string, string>
  ): string | undefined =>
    [...drawnLeaves(expression), ...memoAnswers(expression).flatMap(drawnLeaves)]
      .flatMap((leaf) => {
        if (ts.isPropertyAccessExpression(leaf)) {
          return [leaf.name.text];
        }
        const local = ts.isIdentifier(leaf) ? locals.get(leaf.text) : undefined;
        return local === undefined ? [] : [local];
      })
      .find((field) => STORED_PROSE_FIELDS.has(field) && !HELD_FIELDS.includes(field));
  for (const tree of trees) {
    const answer = (owner: string | undefined, field: string | undefined): void => {
      if (owner !== undefined && field !== undefined) {
        answers.set(owner, { field, file: tree.fileName });
      }
    };
    const visit = (node: ts.Node, owner: string | undefined, locals: Map<string, string>): void => {
      let inside = owner;
      let scope = locals;
      if (ts.isFunctionDeclaration(node)) {
        inside = node.name?.text;
        scope = new Map();
      } else if (ts.isArrowFunction(node) || ts.isFunctionExpression(node)) {
        const holder = node.parent;
        inside =
          ts.isVariableDeclaration(holder) && ts.isIdentifier(holder.name)
            ? holder.name.text
            : undefined;
        scope = new Map();
        if (ts.isArrowFunction(node) && !ts.isBlock(node.body)) {
          answer(inside, answered(node.body, scope));
        }
      } else if (ts.isFunctionLike(node)) {
        inside = undefined;
        scope = new Map();
      } else if (
        ts.isVariableDeclaration(node) &&
        ts.isIdentifier(node.name) &&
        node.initializer !== undefined
      ) {
        const field = answered(node.initializer, locals);
        if (field !== undefined) {
          locals.set(node.name.text, field);
        }
      } else if (ts.isReturnStatement(node) && node.expression !== undefined) {
        answer(owner, answered(node.expression, locals));
      }
      ts.forEachChild(node, (child) => visit(child, inside, scope));
    };
    visit(tree, undefined, new Map());
  }
  return answers;
}

function rawDrawsOf(tree: ts.SourceFile, answers: ReadonlyMap<string, ProseAnswer>): RawDraw[] {
  const file = tree.fileName;
  const imports = importsOf(tree);
  const tables = wordTablesOf(tree);
  const held = new Map<ts.Node, Map<string, Held>>();
  const hold = (scope: ts.Node, name: string, what: Held): void => {
    const names = held.get(scope) ?? new Map<string, Held>();
    names.set(name, what);
    held.set(scope, names);
  };
  const heldAs = (name: ts.Identifier): Held | undefined => {
    for (let at: ts.Node | undefined = name.parent; at !== undefined; at = at.parent) {
      const what = held.get(at)?.get(name.text);
      if (what !== undefined) {
        return what;
      }
    }
    return undefined;
  };
  const throughOf = (expression: ts.Expression): string | undefined => {
    if (ts.isPropertyAccessExpression(expression) && HELD_FIELD_HOLDERS.has(expression.name.text)) {
      return expression.name.text;
    }
    if (
      isCast(expression) ||
      ts.isPropertyAccessExpression(expression) ||
      ts.isElementAccessExpression(expression) ||
      ts.isCallExpression(expression)
    ) {
      return throughOf(expression.expression);
    }
    if (
      ts.isBinaryExpression(expression) &&
      expression.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken
    ) {
      return throughOf(expression.left);
    }
    const what = ts.isIdentifier(expression) ? heldAs(expression) : undefined;
    return typeof what === "object" && "through" in what ? what.through : undefined;
  };
  const storedOn = (field: string, receiver: ts.Expression): boolean =>
    !HELD_FIELDS.includes(field) ||
    CONTRACT_TEXTS.holders.get(field)?.has(throughOf(receiver) ?? "") === true;
  const handed = new Map<string, ts.Expression[]>();
  const reading = new Set<string>();
  const handedField = (component: string | undefined, prop: string): string | undefined => {
    const key = `${component}.${prop}`;
    if (reading.has(key)) {
      return undefined;
    }
    reading.add(key);
    const field = (handed.get(key) ?? [])
      .map((value) => firstFieldOf(value))
      .find((found) => found !== undefined);
    reading.delete(key);
    return field;
  };
  const recordHeld = (name: ts.Identifier): string | undefined => {
    const what = heldAs(name);
    return typeof what === "object" && "record" in what ? what.record : undefined;
  };
  const recordField = (chain: MemberChain, record: string): string | undefined => {
    const { path, root } = chain;
    if (root === undefined || path.some((key) => key === undefined)) return undefined;
    const read = path.join(".");
    return PROSE_RECORDS.get(record)?.some((field) => `${read}.`.startsWith(`${field}.`))
      ? read
      : undefined;
  };
  const fieldOf = (leaf: ts.Expression): string | undefined => {
    if (ts.isIdentifier(leaf)) {
      const what = heldAs(leaf);
      return typeof what === "string" ? what : recordHeld(leaf);
    }
    if (ts.isCallExpression(leaf) && !isProjection(leaf)) {
      const name = ts.isIdentifier(leaf.expression) ? leaf.expression.text : "";
      const answer = answers.get(name);
      if (answer !== undefined && (answer.file === file || imports.has(name))) {
        return answer.field;
      }
      const callee = ts.isPropertyAccessExpression(leaf.expression)
        ? leaf.expression.name.text
        : name;
      const drawn = callee === "createPortal" ? leaf.arguments.slice(0, 1) : leaf.arguments;
      return [...drawn, ...memoAnswers(leaf)]
        .map((argument) => firstFieldOf(argument))
        .find((field) => field !== undefined);
    }
    if (!ts.isPropertyAccessExpression(leaf)) {
      return undefined;
    }
    const chain = memberChain(leaf);
    const root = chain.root;
    const what = root === undefined ? undefined : heldAs(root);
    const record = root === undefined ? undefined : recordHeld(root);
    const recorded = record === undefined ? undefined : recordField(chain, record);
    if (recorded !== undefined) {
      return recorded;
    }
    if (typeof what === "object" && "props" in what && leaf.expression === root) {
      const given = handedField(what.props, leaf.name.text);
      if (given !== undefined) {
        return given;
      }
    }
    if (!STORED_PROSE_FIELDS.has(leaf.name.text)) {
      return undefined;
    }
    if (what === undefined && readsWordTable(chain, tables)) {
      return undefined;
    }
    if (what === PROJECTED) {
      return undefined;
    }
    if (imports.get(root?.text ?? "")?.includes("/theme/") === true) {
      return undefined;
    }
    return storedOn(leaf.name.text, leaf.expression) ? leaf.name.text : undefined;
  };
  const firstFieldOf = (expression: ts.Expression): string | undefined =>
    drawnLeaves(expression)
      .map(fieldOf)
      .find((field) => field !== undefined);

  const readMounts = (node: ts.Node): void => {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      for (const property of node.attributes.properties) {
        if (!ts.isJsxAttribute(property)) {
          continue;
        }
        const value = property.initializer;
        if (value !== undefined && ts.isJsxExpression(value) && value.expression !== undefined) {
          const key = `${node.tagName.getText(tree)}.${property.name.getText(tree)}`;
          handed.set(key, [...(handed.get(key) ?? []), value.expression]);
        }
      }
    }
    ts.forEachChild(node, readMounts);
  };
  readMounts(tree);
  const trace = (node: ts.Node): void => {
    if (ts.isVariableDeclaration(node) && node.initializer !== undefined) {
      if (isProjection(node.initializer)) {
        for (const name of boundNames(node.name)) {
          hold(scopeOf(node), name, PROJECTED);
        }
      } else if (ts.isIdentifier(node.name)) {
        const memo = memoAnswers(node.initializer);
        const field = firstFieldOf(node.initializer) ?? memo.map(firstFieldOf).find(Boolean);
        const through = throughOf(node.initializer);
        if (field !== undefined) {
          hold(scopeOf(node), node.name.text, field);
        } else if (through !== undefined) {
          hold(scopeOf(node), node.name.text, { through });
        }
      }
    }
    if (
      ts.isParameter(node) &&
      ts.isIdentifier(node.name) &&
      node.parent.parameters[0] === node &&
      /^[A-Z]/.test(ownerName(node) ?? "")
    ) {
      hold(node.parent, node.name.text, { props: ownerName(node) ?? "" });
    }
    if (ts.isParameter(node) && ts.isIdentifier(node.name)) {
      const record = recordOf(node.type);
      if (record !== undefined) {
        hold(node.parent, node.name.text, { record });
      }
    }
    if (
      ts.isBindingElement(node) &&
      ts.isIdentifier(node.name) &&
      ts.isObjectBindingPattern(node.parent)
    ) {
      const key = node.propertyName ?? node.name;
      const field = ts.isIdentifier(key) || ts.isStringLiteral(key) ? key.text : undefined;
      const root = bindingRoot(node);
      if (ts.isParameter(root)) {
        const given = field === undefined ? undefined : handedField(ownerName(root), field);
        const record =
          field === undefined || node.parent !== root.name
            ? undefined
            : declaredRecord(root, field);
        if (given !== undefined) {
          hold(scopeOf(node), node.name.text, given);
        } else if (record !== undefined) {
          hold(scopeOf(node), node.name.text, { record });
        }
      } else if (
        field !== undefined &&
        ts.isVariableDeclaration(root) &&
        root.initializer !== undefined &&
        ts.isIdentifier(root.initializer) &&
        node.parent === root.name &&
        PROSE_RECORDS.get(recordHeld(root.initializer) ?? "")?.includes(field) === true
      ) {
        hold(scopeOf(node), node.name.text, field);
      } else if (
        field !== undefined &&
        STORED_PROSE_FIELDS.has(field) &&
        ts.isVariableDeclaration(root) &&
        (root.initializer === undefined
          ? !HELD_FIELDS.includes(field)
          : !isProjection(root.initializer) && storedOn(field, root.initializer))
      ) {
        hold(scopeOf(node), node.name.text, field);
      }
    }
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      MAPPING_METHODS.includes(node.expression.name.text)
    ) {
      const [callback] = node.arguments;
      const list = node.expression.expression;
      const field = firstFieldOf(list);
      const through = throughOf(list);
      const [item] =
        callback !== undefined &&
        (ts.isArrowFunction(callback) || ts.isFunctionExpression(callback))
          ? callback.parameters
          : [];
      if (callback !== undefined && item !== undefined && ts.isIdentifier(item.name)) {
        if (field !== undefined) {
          hold(callback, item.name.text, field);
        } else if (through !== undefined) {
          hold(callback, item.name.text, { through });
        }
      }
    }
    ts.forEachChild(node, trace);
  };

  const draws: RawDraw[] = [];
  const report = (expression: ts.Expression, pattern: string): void => {
    if (handedToConstruct(expression, tree)) {
      return;
    }
    let attribute: ts.Node | undefined = expression;
    while (attribute !== undefined && !ts.isJsxAttribute(attribute)) {
      const nested: boolean =
        ts.isJsxElement(attribute) ||
        ts.isJsxSelfClosingElement(attribute) ||
        ts.isJsxFragment(attribute);
      attribute = nested ? undefined : attribute.parent;
    }
    const attributeLine = attribute === undefined ? undefined : lineOf(tree, attribute);
    for (const leaf of drawnLeaves(expression)) {
      const field = fieldOf(leaf);
      if (field !== undefined) {
        const line = lineOf(tree, leaf);
        draws.push({
          at: `${file}:${line}`,
          attributeLine,
          field,
          file,
          line,
          pattern,
          written: leaf.getText(tree).replace(/\s+/g, " "),
        });
      }
    }
  };
  const find = (node: ts.Node): void => {
    if (ts.isJsxAttribute(node) && node.name.getText(tree) === "className") {
      return;
    }
    if (
      ts.isJsxExpression(node) &&
      node.expression !== undefined &&
      (ts.isJsxElement(node.parent) || ts.isJsxFragment(node.parent))
    ) {
      report(node.expression, "a JSX child");
    } else if (
      ts.isJsxAttribute(node) &&
      node.initializer !== undefined &&
      ts.isJsxExpression(node.initializer) &&
      node.initializer.expression !== undefined
    ) {
      const name = node.name.getText(tree);
      const tag = node.parent.parent.tagName.getText(tree);
      if (PLAIN_ATTRIBUTES.includes(name)) {
        report(node.initializer.expression, `the ${name} attribute`);
      } else if (
        /^[a-z]/.test(tag) &&
        !UNDRAWN_ATTRIBUTES.includes(name) &&
        !name.startsWith("data-") &&
        !/^on[A-Z]/.test(name)
      ) {
        report(node.initializer.expression, `the ${name} attribute`);
      }
    } else if (ts.isTemplateSpan(node)) {
      report(node.expression, "a template literal");
    }
    ts.forEachChild(node, find);
  };

  trace(tree);
  trace(tree);
  find(tree);
  return draws;
}

const DRAWING_TREES = [...TREE_BY_FILE.values()].filter(
  (tree) => tree.fileName.startsWith(`${RAW_DRAW_ROOT}/`) && !READER_MODULES.includes(tree.fileName)
);

const PROSE_ANSWERS = proseAnswersOf(DRAWING_TREES);

const RAW_DRAWS = DRAWING_TREES.flatMap((tree) => rawDrawsOf(tree, PROSE_ANSWERS));

const UNRENDERED_ROWS = DISPATCH_READING_SURFACES.filter((row) => !row.rendered);

const FEATURES = "packages/dispatch/web/src/features";

const NOT_STORED_TEXTS: readonly { file: string; written: string; holds: string }[] = [
  {
    file: "packages/dispatch/web/src/components/DisplayMenu.tsx",
    holds:
      "the host's own word for one choice of a display menu's section, which names a field of the table and never a value in it",
    written: "label",
  },
  {
    file: "packages/dispatch/web/src/components/DisplayMenu.tsx",
    holds: "the host's own word for one choice of a display menu's section (`DisplayMenuOption`)",
    written: "option.label",
  },
  {
    file: `${FEATURES}/agents/AgentsPage.tsx`,
    holds: "a count of the sessions the reader selected",
    written: "selectionSummary(selection)",
  },
  {
    file: `${FEATURES}/agents/BroadcastComposer.tsx`,
    holds: "the composer's own word for why a selected session gets no broadcast",
    written: "note.reason",
  },
  {
    file: `${FEATURES}/conversation/MentionComposer.tsx`,
    holds: "the host's own words for why a kind of reference cannot be picked here",
    written: "kindRefusal.text",
  },
  {
    file: `${FEATURES}/conversation/MentionComposer.tsx`,
    holds:
      "the issue page's box's words for a refusal (`OutlineRefusal`): the composer's words for a refused send or upload, the host's own line for a mark it could not write again, the server's error message, or the wording around it",
    written: "message",
  },
  {
    file: `${FEATURES}/conversation/MentionComposer.tsx`,
    holds:
      "the address the composer put in the draft, written into the outgoing comment on its own line",
    written: "seed.text",
  },
  {
    file: `${FEATURES}/conversation/MentionComposer.tsx`,
    holds: "the composer's own reason Send is unavailable, not the text of the draft",
    written: "submitReason",
  },
  {
    file: `${FEATURES}/going/card/AnswerPanel.tsx`,
    holds: "the dashboard's error explanation for a short answer",
    written: "errorText(answer.error, offered)",
  },
  {
    file: `${FEATURES}/going/card/AnswerPanel.tsx`,
    holds: "the dashboard's status message for a short answer's failure",
    written: "text",
  },
  {
    file: `${FEATURES}/search/blocks/AgentStatusBlock.tsx`,
    holds:
      "an agent session's title in a roster block of the bar's answer, beside which no schema of the contract declares a tree (`TREE_PAIRS`)",
    written: "cellText(row.title)",
  },
  {
    file: `${FEATURES}/search/blocks/IssueListBlock.tsx`,
    holds:
      "an issue's title in an issue-list block of the bar's answer, beside which no schema of the contract declares a tree (`TREE_PAIRS`)",
    written: "cellText(row.title)",
  },
  {
    file: `${FEATURES}/conversation/held-sends.ts`,
    holds: "the words a mention was typed as, matched against the draft and drawn nowhere",
    written: "mention.text",
  },
  {
    file: `${FEATURES}/conversation/held-sends.ts`,
    holds: "the draft being rewritten with a mention's link, drawn nowhere",
    written: "link",
  },
  {
    file: `${FEATURES}/credentials/MachineLoginsSection.tsx`,
    holds: "a login's subject, the Kubernetes identity its token names",
    written: "login.subject",
  },
  {
    file: `${FEATURES}/delivery/SourceFreshness.tsx`,
    holds: "the page's own line on how fresh a source is",
    written: "row.text",
  },
  {
    file: `${FEATURES}/delivery/lib/freshness.ts`,
    holds: "the page's own line on how fresh a source is",
    written: "live.text",
  },
  {
    file: `${FEATURES}/ask-body/AskHandOn.tsx`,
    holds: "the waiting-on badge's text colour, a class of the theme's badge tone",
    written: "tone.text",
  },
  {
    file: `${FEATURES}/inbox/ComposeDialog.tsx`,
    holds: "the server's or the send's own words for why a broadcast leaves a recipient out",
    written: "outcome.reason",
  },
  {
    file: `${FEATURES}/inbox/ComposeDialog.tsx`,
    holds: "the unsent draft joined to its recipients for the comment request, drawn nowhere",
    written: "prose",
  },
  {
    file: `${FEATURES}/inbox/useInboxSelection.ts`,
    holds: "the server's own words for why it refused a snooze",
    written: "first.reason",
  },
  {
    file: `${FEATURES}/issue-page/IssueActionsMenu.tsx`,
    holds:
      "the page's own words for one of the issue's actions, or for its write while it saves (`CONTROL_LABELS`, `ANSWER_LINES`), as the old header's Pin, Close and Reopen draw theirs",
    written: "action.text",
  },
  {
    file: `${FEATURES}/issue-page/LegionBlock.tsx`,
    holds:
      "the Legion block's heading, the page's own word (`CONTROL_LABELS.legion.heading`), as its region's name and its heading",
    written: "LEGION.heading",
  },
  {
    file: `${FEATURES}/issue-page/NodeRow.tsx`,
    holds: "whether the reader picked this option: a boolean, drawn nowhere",
    written: "picks.includes(option.label)",
  },
  {
    file: `${FEATURES}/issue-page/issue-tree.ts`,
    holds:
      "the issue's title, joined to its key for the words the words filter matches and the batched name read's citations are read from, drawn nowhere (`nodeWords`)",
    written: "title",
  },
  {
    file: `${FEATURES}/issue/AssigneeControl.tsx`,
    holds: "the assignee badge's text colour, a class of the theme's badge tone",
    written: "tone.text",
  },
  {
    file: `${FEATURES}/issue/PriorityControl.tsx`,
    holds: "the priority badge's text colour, a class of the theme's badge tone",
    written: "tone.text",
  },
  {
    file: `${FEATURES}/issue/RelatedItems.tsx`,
    holds: "the server's own words for why no related-item check was made",
    written: "notMadeText(check.reason, title, check.searchQuery)",
  },
  {
    file: `${FEATURES}/issue/decision-text.ts`,
    holds: "a tree's words joined to match an anchor quote against, drawn nowhere",
    written: "current.text",
  },
  {
    file: `${FEATURES}/issue/event-description.ts`,
    holds: "the server's own words for why it refused a check block or what is malformed in one",
    written: "payload.reason",
  },
  {
    file: `${FEATURES}/machines/MachinePage.tsx`,
    holds: "a machine's counts of its sessions",
    written: "sessionCountSentence(model.summary)",
  },
  {
    file: `${FEATURES}/plan/PlanTab.tsx`,
    holds:
      "a block pointer's name by the naming rule (`useReferenceLabel`): its target's title, which a block of a document holds, never a post's",
    written: "text",
  },
  {
    file: `${FEATURES}/priorities/PriorityDescription.tsx`,
    holds: "the documents' editor's own error for a description it could not draw",
    written: "failed",
  },
  {
    file: `${FEATURES}/project/issues-table-actions.ts`,
    holds:
      "the notice `IssuesTable.tsx` draws for what a table action did: the List's own line, which names the epic the action moved rows into or out of by its title, joined to the List's words for a list read that has not settled (`ISSUES_NOT_LOADED`) and the server's own reason for it",
    written: "notice.text",
  },
  {
    file: `${FEATURES}/project/IssuesTable.tsx`,
    holds: "the table's own notice of what a table action did",
    written: "notice?.text",
  },
  {
    file: `${FEATURES}/refs/RefLink.tsx`,
    holds:
      "a reference's name by the naming rule (`useReferenceLabel`): its target's title, cut and marked edited, or the page's own deleted line",
    written: "named",
  },
  {
    file: `${FEATURES}/refs/RefLink.tsx`,
    holds:
      "the page's own deleted line (`useReferenceLabel`) drawn before a worded link to a block of a deleted document",
    written: "drawnName(label.text, true)",
  },
  {
    file: `${FEATURES}/verification/VerificationTab.tsx`,
    holds:
      "the page's words for the server's reason it cannot say where a result's commit stands, a word of its model the page words, or shows as given when it is new",
    written: "reasonWords(stands.reason, stands.repo)",
  },
  {
    file: `${FEATURES}/ask-body/AskBody.tsx`,
    holds: "the new page's class string for a question's later paragraphs, never a text",
    written: "ON_PAGE.prose",
  },
  {
    file: `${FEATURES}/inbox/DefinePopover.tsx`,
    holds: "the new page's class string for Define's meaning and answer, never a text",
    written: "ON_PAGE.prose",
  },
  {
    file: `${FEATURES}/inbox/DefinePopover.tsx`,
    holds:
      "Define's name of the block a citation names (`citationLabel`): the block's own label, or the heading it stands under, as a reference's name is drawn (`RefLink`'s `named`)",
    written: "citationLabel(text.markdown, text.blocks ?? [], blockId)",
  },
  {
    file: `${FEATURES}/inbox/RewriteBadge.tsx`,
    holds:
      "the server's own reason a rewrite failed or was not applied (`TextRewrite.reason`), which Dispatch writes, or the badge's own words",
    written: "reason",
  },
  {
    file: `${FEATURES}/threads/selection-markdown.ts`,
    holds:
      "Quote reply's Markdown of the words a reader selected, as it is being written (`selectionMarkdown`): the quote a reply or answer box takes as its value (`quoteInto`), which the page never draws as characters",
    written: "this.text",
  },
  {
    file: `${FEATURES}/threads/selection-markdown.ts`,
    holds:
      "the words of that Markdown an inline mark wraps (`wrapSince`): a bold's, an italic's, a link's, written back into the same quote and drawn nowhere",
    written: "core",
  },
  {
    file: `${FEATURES}/writes/PendingWritesIndicator.tsx`,
    holds:
      "the reader's own unsent text a write in this tab kept (an edit an older page kept, or a conflict's draft), which no server stored, offered to copy as they wrote it",
    written: "text",
  },
  {
    file: `${FEATURES}/writes/write-groups.ts`,
    holds:
      "the surface subject a reader picks writes by (`WritePick`), the dashboard's own key for a surface such as `answer:<ask id>`, which names the group of those writes (`groupOf`), drawn nowhere",
    written: "pick.subject",
  },
];

function holdsNoStoredText(draw: RawDraw): boolean {
  return NOT_STORED_TEXTS.some(
    (entry) => entry.file === draw.file && entry.written === draw.written
  );
}

function writesWhole(line: string, word: string): boolean {
  return new RegExp(`(?<![\\w-])${word}(?![\\w-])`).test(line);
}

function drawComplaint(draw: RawDraw, text: string): string {
  const label = drawLabel(draw);
  const lines = text.split("\n");
  const near = [draw.line - 1, draw.line, (draw.attributeLine ?? draw.line) - 1].map(
    (line) => lines[line - 1] ?? ""
  );
  const excused =
    holdsNoStoredText(draw) ||
    near.some((line) =>
      UNRENDERED_ROWS.some((row) => row.files.includes(draw.file) && writesWhole(line, row.surface))
    );
  return excused
    ? label
    : `${label}: a stored text drawn as its characters, by no construct and under no row of DISPATCH_READING_SURFACES`;
}

const TREE_TAKERS: ReadonlySet<string> = new Set([
  "MarkdownBody",
  "MarkdownPreview",
  "PlainText",
  "PostBody",
  "PostPreview",
  "usePlainHeadline",
]);

interface UntreedRow {
  readonly surface: DispatchReadingSurface;
  readonly text?: string;
  readonly why: string;
}

const UNTREED_ROWS: readonly UntreedRow[] = [
  {
    surface: "agent-turn-text",
    why: "A model turn or answer handled as a live transcript: the renderer reads the text as frames arrive, before a stored tree could exist.",
  },
  {
    surface: "agent-turn-reasoning",
    why: "The reasoning beside a live turn, which is that same transcript.",
  },
  {
    surface: "agent-event-words",
    why: "The stream supplies the event heading and body without a stored tree. The literal host draws their characters without parsing them.",
  },
  {
    surface: "agent-held-send",
    why: "A message the server has not stored yet: the page parses it, as it parses every write the server has not stored.",
  },
  {
    surface: "github-reference-card",
    why: "A GitHub issue's or pull request's body, read from GitHub's API, which Dispatch does not store.",
  },
  {
    surface: "broadcast-send-row",
    text: "row.send.input.body",
    why: "A send not made yet - queued, on the wire, late or failed - has no stored text the page holds: Dispatch has stored nothing of it, or its answer is a refusal or never came. Its row draws the draft it holds (`row.send.input.body`), which the page parses, as it parses every write the server has not stored. A made broadcast's row draws the body Dispatch stored, from the answer the write landed with, beside that answer's tree (`row.created.body`, `row.created.body_tree`), and this row does not excuse it.",
  },
  {
    surface: "margin-suggestion-diff",
    why: "A suggestion's two sides are drawn inside a diff (`ReferenceHostIs host=\"diff\"`), where the renderer writes the characters it is handed and parses nothing (`hostDrawsMarkup`), so no tree is needed. The mounts are main's own (`margin/ThreadCard.tsx`).",
  },
];

interface PropRef {
  readonly prop: string;
  readonly member?: string;
}

interface TreePair {
  readonly text: PropRef;
  readonly tree: PropRef;
}

interface TreeMount {
  readonly at: string;
  readonly complaint: string | undefined;
  readonly excusedBy: DispatchReadingSurface | undefined;
  readonly surface: string | undefined;
}

interface MountAttributes {
  readonly spread: boolean;
  readonly values: ReadonlyMap<string, ts.Expression | undefined>;
}

interface HandedPair {
  readonly text: Handed;
  readonly trees: readonly Handed[];
}

type Handed =
  | { readonly kind: "none" }
  | { readonly kind: "literal" }
  | { readonly kind: "unseen" }
  | { readonly kind: "value"; readonly value: ts.Expression };

function handedValue(expression: ts.Expression | undefined): Handed {
  if (
    expression === undefined ||
    (ts.isIdentifier(expression) && expression.text === "undefined")
  ) {
    return { kind: "none" };
  }
  if (ts.isStringLiteral(expression) || ts.isNoSubstitutionTemplateLiteral(expression)) {
    return { kind: "literal" };
  }
  return { kind: "value", value: expression };
}

interface Component {
  readonly name: string;
  readonly body: ts.Node;
  readonly locals: ReadonlyMap<string, string>;
  readonly whole: string | undefined;
}

function componentOf(node: ts.Node): Component | undefined {
  for (let at: ts.Node | undefined = node.parent; at !== undefined; at = at.parent) {
    let name: string | undefined;
    if (ts.isFunctionDeclaration(at)) {
      name = at.name?.text;
    } else if (
      (ts.isArrowFunction(at) || ts.isFunctionExpression(at)) &&
      ts.isVariableDeclaration(at.parent) &&
      ts.isIdentifier(at.parent.name)
    ) {
      name = at.parent.name.text;
    }
    if (name === undefined || !/^[A-Z]/.test(name) || !ts.isFunctionLike(at)) {
      continue;
    }
    const [props] = at.parameters;
    const locals = new Map<string, string>();
    let whole: string | undefined;
    if (props !== undefined && ts.isObjectBindingPattern(props.name)) {
      for (const element of props.name.elements) {
        const key = element.propertyName ?? element.name;
        if (ts.isIdentifier(element.name) && (ts.isIdentifier(key) || ts.isStringLiteral(key))) {
          locals.set(element.name.text, key.text);
        }
      }
    } else if (props !== undefined && ts.isIdentifier(props.name)) {
      whole = props.name.text;
    }
    return { body: at, locals, name, whole };
  }
  return undefined;
}

function constantIn(component: Component, name: string): ts.Expression | undefined {
  let found: ts.Expression | undefined;
  const visit = (node: ts.Node): void => {
    if (
      found === undefined &&
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === name &&
      node.initializer !== undefined
    ) {
      found = node.initializer;
    }
    ts.forEachChild(node, visit);
  };
  visit(component.body);
  return found;
}

function propsHanded(expression: ts.Expression, component: Component, depth = 0): PropRef[] {
  return drawnLeaves(expression).flatMap((leaf): PropRef[] => {
    if (ts.isIdentifier(leaf)) {
      const prop = component.locals.get(leaf.text);
      if (prop !== undefined) {
        return [{ prop }];
      }
      const constant = depth < 4 ? constantIn(component, leaf.text) : undefined;
      return constant === undefined ? [] : propsHanded(constant, component, depth + 1);
    }
    if (ts.isPropertyAccessExpression(leaf) && ts.isIdentifier(leaf.expression)) {
      const owner = leaf.expression.text;
      if (owner === component.whole) {
        return [{ prop: leaf.name.text }];
      }
      const prop = component.locals.get(owner);
      return prop === undefined ? [] : [{ member: leaf.name.text, prop }];
    }
    return [];
  });
}

function attributesOf(element: ts.JsxOpeningLikeElement, tree: ts.SourceFile): MountAttributes {
  const values = new Map<string, ts.Expression | undefined>();
  let spread = false;
  for (const property of element.attributes.properties) {
    if (ts.isJsxSpreadAttribute(property)) {
      spread = true;
    } else if (ts.isJsxAttribute(property)) {
      const value = property.initializer;
      values.set(
        property.name.getText(tree),
        value === undefined ? undefined : ts.isJsxExpression(value) ? value.expression : value
      );
    }
  }
  return { spread, values };
}

function memberOf(literal: ts.ObjectLiteralExpression, member: string): Handed {
  const named = literal.properties.find(
    (property) => property.name !== undefined && property.name.getText() === member
  );
  if (named !== undefined) {
    return ts.isShorthandPropertyAssignment(named)
      ? { kind: "value", value: named.name }
      : handedValue(ts.isPropertyAssignment(named) ? named.initializer : undefined);
  }
  for (const spread of literal.properties.filter(ts.isSpreadAssignment)) {
    for (const leaf of drawnLeaves(spread.expression)) {
      if (!ts.isObjectLiteralExpression(leaf)) {
        return { kind: "unseen" };
      }
      const inner = memberOf(leaf, member);
      if (inner.kind !== "none") {
        return inner;
      }
    }
  }
  return { kind: "none" };
}

function handedAt(attributes: MountAttributes, ref: PropRef): readonly Handed[] {
  if (attributes.spread) {
    return [{ kind: "unseen" }];
  }
  const value = attributes.values.get(ref.prop);
  if (ref.member === undefined || value === undefined) {
    return [handedValue(value)];
  }
  const member = ref.member;
  return drawnLeaves(value).map((leaf): Handed => {
    if (!ts.isObjectLiteralExpression(leaf)) {
      return handedValue(leaf).kind === "none" ? { kind: "none" } : { kind: "unseen" };
    }
    return memberOf(leaf, member);
  });
}

function handedPairs(
  texts: readonly Handed[],
  trees: readonly Handed[],
  sameObject: boolean
): HandedPair[] {
  if (sameObject && texts.length === trees.length) {
    return texts.map((text, index) => ({ text, trees: [trees[index] as Handed] }));
  }
  return texts.map((text) => ({ text, trees }));
}

function textsWithNoTree(pairs: readonly HandedPair[]): string[] {
  return pairs.flatMap((pair) =>
    pair.text.kind === "value" && pair.trees.every((tree) => tree.kind === "none")
      ? [pair.text.value.getText()]
      : []
  );
}

function treeMount(
  at: string,
  what: string,
  pairs: readonly HandedPair[],
  surface: string | undefined
): TreeMount {
  const texts = textsWithNoTree(pairs);
  const untreed = texts.length > 0;
  const excuse = untreed
    ? UNTREED_ROWS.find(
        (row) =>
          row.surface === surface &&
          (row.text === undefined || texts.every((text) => text === row.text))
      )
    : undefined;
  return {
    at,
    complaint:
      untreed && excuse === undefined
        ? `${at}: ${what} is handed a stored text and no tree of it, so the page parses that text on its own thread`
        : undefined,
    excusedBy: excuse?.surface,
    surface,
  };
}

function treeMountsOf(trees: readonly ts.SourceFile[]): TreeMount[] {
  const pairs = new Map<string, TreePair[]>();
  const learn = (
    node: ts.Node,
    texts: readonly Handed[],
    treesHanded: readonly Handed[]
  ): boolean => {
    const component = componentOf(node);
    if (component === undefined) {
      return false;
    }
    let added = false;
    texts.forEach((text, index) => {
      const tree = treesHanded[index] ?? treesHanded[0];
      if (text.kind !== "value" || tree === undefined || tree.kind !== "value") {
        return;
      }
      const textProps = propsHanded(text.value, component);
      const treeProps = propsHanded(tree.value, component);
      treeProps.forEach((treeProp, at) => {
        const textProp = textProps[at];
        const known = pairs.get(component.name) ?? [];
        if (
          textProp === undefined ||
          known.some(
            (pair) =>
              pair.tree.prop === treeProp.prop &&
              pair.tree.member === treeProp.member &&
              pair.text.prop === textProp.prop &&
              pair.text.member === textProp.member
          )
        ) {
          return;
        }
        pairs.set(component.name, [...known, { text: textProp, tree: treeProp }]);
        added = true;
      });
    });
    return added;
  };
  let mounts: TreeMount[] = [];
  let learning = true;
  for (let round = 0; learning && round < 8; round += 1) {
    learning = false;
    mounts = [];
    for (const tree of trees) {
      const visit = (node: ts.Node): void => {
        const at = `${tree.fileName}:${ts.isSourceFile(node) ? 0 : lineOf(tree, node)}`;
        if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
          const tag = node.tagName.getText(tree);
          const attributes = attributesOf(node, tree);
          if (TREE_TAKERS.has(tag)) {
            const surface = surfaceOf(attributes.values.get("surface"));
            const texts = handedAt(attributes, { prop: "markdown" });
            const treesHanded = handedAt(attributes, { prop: "tree" });
            learning = learn(node, texts, treesHanded) || learning;
            mounts.push(
              treeMount(
                at,
                tag,
                handedPairs(texts, treesHanded, false),
                typeof surface === "string" ? surface : undefined
              )
            );
          }
          for (const pair of pairs.get(tag) ?? []) {
            const texts = handedAt(attributes, pair.text);
            const treesHanded = handedAt(attributes, pair.tree);
            const sameObject = pair.text.prop === pair.tree.prop && pair.text.member !== undefined;
            learning = learn(node, texts, treesHanded) || learning;
            const handed = `${pair.text.prop}${pair.text.member === undefined ? "" : `.${pair.text.member}`}`;
            mounts.push(
              treeMount(
                at,
                `${tag}'s ${handed}`,
                handedPairs(texts, treesHanded, sameObject),
                undefined
              )
            );
          }
        } else if (
          ts.isCallExpression(node) &&
          ts.isIdentifier(node.expression) &&
          TREE_TAKERS.has(node.expression.text)
        ) {
          const [treeArgument, textArgument] = node.arguments;
          const surface = hookSurface(node);
          const texts = [handedValue(textArgument)];
          const treesHanded = [handedValue(treeArgument)];
          learning = learn(node, texts, treesHanded) || learning;
          mounts.push(
            treeMount(
              at,
              node.expression.text,
              handedPairs(texts, treesHanded, false),
              typeof surface === "string" ? surface : undefined
            )
          );
        }
        ts.forEachChild(node, visit);
      };
      visit(tree);
    }
  }
  return mounts;
}

const TREE_MOUNTS = treeMountsOf(DRAWING_TREES);

function untreedRowComplaint(surface: DispatchReadingSurface): string {
  if (!DISPATCH_READING_SURFACES.some((row) => row.surface === surface)) {
    return `${surface} is no row of DISPATCH_READING_SURFACES`;
  }
  return TREE_MOUNTS.some((mount) => mount.excusedBy === surface)
    ? surface
    : `${surface} has no mount left that hands its construct no tree`;
}

function handsWithTree(tree: ts.SourceFile, field: string, written: string): boolean {
  const reads = (value: ts.Expression, name: string): boolean =>
    drawnLeaves(value).some(
      (leaf) =>
        (ts.isPropertyAccessExpression(leaf) && leaf.name.text === name) ||
        (ts.isIdentifier(leaf) && leaf.text === name) ||
        (ts.isStringLiteral(leaf) && leaf.text === name)
    );
  let found = false;
  const visit = (node: ts.Node): void => {
    const handed = ts.isCallExpression(node)
      ? [...node.arguments]
      : ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)
        ? [...attributesOf(node, tree).values.values()].flatMap((value) =>
            value === undefined ? [] : [value]
          )
        : [];
    const texts = handed.filter((value) => reads(value, field));
    const trees = handed.filter((value) => reads(value, written));
    found ||= texts.some((text) => trees.some((reading) => reading !== text));
    if (!found) {
      ts.forEachChild(node, visit);
    }
  };
  visit(tree);
  return found;
}

function listing(file: string, named: ReadonlySet<string>, list: string): string {
  return named.has(file) ? file : `${file} is in no row of ${list}`;
}

function reasonComplaint(
  label: string,
  covered: boolean,
  reason: string | undefined,
  files: readonly string[]
): string {
  if (covered) {
    return reason === undefined ? label : `${label} needs no reason and carries one`;
  }
  return (reason ?? "") === ""
    ? `${label} is excluded and says no why: ${files.join(", ")}`
    : label;
}

describe("every box the dashboard draws is in the writing list", () => {
  test.each(WRITING_SITES.map((site) => [site.at, site.construct, site.file] as const))(
    "%s is %s",
    (_at, _construct, file) => {
      expect(listing(file, WRITING_FILES, "DISPATCH_WRITING_BOXES")).toBe(file);
    }
  );
});

describe("every surface the dashboard draws names its row of the reading list", () => {
  test.each(MOUNTS.map((mount) => [mount.at, mount.construct, mount] as const))(
    "%s is %s",
    (_at, _construct, mount) => {
      expect(mountComplaint(mount)).toBe(mount.at);
    }
  );
});

describe("every mount of a record's text hands its construct that record", () => {
  test.each(
    MOUNTS.filter((mount) => mount.sourced !== undefined).map(
      (mount) => [mount.at, mount.construct, mount] as const
    )
  )("%s is %s", (_at, _construct, mount) => {
    expect(sourceComplaint(mount)).toBe(mount.at);
  });
});

describe("every mount of a component that hands its prop on as a record hands it that prop", () => {
  const complaints = forwardedSourceComplaints(DRAWING_TREES);
  test.each(
    complaints.map((complaint) => [complaint.split(": ")[0] ?? complaint, complaint] as const)
  )("%s", (at, complaint) => {
    expect(complaint).toBe(at);
  });
});

describe("every mount of the renderer or the projection on a stored text hands it the text's tree", () => {
  test.each(TREE_MOUNTS.map((mount) => [mount.at, mount] as const))("%s", (at, mount) => {
    expect(mount.complaint ?? at).toBe(at);
  });
  test.each(UNTREED_ROWS.map((row) => [row.surface] as const))(
    "%s still has a mount its text reaches with no tree",
    (surface) => {
      expect(untreedRowComplaint(surface)).toBe(surface);
    }
  );
});

describe("every stored text the contract's scan cannot name keeps what its entry says of its tree", () => {
  test.each(
    HAND_NAMED_TEXTS.flatMap((text) =>
      text.tree === undefined ? [] : [[text.field, text.tree.file, text.tree] as const]
    )
  )("%s is drawn with its tree in %s", (field, file, tree) => {
    const source = TREE_BY_FILE.get(file);
    expect(
      source !== undefined && handsWithTree(source, field, tree.written)
        ? field
        : `${file} hands ${field} to no call or element beside ${tree.written}`
    ).toBe(field);
  });
  test.each(HAND_NAMED_TEXTS.map((text) => [text.field, text.schemas] as const))(
    "%s is a text no tree of the contract's names",
    (field, schemas) => {
      expect({
        treed: TREE_PAIRS.filter(
          (pair) =>
            pairField(pair) === field &&
            (schemas === undefined || schemas.includes(pairSchema(pair)))
        ),
        undeclared: (schemas ?? []).filter(
          (schema) => CONTRACT_TEXTS.declared.get(schema)?.has(field) !== true
        ),
      }).toEqual({ treed: [], undeclared: [] });
    }
  );
});

describe("no stored text is drawn as its characters outside a construct and the list", () => {
  test.each(RAW_DRAWS.map((draw) => [drawLabel(draw), draw] as const))("%s", (label, draw) => {
    expect(drawComplaint(draw, TEXT_BY_FILE.get(draw.file) ?? "")).toBe(label);
  });
});

describe("every entry of the list of fields that hold no stored text is still a draw the walk finds", () => {
  test.each(NOT_STORED_TEXTS.map((entry) => [`${entry.file} ${entry.written}`, entry] as const))(
    "%s",
    (label, entry) => {
      const found = RAW_DRAWS.some(
        (draw) => draw.file === entry.file && draw.written === entry.written
      );
      expect(found ? label : `${label} names no draw the walk finds: remove it from the list`).toBe(
        label
      );
    }
  );
});

describe("every row of the writing list is a box the dashboard still draws", () => {
  test.each(DISPATCH_WRITING_BOXES.map((row) => [`${row.box} writing ${row.write}`, row] as const))(
    "%s",
    (label: string, row: DispatchWritingBoxRow) => {
      for (const file of row.files) {
        expect(
          LINES_BY_FILE.has(file) ? file : `${file} (named by ${label}) is not a source file`
        ).toBe(file);
      }
      const drawn = row.files.some((file) => holdsAny(file, WRITING_CONSTRUCTS));
      expect(
        drawn ? label : `${label} names no file that draws a box: ${row.files.join(", ")}`
      ).toBe(label);
      const named = row.files.some((file) => writesWord(file, row.box));
      expect(named ? label : `no file of ${label} writes its box id: ${row.files.join(", ")}`).toBe(
        label
      );
      if (row.covered) {
        const editor = row.files.some((file) => holdsAny(file, [EDITOR_MOUNT]));
        const picked = row.files.some((file) => picksBox(file, row.box, editor));
        expect(
          picked ? label : `no mount in a file of ${label} picks its row: ${row.files.join(", ")}`
        ).toBe(label);
      }
    }
  );

  test.each(DISPATCH_WRITING_BOXES.map((row) => [`${row.box} writing ${row.write}`, row] as const))(
    "%s says why it is not covered",
    (label: string, row: DispatchWritingBoxRow) => {
      expect(reasonComplaint(label, row.covered, row.reason, row.files)).toBe(label);
    }
  );
});

describe("every row of the reading list is a surface the dashboard still draws", () => {
  test.each(DISPATCH_READING_SURFACES.map((row) => [row.surface, row] as const))(
    "%s",
    (label: string, row: DispatchReadingSurfaceRow) => {
      for (const file of row.files) {
        expect(
          LINES_BY_FILE.has(file) ? file : `${file} (named by ${label}) is not a source file`
        ).toBe(file);
      }
      if (row.rendered) {
        const drawn = MOUNTS.some(
          (mount) => mount.surface === row.surface && row.files.includes(mount.file)
        );
        expect(drawn ? label : `${label} renders, but no mount in a file of it names it`).toBe(
          label
        );
      }
      if (row.reason !== undefined) {
        const pointed = row.files.some((file) => writesWord(file, row.surface));
        expect(pointed ? label : `no file of ${label} points at it by name`).toBe(label);
      }
    }
  );

  test.each(DISPATCH_READING_SURFACES.map((row) => [row.surface, row] as const))(
    "%s says why it is excluded",
    (label: string, row: DispatchReadingSurfaceRow) => {
      expect(reasonComplaint(label, row.rendered && row.record, row.reason, row.files)).toBe(label);
    }
  );
});

interface NamedModule {
  readonly line: number;
  readonly module: string;
}

function modulesNamedIn(tree: ts.SourceFile): NamedModule[] {
  const named: NamedModule[] = [];
  const add = (specifier: ts.Node | undefined): void => {
    if (specifier !== undefined && ts.isStringLiteralLike(specifier)) {
      const module = specifier.text.replace(/\.[cm]?[jt]sx?$/u, "").replace(/\/index$/u, "");
      named.push({ line: lineOf(tree, specifier), module });
    }
  };
  const visit = (node: ts.Node): void => {
    if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
      add(node.moduleSpecifier);
    } else if (ts.isExternalModuleReference(node)) {
      add(node.expression);
    } else if (ts.isImportTypeNode(node) && ts.isLiteralTypeNode(node.argument)) {
      add(node.argument.literal);
    } else if (
      ts.isCallExpression(node) &&
      (node.expression.kind === ts.SyntaxKind.ImportKeyword ||
        (ts.isIdentifier(node.expression) && node.expression.text === "require"))
    ) {
      add(node.arguments[0]);
    }
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return named;
}

function deletedReaderUses(
  tree: ts.SourceFile,
  reader: DeletedReader,
  lines: readonly string[]
): string[] {
  const { module } = reader;
  const found = new Set(
    module === undefined
      ? []
      : modulesNamedIn(tree)
          .filter((named) => named.module.endsWith(module))
          .map((named) => named.line)
  );
  const namePatterns = reader.names.map((name) => new RegExp(`\\b${name}\\b`));
  lines.forEach((line, index) => {
    if (namePatterns.some((pattern) => pattern.test(line))) {
      found.add(index + 1);
    }
  });
  return [...found].sort((a, b) => a - b).map((line) => `${tree.fileName}:${line}`);
}

describe("no file imports a reader this change deleted", () => {
  test.each(DELETED_READERS.map((reader) => [reader.what, reader] as const))(
    "%s is imported nowhere",
    (_what: string, reader: DeletedReader) => {
      const offenders = [...TREE_BY_FILE].flatMap(([file, tree]) => {
        const lines = LINES_BY_FILE.get(file);
        if (lines === undefined) {
          throw new Error(`missing source file: ${file}`);
        }
        return deletedReaderUses(tree, reader, lines);
      });
      expect(offenders).toEqual([]);
    }
  );
});
