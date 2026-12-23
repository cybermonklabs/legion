import type { GoingBlockData } from "../../../api/types";
import { PROPERTY_LABELS } from "../../issue-page/property-labels";
import { laneLabel, statusText } from "../../project/board-model";

export type BlockOf<K extends GoingBlockData["kind"]> = Extract<GoingBlockData, { kind: K }>;

const NAMING_FIELDS = ["title", "name", "login", "key"] as const;

function isScalar(value: unknown): value is string | number | boolean {
  return typeof value === "string" || typeof value === "number" || typeof value === "boolean";
}

export function cellText(value: unknown): string {
  if (value === null || value === undefined) {
    return "";
  }
  if (isScalar(value)) {
    return String(value);
  }
  if (Array.isArray(value) && value.every(isScalar)) {
    return value.map(String).join(", ");
  }
  if (typeof value === "object" && !Array.isArray(value)) {
    for (const field of NAMING_FIELDS) {
      const words = (value as Readonly<Record<string, unknown>>)[field];
      if (typeof words === "string" && words !== "") return words;
    }
  }
  return JSON.stringify(value);
}

export function columnText(column: string, value: unknown): string {
  if (column === "priority") {
    if (typeof value === "number" && Number.isInteger(value) && value >= 0) return `P${value}`;
    if (value === "none" || value === null) return laneLabel(null);
  }
  if (column === "status" && typeof value === "string" && value !== "") {
    return statusText(value);
  }
  return cellText(value);
}

export function columnWords(column: string): string {
  const named = (PROPERTY_LABELS as Readonly<Record<string, string>>)[column];
  if (named !== undefined) return named;
  const words = column.replaceAll("_", " ");
  return `${words.charAt(0).toUpperCase()}${words.slice(1)}`;
}

export function cellNumber(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

const CLOCK = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" });

export function clockWords(at: number): string {
  return CLOCK.format(at);
}
