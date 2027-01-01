import {
  ISSUE_LABEL_MAX,
  ISSUE_TITLE_MAX,
  MAX_ISSUE_ADVANCES,
  MAX_ISSUE_BLOCKERS,
  MAX_ISSUE_COMPONENTS,
  MAX_ISSUE_LABELS,
} from "@legion/contracts/dispatch-api-constants";
import { parseGitHubRepository } from "@legion/contracts/github-repository-names";
import { PROPERTY_LABELS } from "../../issue-page/property-labels";
import { issueStatuses } from "../../project/board-model";
import { issueKeyPattern } from "../../refs/page-routes";
import type { PlanRow } from "./run-api";

export type FieldEdits = Readonly<Record<string, string>>;

export type RowEdits = Readonly<Record<number, FieldEdits>>;

export type EditorKind =
  | "assignee"
  | "check"
  | "choice"
  | "date"
  | "labels"
  | "list"
  | "priority"
  | "status"
  | "text"
  | "words";

export interface Editor {
  readonly choices: readonly string[];
  readonly clearable: boolean;
  readonly field: string;
  readonly kind: EditorKind;
  readonly label: string;
  readonly refusal: string | undefined;
  readonly value: string;
}

type Values = Readonly<Record<string, unknown>>;

const CALL_TOOL = "dispatch";

type Parsed = { readonly value: unknown } | { readonly refusal: string };

interface Shape {
  readonly kind: EditorKind;
  readonly label: string;
  readonly check?: (words: string, row: PlanRow) => string | undefined;
}

const KEY = new RegExp(`^${issueKeyPattern}$`, "u");
const SYMBOLIC = /^\$\d+$/u;
const DATE = /^\d{4}-\d{2}-\d{2}$/u;
const ROUTE = /^(role|session):\S+$/u;
const ISSUE_KEY_WORDS = "Write each issue as a key, such as DEMO-12.";
const COMPONENT_MODES: readonly string[] = ["inherit", "explicit", "none"];
const COMPONENT_FIELDS = ["components", "components_mode", "components_reason"] as const;

function blockerKeys(words: string, row: PlanRow): string | undefined {
  const keys = listOf(words);
  if (!keys.every((key) => KEY.test(key))) return ISSUE_KEY_WORDS;
  const held =
    row.tool === "dispatch_issue_blocker_add"
      ? union(strings(valuesOf(row.before).blocked_by) ?? [], keys)
      : keys;
  return held.length > MAX_ISSUE_BLOCKERS
    ? `An issue has at most ${MAX_ISSUE_BLOCKERS} blockers.`
    : undefined;
}

function labelWords(words: string): string | undefined {
  const labels = listOf(words);
  if (labels.length > MAX_ISSUE_LABELS) return `A row takes at most ${MAX_ISSUE_LABELS} labels.`;
  return labels.some((label) => label.length > ISSUE_LABEL_MAX)
    ? `A label has at most ${ISSUE_LABEL_MAX} characters.`
    : undefined;
}

const SHAPES: ReadonlyArray<readonly [string, Shape]> = [
  [
    "title",
    {
      check: (words) =>
        words.length > ISSUE_TITLE_MAX
          ? `A title has at most ${ISSUE_TITLE_MAX.toLocaleString("en-US")} characters.`
          : undefined,
      kind: "text",
      label: PROPERTY_LABELS.title,
    },
  ],
  ["status", { kind: "status", label: PROPERTY_LABELS.status }],
  ["reason", { kind: "text", label: "Reason" }],
  ["priority", { kind: "priority", label: PROPERTY_LABELS.priority }],
  ["assignee", { kind: "assignee", label: PROPERTY_LABELS.assignee }],
  ["labels", { check: labelWords, kind: "labels", label: PROPERTY_LABELS.labels }],
  ["labels_add", { check: labelWords, kind: "labels", label: "Labels to add" }],
  ["blocked_by", { check: blockerKeys, kind: "list", label: PROPERTY_LABELS.blocked_by }],
  [
    "parent",
    {
      check: (words) =>
        KEY.test(words) ? undefined : "Write the parent as a key, such as DEMO-12.",
      kind: "text",
      label: PROPERTY_LABELS.parent,
    },
  ],
  [
    "due_date",
    {
      check: (words) => (DATE.test(words) ? undefined : "Write the due date as YYYY-MM-DD."),
      kind: "date",
      label: PROPERTY_LABELS.due_date,
    },
  ],
  [
    "repo",
    {
      check: (words) =>
        parseGitHubRepository(words) === undefined
          ? "Write the repository as owner/name."
          : undefined,
      kind: "text",
      label: PROPERTY_LABELS.repository,
    },
  ],
  [
    "route",
    {
      check: (words) =>
        ROUTE.test(words) ? undefined : "Write the route as role:<name> or session:<id>.",
      kind: "text",
      label: PROPERTY_LABELS.route,
    },
  ],
  ["components", { kind: "list", label: PROPERTY_LABELS.components }],
  [
    "advances",
    {
      check: (words) =>
        listOf(words).length > MAX_ISSUE_ADVANCES
          ? `An issue advances at most ${MAX_ISSUE_ADVANCES} priorities.`
          : undefined,
      kind: "list",
      label: PROPERTY_LABELS.advances,
    },
  ],
  ["external_links", { kind: "list", label: PROPERTY_LABELS.external_links }],
  ["remove_external_link", { kind: "text", label: "Link to remove" }],
  [
    "before",
    {
      check: (words) => (KEY.test(words) ? undefined : ISSUE_KEY_WORDS),
      kind: "text",
      label: "Above",
    },
  ],
  [
    "after",
    {
      check: (words) => (KEY.test(words) ? undefined : ISSUE_KEY_WORDS),
      kind: "text",
      label: "Below",
    },
  ],
  ["include_children", { kind: "check", label: "Include children" }],
  ["unlink_children", { kind: "check", label: "Unlink children" }],
  ["spec", { kind: "words", label: "Spec" }],
  ["external", { kind: "text", label: "GitHub issue" }],
  ["body", { kind: "words", label: "Words" }],
];

const EMPTY_WORDS: Readonly<Record<string, string>> = {
  assignee: "Pick an assignee.",
  blocked_by: "A blocker row needs an issue.",
  components: "Name a component, or pick Inherited or None.",
  labels_add: "Name a label to add.",
  parent: "Write the parent as a key, such as DEMO-12.",
  priority: "Pick a priority.",
  reason: "A close needs a reason.",
  repo: "Write the repository as owner/name.",
  status: "Pick a status.",
  title: "A title needs words.",
};

const NEEDS_WORDS: Readonly<Record<string, string>> = {
  create_plain: "A new issue needs a title.",
  send: "A message needs words.",
  text: "A post needs words.",
};

const CLEARED_ON_ANY_ROW: Readonly<Record<string, unknown>> = {
  advances: [],
  due_date: null,
  external_links: [],
  labels: [],
  spec: "",
};

const CLEARED_ON_AN_UPDATE: Readonly<Record<string, unknown>> = {
  assignee: null,
  parent: null,
  priority: null,
  repo: "",
  route: "",
};

const BLOCKER_LABELS: Readonly<Record<string, string>> = {
  dispatch_issue_blocker_add: "Blockers to add",
  dispatch_issue_blocker_remove: "Blockers to remove",
};

function valuesOf(value: unknown): Values {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Values)
    : {};
}

function listOf(words: string): readonly string[] {
  const items = words
    .split(/[,\n]/u)
    .map((item) => item.trim())
    .filter((item) => item !== "");
  return [...new Set(items)];
}

function strings(value: unknown): readonly string[] | undefined {
  return Array.isArray(value) && value.every((item) => typeof item === "string")
    ? (value as readonly string[])
    : undefined;
}

function bound(value: unknown): boolean {
  if (typeof value === "string") return SYMBOLIC.test(value);
  return Array.isArray(value) && value.some(bound);
}

function wordsOf(value: unknown): string | undefined {
  if (value === null || value === undefined) return "";
  if (typeof value === "string") return value;
  if (typeof value === "number" || typeof value === "boolean") return String(value);
  return strings(value)?.join(", ");
}

function argumentsOf(row: PlanRow): Values {
  const args = valuesOf(row.arguments);
  if (row.tool !== CALL_TOOL) return args;
  const body = valuesOf(args.body);
  return Object.fromEntries(
    Object.keys(body)
      .filter((field) => row.editable?.includes(field) === true)
      .map((field) => [field, body[field]])
  );
}

function proposed(row: PlanRow, field: string): unknown {
  const args = argumentsOf(row);
  return field in args ? args[field] : valuesOf(row.after)[field];
}

function fieldsOf(row: PlanRow): ReadonlySet<string> {
  if (
    row.class === "document" ||
    row.class === "claim" ||
    row.class === "link" ||
    row.class === "call" ||
    (row.tool === CALL_TOOL && row.class !== "field" && row.class !== "create_plain")
  ) {
    return new Set();
  }
  if (row.class === "send" || row.class === "text") {
    return typeof valuesOf(row.after).body === "string" ? new Set(["body"]) : new Set();
  }
  const fields = new Set(Object.keys(argumentsOf(row)));
  if (row.class === "create_plain") fields.add("title");
  if (fields.has("reason")) fields.delete("status");
  return fields;
}

function labelOf(row: PlanRow, field: string, shape: Shape): string {
  return field === "blocked_by" ? (BLOCKER_LABELS[row.tool] ?? shape.label) : shape.label;
}

function cleared(row: PlanRow, field: string): { readonly value: unknown } | undefined {
  if (field in CLEARED_ON_ANY_ROW) return { value: CLEARED_ON_ANY_ROW[field] };
  if (field === "blocked_by" && !(row.tool in BLOCKER_LABELS)) return { value: [] };
  if (row.class === "field" && field in CLEARED_ON_AN_UPDATE) {
    return { value: CLEARED_ON_AN_UPDATE[field] };
  }
  return undefined;
}

function parse(row: PlanRow, field: string, shape: Shape, words: string): Parsed {
  const trimmed = words.trim();
  const listed = shape.kind === "list" || shape.kind === "labels";
  if (trimmed === "" || (listed && listOf(trimmed).length === 0)) {
    const empty = cleared(row, field);
    if (empty !== undefined) return empty;
    const needs = field === "title" || field === "body" ? NEEDS_WORDS[row.class] : undefined;
    return { refusal: needs ?? EMPTY_WORDS[field] ?? `${shape.label} needs a value.` };
  }
  const refusal = shape.check?.(trimmed, row);
  if (refusal !== undefined) return { refusal };
  switch (shape.kind) {
    case "status":
      return statusChoices(row).includes(trimmed)
        ? { value: trimmed }
        : { refusal: EMPTY_WORDS.status ?? "" };
    case "priority":
      return /^[0-3]$/u.test(trimmed)
        ? { value: Number(trimmed) }
        : { refusal: EMPTY_WORDS.priority ?? "" };
    case "check":
      return { value: trimmed === "true" };
    case "labels":
    case "list":
      return { value: listOf(trimmed) };
    default:
      return { value: trimmed };
  }
}

function statusChoices(row: PlanRow): readonly string[] {
  return issueStatuses.filter((status) => status !== "done" || proposed(row, "status") === "done");
}

function stable(value: unknown): string {
  return JSON.stringify(value, (_key, inner: unknown) =>
    typeof inner === "object" && inner !== null && !Array.isArray(inner)
      ? Object.fromEntries(
          Object.entries(inner).sort(([left], [right]) => left.localeCompare(right))
        )
      : inner
  );
}

interface Components {
  readonly ids: readonly string[];
  readonly mode: string;
  readonly reason: string;
}

interface Opened {
  readonly components?: Components;
  readonly field: string;
  readonly shape: Shape;
  readonly shown: string;
}

function componentsOf(value: unknown): Components | undefined {
  const { ids, mode, reason } = valuesOf(value);
  return typeof mode === "string" && COMPONENT_MODES.includes(mode)
    ? { ids: strings(ids) ?? [], mode, reason: typeof reason === "string" ? reason : "" }
    : undefined;
}

function opened(row: PlanRow): readonly Opened[] {
  const fields = fieldsOf(row);
  return SHAPES.flatMap(([field, shape]) => {
    if (!fields.has(field)) return [];
    const value = proposed(row, field);
    if (field === "components") {
      const components = componentsOf(value);
      return components === undefined ? [] : [{ components, field, shape, shown: "" }];
    }
    if (bound(value)) return [];
    const shown = wordsOf(value);
    return shown === undefined ? [] : [{ field, shape, shown }];
  });
}

type ComponentsParsed =
  | { readonly value: unknown }
  | { readonly field: string; readonly refusal: string };

function componentsEdited(edits: FieldEdits | undefined): boolean {
  return COMPONENT_FIELDS.some((field) => edits?.[field] !== undefined);
}

function componentsMode(was: Components, edits: FieldEdits | undefined): string {
  return (edits?.components_mode ?? was.mode).trim();
}

function componentsParsed(was: Components, edits: FieldEdits | undefined): ComponentsParsed {
  const mode = componentsMode(was, edits);
  if (mode === "inherit") return { value: { mode } };
  if (mode === "none") {
    const reason = (edits?.components_reason ?? was.reason).trim();
    return reason === ""
      ? { field: "components_reason", refusal: "Say why the issue belongs to no component." }
      : { value: { mode, reason } };
  }
  if (mode !== "explicit") {
    return { field: "components_mode", refusal: "Pick where the components come from." };
  }
  const ids = listOf(edits?.components ?? was.ids.join(", "));
  if (ids.length === 0) return { field: "components", refusal: EMPTY_WORDS.components ?? "" };
  return ids.length > MAX_ISSUE_COMPONENTS
    ? { field: "components", refusal: `A row takes at most ${MAX_ISSUE_COMPONENTS} components.` }
    : { value: { ids, mode } };
}

function componentEditors(was: Components, edits: FieldEdits | undefined): readonly Editor[] {
  const parsed = componentsEdited(edits) ? componentsParsed(was, edits) : undefined;
  const editor = (
    field: string,
    kind: EditorKind,
    label: string,
    value: string,
    choices: readonly string[] = []
  ): Editor => ({
    choices,
    clearable: false,
    field,
    kind,
    label,
    refusal:
      parsed !== undefined && "refusal" in parsed && parsed.field === field
        ? parsed.refusal
        : undefined,
    value,
  });
  const mode = componentsMode(was, edits);
  return [
    editor(
      "components_mode",
      "choice",
      "Components from",
      edits?.components_mode ?? was.mode,
      COMPONENT_MODES
    ),
    ...(mode === "explicit"
      ? [
          editor(
            "components",
            "list",
            PROPERTY_LABELS.components,
            edits?.components ?? was.ids.join(", ")
          ),
        ]
      : []),
    ...(mode === "none"
      ? [
          editor(
            "components_reason",
            "text",
            "Why no component",
            edits?.components_reason ?? was.reason
          ),
        ]
      : []),
  ];
}

export function rowEditors(row: PlanRow, edits: FieldEdits | undefined): readonly Editor[] {
  return opened(row).flatMap(({ components, field, shape, shown }) => {
    if (components !== undefined) return componentEditors(components, edits);
    const value = edits?.[field] ?? shown;
    const parsed = edits?.[field] === undefined ? undefined : parse(row, field, shape, value);
    return {
      choices: shape.kind === "status" ? statusChoices(row) : [],
      clearable: cleared(row, field) !== undefined,
      field,
      kind: shape.kind,
      label: labelOf(row, field, shape),
      refusal: parsed !== undefined && "refusal" in parsed ? parsed.refusal : undefined,
      value,
    };
  });
}

export function editedArguments(
  row: PlanRow,
  edits: FieldEdits | undefined
): Readonly<Record<string, unknown>> | undefined {
  if (edits === undefined) return undefined;
  const values: Record<string, unknown> = {};
  for (const { components, field, shape } of opened(row)) {
    if (components !== undefined) {
      const parsed = componentsEdited(edits) ? componentsParsed(components, edits) : undefined;
      if (parsed !== undefined && "value" in parsed) {
        if (stable(parsed.value) !== stable(proposed(row, field))) values[field] = parsed.value;
      }
      continue;
    }
    const words = edits[field];
    if (words === undefined) continue;
    const parsed = parse(row, field, shape, words);
    if ("refusal" in parsed) continue;
    if (stable(parsed.value) !== stable(proposed(row, field))) values[field] = parsed.value;
  }
  return Object.keys(values).length === 0 ? undefined : values;
}

export function listedWords(words: string): readonly string[] {
  return listOf(words);
}

export function rowProject(row: PlanRow): string {
  const named = valuesOf(row.arguments).project;
  if (typeof named === "string" && named !== "") return named;
  const key = row.issue ?? row.item;
  const dash = key.indexOf("-");
  return dash > 0 ? key.slice(0, dash) : key;
}

export function editHeld(row: PlanRow, edits: FieldEdits | undefined): string | undefined {
  return rowEditors(row, edits).find((editor) => editor.refusal !== undefined)?.refusal;
}

function union(was: readonly string[], added: readonly string[]): readonly string[] {
  return [...was, ...added.filter((item) => !was.includes(item))];
}

function withLinks(was: unknown, added: readonly string[]): readonly unknown[] {
  if (added.length === 0) return [];
  const held = Array.isArray(was) ? was : [];
  const urls = held.map((link: unknown) => (typeof link === "string" ? link : valuesOf(link).url));
  return [...held, ...added.filter((url) => !urls.includes(url)).map((url) => ({ url }))];
}

function placeOf(row: PlanRow, edited: Values): Values | undefined {
  const args = argumentsOf(row);
  if (!("before" in args) && !("after" in args)) return undefined;
  const held = valuesOf(valuesOf(row.after).rank);
  const place: Record<string, unknown> = {};
  for (const side of ["before", "after"]) {
    const value = edited[side] ?? held[side] ?? args[side];
    if (typeof value === "string") place[side] = value;
  }
  return place;
}

export function shownAfter(row: PlanRow, edits: FieldEdits | undefined): Values {
  const after = valuesOf(row.after);
  const values = editedArguments(row, edits) ?? {};
  const place = placeOf(row, values);
  const shown: Record<string, unknown> =
    place === undefined ? { ...after } : { ...after, rank: place };
  const before = valuesOf(row.before);
  for (const [field, value] of Object.entries(values)) {
    const items = strings(value) ?? [];
    if (field === "labels_add") {
      shown.labels = union(strings(before.labels) ?? [], items);
    } else if (field === "blocked_by" && row.tool === "dispatch_issue_blocker_add") {
      shown.blocked_by = union(strings(before.blocked_by) ?? [], items);
    } else if (field === "blocked_by" && row.tool === "dispatch_issue_blocker_remove") {
      shown.blocked_by = (strings(before.blocked_by) ?? []).filter((key) => !items.includes(key));
    } else if (field === "advances") {
      shown.advances = { ...valuesOf(after.advances), ids: items };
    } else if (field === "external_links") {
      shown.external_links = withLinks(before.external_links, items);
    } else if (
      field !== "before" &&
      field !== "after" &&
      (field in after || row.fields?.includes(field) === true)
    ) {
      shown[field] = value;
    }
  }
  return shown;
}
