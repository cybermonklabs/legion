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
const TASK_FILE = "task.json";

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
  readonly method: string;
  readonly path: string;
  readonly body: string;
  readonly own_job: boolean;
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
  readonly method: string;
  readonly path: string;
  readonly body: string;
  readonly own_job?: boolean;
  readonly issue: string;
  readonly attempt: string;
  readonly launch: number;
  readonly binding_id: string;
  readonly session: string;
  readonly saved_at: string;
  readonly number?: number;
}

export interface SavedAnswer {
  readonly status: number;
  readonly body: string;
  readonly at: string;
}

export const SAVED_REQUEST_SIZE_LIMIT = 983_040;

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

const ALLOWED_WAIT_PATTERN =
  /^\/api\/v2\/issues\/[A-Z][A-Z0-9]*-\d+\/workflow\/waits\/[a-zA-Z0-9][a-zA-Z0-9._-]*$/;

export function waitPath(issue: string, key: string): string {
  return `/api/v2/issues/${encodeURIComponent(issue)}/workflow/waits/${encodeURIComponent(key)}`;
}

export function isAllowedWaitPath(path: string): boolean {
  return ALLOWED_WAIT_PATTERN.test(path);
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

export function writeAtomicSync(filePath: string, content: string): void {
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

function maxSavedNumber(savedDir: string): number {
  if (!existsSync(savedDir)) return 0;
  let max = 0;
  for (const file of readdirSync(savedDir)) {
    if (!file.endsWith(".json") || file.endsWith(".answer.json") || file.endsWith(".tmp")) {
      continue;
    }
    if (file === TASK_FILE) continue;
    const filePath = join(savedDir, file);
    try {
      const request = readSavedRequest(filePath);
      if (request.kind !== "report" && request.kind !== "wait") continue;
      const n = request.number;
      if (typeof n === "number" && Number.isInteger(n) && n > max) {
        max = n;
      }
    } catch {}
  }
  return max;
}

export function saveRequest(savedDir: string, request: SavedRequestFields): SavedRequest {
  if (!isSafeKey(request.key)) {
    throw new Error(`key is not a safe filename component: ${JSON.stringify(request.key)}`);
  }
  const maxNumber = maxSavedNumber(savedDir);
  if (maxNumber >= Number.MAX_SAFE_INTEGER) {
    throw new Error(
      `saved request number would exceed Number.MAX_SAFE_INTEGER; directory has a file numbered ${maxNumber}`
    );
  }
  const number = maxNumber + 1;
  const saved: SavedRequest = { v: SAVED_VERSION, ...request, number };
  const content = `${JSON.stringify(saved)}\n`;
  const byteLength = Buffer.byteLength(content, "utf8");
  if (byteLength > SAVED_REQUEST_SIZE_LIMIT) {
    throw new Error(
      `saved request is ${byteLength} bytes, which exceeds the ${SAVED_REQUEST_SIZE_LIMIT} byte limit`
    );
  }
  writeAtomicSync(savedRequestFile(savedDir, request.key), content);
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
    "method",
    "path",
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
    if (file === TASK_FILE) {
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
    if (file === TASK_FILE) {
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
    if (file === TASK_FILE) {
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

function compareSavedOrder(a: SavedRequest, b: SavedRequest): number {
  const na = a.number ?? 0;
  const nb = b.number ?? 0;
  if (na !== nb) return na - nb;
  if (a.saved_at < b.saved_at) return -1;
  if (a.saved_at > b.saved_at) return 1;
  if (a.key < b.key) return -1;
  if (a.key > b.key) return 1;
  return 0;
}

function reportDoesNotCount(savedDir: string, request: SavedRequest): boolean {
  const answer = readSavedAnswer(savedDir, request.key);
  if (answer === undefined) {
    return true;
  }
  if (answer.status < 200 || answer.status >= 300) {
    return true;
  }
  if (isHistoricalStatus(answer.body)) {
    return true;
  }
  return false;
}

export function newestUncountedReport(
  savedDir: string,
  attempt: string,
  currentLaunch: number
): string | undefined {
  if (!existsSync(savedDir)) return undefined;
  const candidates: Array<{ path: string; request: SavedRequest }> = [];
  for (const file of readdirSync(savedDir)) {
    if (!file.endsWith(".json") || file.endsWith(".answer.json") || file.endsWith(".tmp")) {
      continue;
    }
    if (file === TASK_FILE) continue;
    const filePath = join(savedDir, file);
    try {
      const request = readSavedRequest(filePath);
      if (request.kind !== "report") continue;
      if (request.attempt !== attempt) continue;
      if (request.launch >= currentLaunch) continue;
      if (!reportDoesNotCount(savedDir, request)) continue;
      candidates.push({ path: filePath, request });
    } catch {}
  }
  if (candidates.length === 0) return undefined;
  candidates.sort((a, b) => compareSavedOrder(a.request, b.request));
  return candidates[candidates.length - 1]!.path;
}

export function newestEarlierWait(
  savedDir: string,
  attempt: string,
  currentLaunch: number
): string | undefined {
  if (!existsSync(savedDir)) return undefined;
  const candidates: Array<{ path: string; request: SavedRequest }> = [];
  for (const file of readdirSync(savedDir)) {
    if (!file.endsWith(".json") || file.endsWith(".answer.json") || file.endsWith(".tmp")) {
      continue;
    }
    if (file === TASK_FILE) continue;
    const filePath = join(savedDir, file);
    try {
      const request = readSavedRequest(filePath);
      if (request.kind !== "wait") continue;
      if (request.attempt !== attempt) continue;
      if (request.launch >= currentLaunch) continue;
      candidates.push({ path: filePath, request });
    } catch {}
  }
  if (candidates.length === 0) return undefined;
  candidates.sort((a, b) => compareSavedOrder(a.request, b.request));
  return candidates[candidates.length - 1]!.path;
}

export function removeSavedPair(savedDir: string, key: string): void {
  rmSync(savedRequestFile(savedDir, key), { force: true });
  rmSync(savedAnswerFile(savedDir, key), { force: true });
}

export interface TaskFile {
  readonly state: "started" | "failed";
  readonly issue?: string;
  readonly task_key?: string;
  readonly attempt?: string;
  readonly launch?: number;
  readonly binding_id?: string;
  readonly team_run?: string;
  readonly session?: string;
  readonly at?: string;
  readonly reason?: string;
}

export function taskFilePath(savedDir: string): string {
  return join(savedDir, TASK_FILE);
}

export function readTaskFile(savedDir: string): TaskFile | undefined {
  const filePath = taskFilePath(savedDir);
  if (!existsSync(filePath)) return undefined;
  try {
    const text = readFileSync(filePath, "utf8");
    const parsed: unknown = JSON.parse(text);
    if (typeof parsed !== "object" || parsed === null) return undefined;
    const obj = parsed as Record<string, unknown>;
    if (obj["state"] !== "started" && obj["state"] !== "failed") return undefined;
    return parsed as TaskFile;
  } catch {
    return undefined;
  }
}

export function writeTaskFile(savedDir: string, state: TaskFile): void {
  writeAtomicSync(taskFilePath(savedDir), `${JSON.stringify(state)}\n`);
}

export function isTaskJsonFile(filename: string): boolean {
  return filename === TASK_FILE;
}
