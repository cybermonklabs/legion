import { attributeLabel, CHECK_WHEN_TEXT } from "../issue-page/attribute-words";
import { CONSTRAINT_FIELDS } from "./read-node";
import { TREE_WORDS } from "./tree-words";

const DEFAULT_WHEN = "before_merge";

const CHECK_FIELD_ORDER = [
  "negative_control",
  "when",
  "surface",
  "run",
  "ci_check",
  "subject",
  "program",
  "ci_repo",
  "branches",
  "statement",
  "procedure",
  "runner",
  "selector",
  "job",
  "time_limit",
  "base",
  "removes",
] as const;

export interface FieldLine {
  readonly name: string;
  readonly label: string;
  readonly value: string;
}

export function fieldLabel(name: string): string {
  const label = attributeLabel(name);
  return `${label.charAt(0).toUpperCase()}${label.slice(1)}`;
}

export function checkFields(attributes: Readonly<Record<string, string>>): readonly FieldLine[] {
  const whenWords: Readonly<Record<string, string>> = CHECK_WHEN_TEXT;
  const lines: FieldLine[] = [];
  for (const name of CHECK_FIELD_ORDER) {
    const value = attributes[name]?.trim();
    if (value === undefined || value === "") continue;
    if (name === "when" && value === DEFAULT_WHEN) continue;
    lines.push({
      label: name === "negative_control" ? TREE_WORDS.fields.failsWhen : fieldLabel(name),
      name,
      value:
        name === "when" && Object.hasOwn(whenWords, value) ? (whenWords[value] ?? value) : value,
    });
  }
  return lines;
}

export function constraintFields(
  attributes: Readonly<Record<string, string>>,
  words: string
): readonly FieldLine[] {
  return CONSTRAINT_FIELDS.flatMap((name) => {
    const value = attributes[name]?.trim();
    return value === undefined || value === "" || value === words.trim()
      ? []
      : [{ label: fieldLabel(name), name, value }];
  });
}
