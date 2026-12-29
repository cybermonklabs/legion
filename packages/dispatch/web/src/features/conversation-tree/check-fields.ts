import { blockAttributeLabel, CHECK_WHEN_WORDS } from "../issue-page/page-words";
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
  const label = blockAttributeLabel(name);
  return `${label.charAt(0).toUpperCase()}${label.slice(1)}`;
}

export function checkFields(attributes: Readonly<Record<string, string>>): readonly FieldLine[] {
  const whenWords: Readonly<Record<string, string>> = CHECK_WHEN_WORDS;
  const lines: FieldLine[] = [];
  for (const name of CHECK_FIELD_ORDER) {
    const value = attributes[name]?.trim();
    if (value === undefined || value === "") continue;
    if (name === "when" && value === DEFAULT_WHEN) continue;
    lines.push({
      label: name === "negative_control" ? TREE_WORDS.fields.failsWhen : fieldLabel(name),
      name,
      value: name === "when" ? (whenWords[value] ?? value) : value,
    });
  }
  return lines;
}
