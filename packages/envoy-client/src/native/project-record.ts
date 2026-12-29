const MAX_BYTES = 64 * 1_024;

/** The library's own record of the session's projects. The host saves it whole, reads nothing in it and gives it back unchanged. */
export type ProjectRecord = string;

/** A time in which mail of one project can be missing, or without `project` mail of nobody knows which. Without `until` it goes on. */
export interface ProjectLoss {
  readonly project?: string;
  readonly since: number;
  readonly until?: number;
  readonly [field: string]: unknown;
}

/** What a `ProjectRecord` says. A field that this build does not know is kept. */
export interface ProjectLosses {
  readonly losses: readonly ProjectLoss[];
  readonly [field: string]: unknown;
}

function isObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function isLoss(value: unknown): value is ProjectLoss {
  return (
    isObject(value) &&
    typeof value.since === "number" &&
    (value.project === undefined || typeof value.project === "string") &&
    (value.until === undefined || typeof value.until === "number")
  );
}

function fits(text: string): boolean {
  return new TextEncoder().encode(text).length <= MAX_BYTES;
}

export function decodeProjectRecord(text: ProjectRecord): ProjectLosses | "lost" {
  if (!fits(text)) return "lost";
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return "lost";
  }
  return isObject(value) && Array.isArray(value.losses) && value.losses.every(isLoss)
    ? { ...value, losses: value.losses }
    : "lost";
}

export function encodeProjectRecord(record: ProjectLosses): ProjectRecord {
  const text = JSON.stringify(record);
  if (!fits(text)) throw new Error("a project record is above 64 KiB");
  return text;
}

/**
 * The record as it can be saved. One above the bound gives up the losses that have ended, which the host has heard,
 * then the names of the open ones, so that the host hears of one loss without a name, and last what it does not know.
 */
export function fitted(record: ProjectLosses): ProjectLosses {
  const open = record.losses.filter(({ until }) => until === undefined);
  const nameless =
    open.length === 0 ? [] : [{ since: Math.min(...open.map(({ since }) => since)) }];
  const smaller = [
    { ...record, losses: open },
    { ...record, losses: nameless },
  ].find((one) => fits(JSON.stringify(one)));
  return fits(JSON.stringify(record)) ? record : (smaller ?? { losses: nameless });
}
