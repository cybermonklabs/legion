import type { PlanRow, PlanValue } from "./run-api";

export type ValueEdits = Readonly<Record<number, Readonly<Record<string, unknown>>>>;

export type ValueInput = "check" | "choice" | "lines" | "number" | "prose" | "text";

const PROSE_NAMES: Readonly<Record<string, true>> = { body: true, text: true };

const PROSE_LENGTH = 120;

export function stable(value: unknown): string {
  return JSON.stringify(value, (_key, inner: unknown) =>
    typeof inner === "object" && inner !== null && !Array.isArray(inner)
      ? Object.fromEntries(
          Object.entries(inner).sort(([left], [right]) => left.localeCompare(right))
        )
      : inner
  );
}

export function valueName(name: string): string {
  return name.replaceAll("_", " ");
}

function valueLabel(name: string): string {
  const words = valueName(name);
  return `${words.charAt(0).toUpperCase()}${words.slice(1)}`;
}

export function valueTitle(value: PlanValue): string {
  return value.label === undefined || value.label === ""
    ? valueLabel(value.name)
    : valueLabel(value.label);
}

export function isProse(value: PlanValue): boolean {
  const words = value.value;
  return (
    typeof words === "string" &&
    (PROSE_NAMES[value.name] === true || words.includes("\n") || words.length > PROSE_LENGTH)
  );
}

export function valueInput(row: PlanRow, value: PlanValue): ValueInput | undefined {
  if (!value.editable || !(row.editable ?? []).includes(value.name)) return undefined;
  if ((value.allowed ?? []).length > 0) return "choice";
  switch (value.type) {
    case "string":
      return isProse(value) ? "prose" : "text";
    case "integer":
    case "number":
      return "number";
    case "boolean":
      return "check";
    case "array":
      return "lines";
    default:
      return undefined;
  }
}

export function inputText(value: PlanValue, edit: unknown): string {
  if (typeof edit === "string") return edit;
  const shown = value.value;
  if (Array.isArray(shown)) return shown.map((item) => String(item)).join("\n");
  return shown === null || shown === undefined ? "" : String(shown);
}

function numbered(text: string): number | undefined {
  const trimmed = text.trim();
  const number = Number(trimmed);
  return trimmed === "" || !Number.isFinite(number) ? undefined : number;
}

export function editedValue(value: PlanValue, edit: unknown): unknown {
  if (edit === undefined) return value.value;
  if (typeof edit !== "string") return edit;
  switch (value.type) {
    case "integer":
    case "number":
      return numbered(edit) ?? edit;
    case "array": {
      const shown = value.value;
      const numbers =
        Array.isArray(shown) && shown.length > 0 && shown.every((item) => typeof item === "number");
      return edit
        .split("\n")
        .map((line) => line.trim())
        .filter((line) => line !== "")
        .map((line) => (numbers ? (numbered(line) ?? line) : line));
    }
    default:
      return edit.trim();
  }
}

export function valueProblem(row: PlanRow, value: PlanValue, edit: unknown): string | undefined {
  const input = valueInput(row, value);
  if (edit === undefined || input === undefined) return undefined;
  const now = editedValue(value, edit);
  const label = valueTitle(value);
  if (input === "number" && value.type === "integer" && !Number.isInteger(now)) {
    return `${label} needs a whole number.`;
  }
  if (input === "number" && typeof now !== "number") return `${label} needs a number.`;
  if (input === "prose" && now === "") return `${label} needs words.`;
  return undefined;
}

export function changedValues(
  row: PlanRow,
  edits: Readonly<Record<string, unknown>> | undefined
): Readonly<Record<string, unknown>> | undefined {
  if (edits === undefined) return undefined;
  const changed: Record<string, unknown> = {};
  for (const value of row.values ?? []) {
    const edit = edits[value.name];
    if (edit === undefined || valueInput(row, value) === undefined) continue;
    const now = editedValue(value, edit);
    if (stable(now) !== stable(value.value)) changed[value.name] = now;
  }
  return Object.keys(changed).length === 0 ? undefined : changed;
}

export function valuesProblem(
  row: PlanRow,
  edits: Readonly<Record<string, unknown>> | undefined
): string | undefined {
  if (edits === undefined) return undefined;
  for (const value of row.values ?? []) {
    const problem = valueProblem(row, value, edits[value.name]);
    if (problem !== undefined) return problem;
  }
  return undefined;
}
