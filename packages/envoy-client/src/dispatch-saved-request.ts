import { randomUUID } from "node:crypto";
import {
  closeSync,
  existsSync,
  fdatasyncSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { retriesUnderKey } from "@legion/contracts/dispatch-api-constants";

const SAVED_VERSION = 1;
const PRIVATE_DIR = 0o700;
const PRIVATE_FILE = 0o600;

export interface SavedReportFields {
  readonly key: string;
  readonly kind: "report";
  readonly method: string;
  readonly path: string;
  readonly body: string;
  readonly issue: string;
  readonly attempt: string;
  readonly launch: number;
  readonly binding_id: string;
  readonly session: string;
  readonly saved_at: string;
}

export interface SavedWaitFields {
  readonly key: string;
  readonly kind: "wait";
  readonly body: string;
  readonly issue: string;
  readonly attempt: string;
  readonly launch: number;
  readonly binding_id: string;
  readonly session: string;
  readonly saved_at: string;
}

export type SavedRequestFields = SavedReportFields | SavedWaitFields;

export interface SavedRequest {
  readonly v: typeof SAVED_VERSION;
  readonly key: string;
  readonly kind: "report" | "wait";
  readonly method?: string;
  readonly path?: string;
  readonly body: string;
  readonly issue: string;
  readonly attempt: string;
  readonly launch: number;
  readonly binding_id: string;
  readonly session: string;
  readonly saved_at: string;
}

export interface SavedAnswer {
  readonly status: number;
  readonly body: string;
  readonly at: string;
}

/**
 * Maximum bytes of a saved request file (960 KiB). One line from the launcher to the daemon
 * holds 1 MiB with its frame, and the content goes without new escapes.
 */
export const SAVED_REQUEST_SIZE_LIMIT = 983_040;

/**
 * Whether a 200 response body carries `"status": "historical"`. Dispatch kept the report,
 * but the launch is over, so it does not close the task.
 */
export function isHistoricalStatus(bodyText: string): boolean {
  try {
    const parsed: unknown = JSON.parse(bodyText);
    if (typeof parsed === "object" && parsed !== null && "status" in parsed) {
      return (parsed as Record<string, unknown>)["status"] === "historical";
    }
  } catch {}
  return false;
}

const SAFE_KEY_PATTERN = /^[a-zA-Z0-9][a-zA-Z0-9._-]*$/;

export function isSafeKey(key: string): boolean {
  return SAFE_KEY_PATTERN.test(key) && !key.includes("..");
}

const ALLOWED_REPORT_PATTERN =
  /^\/api\/v2\/issues\/[A-Z][A-Z0-9]*-\d+\/runs\/[A-Za-z0-9][A-Za-z0-9._-]*\/reports?$/;

export function isAllowedReportPath(path: string): boolean {
  return ALLOWED_REPORT_PATTERN.test(path);
}

export function reportPathFields(
  path: string
): { readonly issue: string; readonly attempt: string } | undefined {
  const match = path.match(
    /^\/api\/v2\/issues\/([A-Z][A-Z0-9]*-\d+)\/runs\/([A-Za-z0-9][A-Za-z0-9._-]*)\/reports?$/
  );
  if (match === null) return undefined;
  const issue = match[1];
  const attempt = match[2];
  if (issue === undefined || attempt === undefined) return undefined;
  return { issue, attempt };
}

export function reportReceiptPath(putPath: string): string {
  return putPath.replace(/\/reports$/, "/report");
}

export function reportSubmitPath(savedPath: string): string {
  return savedPath.replace(/\/report$/, "/reports");
}

function savedRequestFile(savedDir: string, key: string): string {
  return join(savedDir, `${key}.json`);
}

function savedAnswerFile(savedDir: string, key: string): string {
  return join(savedDir, `${key}.answer.json`);
}

function syncFd(filePath: string): void {
  const fd = openSync(filePath, "r");
  try {
    fdatasyncSync(fd);
  } finally {
    closeSync(fd);
  }
}

function writeAtomicSync(filePath: string, content: string): void {
  const dir = dirname(filePath);
  mkdirSync(dir, { recursive: true, mode: PRIVATE_DIR });
  const temporary = `${filePath}.${process.pid}.${randomUUID()}.tmp`;
  try {
    writeFileSync(temporary, content, { mode: PRIVATE_FILE });
    syncFd(temporary);
    renameSync(temporary, filePath);
    syncFd(dir);
  } catch (error) {
    rmSync(temporary, { force: true });
    throw error;
  }
}

export function newIdempotencyKey(): string {
  return randomUUID();
}

export function saveRequest(savedDir: string, request: SavedRequestFields): SavedRequest {
  if (!isSafeKey(request.key)) {
    throw new Error(`key is not a safe filename component: ${JSON.stringify(request.key)}`);
  }
  const saved: SavedRequest = { v: SAVED_VERSION, ...request };
  writeAtomicSync(savedRequestFile(savedDir, request.key), `${JSON.stringify(saved)}\n`);
  return saved;
}

export function readSavedRequest(filePath: string): SavedRequest {
  const text = readFileSync(filePath, "utf8");
  const parsed: unknown = JSON.parse(text);
  if (typeof parsed !== "object" || parsed === null) {
    throw new Error(`saved request is not an object: ${filePath}`);
  }
  if (!("v" in parsed) || parsed.v !== SAVED_VERSION) {
    throw new Error(`saved request has unsupported version: ${filePath}`);
  }
  const always = [
    "key",
    "kind",
    "body",
    "issue",
    "attempt",
    "launch",
    "binding_id",
    "session",
    "saved_at",
  ] as const;
  for (const field of always) {
    if (!(field in parsed)) {
      throw new Error(`saved request missing field ${field}: ${filePath}`);
    }
  }
  const record = parsed as Record<string, unknown>;
  if (record["kind"] === "report") {
    if (!("method" in parsed) || !("path" in parsed)) {
      throw new Error(`saved report missing method or path: ${filePath}`);
    }
  }
  const key = record["key"];
  if (typeof key !== "string" || !isSafeKey(key)) {
    throw new Error(`saved request key is not a safe filename component: ${filePath}`);
  }
  return parsed as SavedRequest;
}

export function saveAnswer(savedDir: string, key: string, answer: SavedAnswer): void {
  if (!isSafeKey(key)) {
    throw new Error(`key is not a safe filename component: ${JSON.stringify(key)}`);
  }
  writeAtomicSync(savedAnswerFile(savedDir, key), `${JSON.stringify(answer)}\n`);
}

export function readSavedAnswer(savedDir: string, key: string): SavedAnswer | undefined {
  const filePath = savedAnswerFile(savedDir, key);
  if (!existsSync(filePath)) return undefined;
  const text = readFileSync(filePath, "utf8");
  const parsed: unknown = JSON.parse(text);
  if (typeof parsed !== "object" || parsed === null) return undefined;
  if (!("status" in parsed) || typeof parsed.status !== "number") return undefined;
  if (!("body" in parsed) || typeof parsed.body !== "string") return undefined;
  if (!("at" in parsed) || typeof parsed.at !== "string") return undefined;
  return { status: parsed.status, body: parsed.body, at: parsed.at };
}

export function isFinalAnswer(status: number, code: string | undefined): boolean {
  if (status === 401) return false;
  return !retriesUnderKey(status, code);
}

export function isKeyCommitted(status: number, code: string | undefined): boolean {
  return status === 409 && code === "KEY_COMMITTED";
}

export function isAnswerNotKept(status: number, replayed: boolean, body: unknown): boolean {
  return (
    replayed &&
    status >= 200 &&
    status < 300 &&
    typeof body === "object" &&
    body !== null &&
    Reflect.get(body, "code") === "ANSWER_NOT_KEPT"
  );
}

export function listPendingRequests(savedDir: string): string[] {
  if (!existsSync(savedDir)) return [];
  const files = readdirSync(savedDir);
  const pending: string[] = [];
  for (const file of files) {
    if (!file.endsWith(".json") || file.endsWith(".answer.json") || file.endsWith(".tmp")) {
      continue;
    }
    const key = file.slice(0, -5);
    if (!existsSync(savedAnswerFile(savedDir, key))) {
      pending.push(join(savedDir, file));
    }
  }
  return pending;
}

export function listPendingReports(savedDir: string): string[] {
  if (!existsSync(savedDir)) return [];
  const files = readdirSync(savedDir);
  const result: string[] = [];
  for (const file of files) {
    if (!file.endsWith(".json") || file.endsWith(".answer.json") || file.endsWith(".tmp")) {
      continue;
    }
    const key = file.slice(0, -5);
    if (existsSync(savedAnswerFile(savedDir, key))) continue;
    const filePath = join(savedDir, file);
    try {
      const request = readSavedRequest(filePath);
      if (request.kind === "report") result.push(filePath);
    } catch {}
  }
  return result;
}

export function listPendingWaits(savedDir: string): string[] {
  if (!existsSync(savedDir)) return [];
  const files = readdirSync(savedDir);
  const result: string[] = [];
  for (const file of files) {
    if (!file.endsWith(".json") || file.endsWith(".answer.json") || file.endsWith(".tmp")) {
      continue;
    }
    const key = file.slice(0, -5);
    if (existsSync(savedAnswerFile(savedDir, key))) continue;
    const filePath = join(savedDir, file);
    try {
      const request = readSavedRequest(filePath);
      if (request.kind === "wait") result.push(filePath);
    } catch {}
  }
  return result;
}

export function removeSavedPair(savedDir: string, key: string): void {
  rmSync(savedRequestFile(savedDir, key), { force: true });
  rmSync(savedAnswerFile(savedDir, key), { force: true });
}
