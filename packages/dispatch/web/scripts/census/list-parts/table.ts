/** The list-parts table's schema, production-file boundary and fail-closed validation. */
import { posix } from "node:path";
import ts from "typescript";

export const sourceRoot = "packages/dispatch/web/src/";
export const tablePath = "components/list/parts.json";
const partIds = [
  "controls",
  "list-frame",
  "inbox-row-frame",
  "issue-row",
  "issue-card",
  "status",
  "priority",
  "urgency",
  "holder",
  "labels",
  "age",
];
const viewIds = ["issues-tab", "board", "inbox", "issues-list"];
const drawingKinds = [
  "claim-actor",
  "labels-map",
  "capped-labels",
  "data-header-label",
  "chip-shape",
  "time",
  "words",
];
/** The drawing kinds the rules read from one part only (`drawing-rules.ts`), and that part. */
const onePartDrawings: Partial<Record<string, string>> = {
  "labels-map": "labels",
  "chip-shape": "labels",
};

export type Signal = { module: string; names: string[] | "*" };
export type Part = {
  part: string;
  files: string[];
  names: string[];
  retiredNames: string[];
  privateNames?: string[];
  forms: string[];
  signals: Signal[];
  /** The functions that turn a value into the part's words, which only its marks draw. */
  words?: Signal[];
  drawing?: string[];
};
type View = { view: string; files: string[]; expected: string[] };
type Element = { kind: string; text: string; within?: string };
type Exception = { file: string; part: string; rule: string; reason: string; elements: Element[] };
export type Table = {
  parts: Part[];
  views: View[];
  inventory: { file: string; parts: string[] }[];
  exceptions: Exception[];
};
function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
function strings(value: unknown, nonempty = false): value is string[] {
  return (
    Array.isArray(value) &&
    (!nonempty || value.length > 0) &&
    value.every((item) => typeof item === "string" && item.length > 0) &&
    new Set(value).size === value.length
  );
}
function signal(value: unknown): value is Signal {
  return (
    record(value) &&
    typeof value.module === "string" &&
    value.module.length > 0 &&
    pathIsRelative(value.module) &&
    (value.names === "*" || strings(value.names, true))
  );
}
function pathIsRelative(path: string): boolean {
  return (
    !path.startsWith("/") &&
    !path.includes("\\") &&
    !path.split("/").some((part) => part === ".." || part === ".")
  );
}
export function production(file: string): boolean {
  return (
    /\.tsx?$/.test(file) &&
    !file.split("/").includes("__tests__") &&
    ![".test.", ".spec.", ".e2e.", "fixture", ".coverage."].some((part) =>
      posix.basename(file).includes(part)
    )
  );
}

/** Fail closed before reading source when any table field has no defined meaning. */
export function tableOf(text: string): Table {
  const value: unknown = JSON.parse(text);
  const refuse = (detail: string): never => {
    throw new Error(`${tablePath}: malformed table: ${detail}`);
  };
  if (
    !record(value) ||
    !Array.isArray(value.parts) ||
    !Array.isArray(value.views) ||
    !Array.isArray(value.inventory) ||
    !Array.isArray(value.exceptions)
  )
    return refuse("parts, views, inventory and exceptions must be arrays");
  const ids = new Set<string>();
  const files = new Set<string>();
  const names = new Set<string>();
  for (const part of value.parts) {
    if (
      !record(part) ||
      typeof part.part !== "string" ||
      !partIds.includes(part.part) ||
      ids.has(part.part)
    )
      return refuse("unknown or duplicate part");
    ids.add(part.part);
    if (
      !strings(part.files, true) ||
      !strings(part.names, true) ||
      !strings(part.retiredNames) ||
      !strings(part.forms, true) ||
      !Array.isArray(part.signals) ||
      (part.privateNames !== undefined && !strings(part.privateNames)) ||
      (part.drawing !== undefined &&
        (!strings(part.drawing) || !part.drawing.every((kind) => drawingKinds.includes(kind)))) ||
      (part.words !== undefined &&
        (!Array.isArray(part.words) || part.words.length === 0 || !part.words.every(signal))) ||
      (strings(part.drawing) && part.drawing.includes("words") && part.words === undefined)
    )
      return refuse(`fields of ${part.part}`);
    for (const file of part.files) {
      if (
        !pathIsRelative(file) ||
        !file.startsWith("components/list/") ||
        !production(file) ||
        files.has(file)
      )
        return refuse(`canonical file ${file}`);
      files.add(file);
    }
    for (const name of [...part.names, ...part.retiredNames]) {
      if (!/^[$A-Z_a-z][$\w]*$/.test(name) || names.has(name))
        return refuse(`duplicate or invalid name ${name}`);
      names.add(name);
    }
    // The rules read private names only from urgency (`raw-bindings.ts`), and the one-part
    // drawings only from their part: on another part such a field would turn its rule off.
    if (part.privateNames !== undefined && part.part !== "urgency")
      return refuse(`privateNames of ${part.part}: the rules read them only from urgency`);
    for (const kind of (part.drawing ?? []) as string[]) {
      const reader = onePartDrawings[kind];
      if (reader !== undefined && reader !== part.part)
        return refuse(`drawing ${kind} of ${part.part}: the rules read it only from ${reader}`);
    }
    if (
      part.privateNames !== undefined &&
      !(part.privateNames as string[]).every((name) => (part.names as string[]).includes(name))
    )
      return refuse(`private names of ${part.part}`);
    if (!part.signals.every(signal)) return refuse(`signals of ${part.part}`);
  }
  if (ids.size !== partIds.length) return refuse("the table must name all eleven parts");
  const views = new Set<string>();
  for (const view of value.views) {
    if (
      !record(view) ||
      typeof view.view !== "string" ||
      !viewIds.includes(view.view) ||
      views.has(view.view) ||
      !strings(view.files, true) ||
      !view.files.every(pathIsRelative) ||
      !strings(view.expected) ||
      !view.expected.every((part) => ids.has(part))
    )
      return refuse("unknown, duplicate or malformed view");
    views.add(view.view);
  }
  if (views.size !== viewIds.length) return refuse("the table must name all four views");
  const members = new Set<string>();
  for (const member of value.inventory) {
    if (
      !record(member) ||
      typeof member.file !== "string" ||
      !pathIsRelative(member.file) ||
      !production(member.file) ||
      members.has(member.file) ||
      !strings(member.parts, true) ||
      !member.parts.every((part) => ids.has(part))
    )
      return refuse("unknown, duplicate or malformed inventory member");
    members.add(member.file);
  }
  for (const exception of value.exceptions) {
    if (
      !record(exception) ||
      typeof exception.file !== "string" ||
      !pathIsRelative(exception.file) ||
      !production(exception.file) ||
      typeof exception.part !== "string" ||
      !ids.has(exception.part) ||
      !["outside-the-set", "view-draws-frame", "view-draws-age-words"].includes(
        String(exception.rule)
      ) ||
      typeof exception.reason !== "string" ||
      exception.reason.trim() === "" ||
      !Array.isArray(exception.elements) ||
      exception.elements.length === 0
    )
      return refuse("malformed exception");
    for (const element of exception.elements) {
      if (
        !record(element) ||
        typeof element.kind !== "string" ||
        !(element.kind in ts.SyntaxKind) ||
        typeof element.text !== "string" ||
        element.text.trim() === "" ||
        (element.within !== undefined && typeof element.within !== "string")
      )
        return refuse("malformed exception element");
    }
  }
  return value as Table;
}
