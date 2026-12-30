const MAX_BYTES = 64 * 1_024;

export type ProjectRecord = string;

export interface ProjectLoss {
  readonly project?: string;
  readonly since: number;
  readonly until?: number;
  readonly [field: string]: unknown;
}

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

export function fitted(record: ProjectLosses): ProjectLosses {
  const open = record.losses.filter(({ until }) => until === undefined);
  const nameless =
    open.length === 0 ? [] : [{ since: Math.min(...open.map(({ since }) => since)) }];
  return (
    [record, { ...record, losses: open }, { ...record, losses: nameless }].find((one) =>
      fits(JSON.stringify(one))
    ) ?? { losses: nameless }
  );
}
