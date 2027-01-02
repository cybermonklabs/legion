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

import {
  LAUNCHER_SAVED_ANSWER_SUFFIX,
  LAUNCHER_SAVED_REQUEST_SUFFIX,
  LauncherSavedAnswerSchema,
  type LauncherSavedReport,
  LauncherSavedReportSchema,
  type LauncherSavedWait,
  LauncherSavedWaitSchema,
  LauncherTaskStateSchema,
  LAUNCHER_SAVED_REQUEST_BYTES as SAVED_REQUEST_SIZE_LIMIT,
  LAUNCHER_SAVED_VERSION as SAVED_VERSION,
  type LauncherSavedAnswer as SavedAnswer,
  type LauncherSavedRequest as SavedRequest,
  LAUNCHER_TASK_FILE as TASK_FILE,
  type LauncherTaskState as TaskFile,
} from "@legion/contracts/launcher";

import { hasErrnoCode } from "./errors";

export { SAVED_REQUEST_SIZE_LIMIT, type SavedAnswer, type SavedRequest };
export type SavedReportFields = Omit<LauncherSavedReport, "v" | "number">;
export type SavedWaitFields = Omit<LauncherSavedWait, "v" | "number">;
export type SavedRequestFields = SavedReportFields | SavedWaitFields;
const PRIVATE_DIR = 0o700;
const PRIVATE_FILE = 0o600;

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

function savedRequestFile(savedDir: string, key: string): string {
  return join(savedDir, key + LAUNCHER_SAVED_REQUEST_SUFFIX);
}

function savedAnswerFile(savedDir: string, key: string): string {
  return join(savedDir, key + LAUNCHER_SAVED_ANSWER_SUFFIX);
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
  const directory = openSync(dir, "r");
  try {
    writeFileSync(temporary, content, { mode: PRIVATE_FILE });
    syncFd(temporary);
    renameSync(temporary, filePath);
    fdatasyncSync(directory);
  } catch (error) {
    rmSync(temporary, { force: true });
    throw error;
  } finally {
    closeSync(directory);
  }
}

export function newIdempotencyKey(): string {
  return Bun.randomUUIDv7();
}

export class UnsafeSequence extends Error {}

function* savedRequests(savedDir: string) {
  let files: string[];
  try {
    files = readdirSync(savedDir);
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return;
    throw error;
  }
  for (const file of files) {
    if (
      file === TASK_FILE ||
      !file.endsWith(LAUNCHER_SAVED_REQUEST_SUFFIX) ||
      file.endsWith(LAUNCHER_SAVED_ANSWER_SUFFIX)
    )
      continue;
    const path = join(savedDir, file);
    try {
      const request = readSavedRequest(path);
      if (file === request.key + LAUNCHER_SAVED_REQUEST_SUFFIX) yield { path, request };
    } catch (error) {
      if (error instanceof UnsafeSequence) throw error;
    }
  }
}

function maxSavedNumber(savedDir: string): number {
  let max = 0;
  for (const { request } of savedRequests(savedDir)) max = Math.max(max, request.number ?? 0);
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
  validRequest(saved);
  writeAtomicSync(savedRequestFile(savedDir, request.key), content);
  return saved;
}

function validRequest(parsed: unknown): SavedRequest {
  if (typeof parsed !== "object" || parsed === null)
    throw new Error("saved request is not an object");
  const schema =
    "kind" in parsed && parsed.kind === "wait"
      ? LauncherSavedWaitSchema
      : LauncherSavedReportSchema;
  const result = schema.safeParse(parsed);
  if (!result.success) {
    if (
      "number" in parsed &&
      typeof parsed.number === "number" &&
      parsed.number > Number.MAX_SAFE_INTEGER &&
      schema.safeParse({ ...parsed, number: 1 }).success
    )
      throw new UnsafeSequence("saved request number exceeds Number.MAX_SAFE_INTEGER");
    const field = result.error.issues[0]?.path[0];
    if (typeof field === "string" && !(field in parsed))
      throw new Error(`saved request missing field ${field}`);
    throw new Error(`invalid saved request field ${String(field ?? "record")}`);
  }
  const request = result.data;
  if (!isSafeKey(request.key))
    throw new Error("saved request key is not a safe filename component");
  if (request.method !== "PUT") throw new Error("invalid saved request method");
  const expected =
    request.kind === "report"
      ? `/api/v2/issues/${request.issue}/runs/${request.attempt}/reports`
      : waitPath(request.issue, request.key);
  if (
    request.path !== expected ||
    !(request.kind === "report" ? isAllowedReportPath(expected) : isAllowedWaitPath(expected))
  ) {
    throw new Error("invalid saved request path");
  }
  return request;
}

export function readSavedRequest(filePath: string): SavedRequest {
  const bytes = readFileSync(filePath);
  if (bytes.length > SAVED_REQUEST_SIZE_LIMIT) throw new Error("saved request exceeds byte limit");
  return validRequest(JSON.parse(bytes.toString("utf8")));
}

export function saveAnswer(savedDir: string, key: string, answer: SavedAnswer): void {
  if (!isSafeKey(key)) {
    throw new Error(`key is not a safe filename component: ${JSON.stringify(key)}`);
  }
  writeAtomicSync(savedAnswerFile(savedDir, key), `${JSON.stringify(answer)}\n`);
}

export function readSavedAnswer(savedDir: string, key: string): SavedAnswer | undefined {
  if (!isSafeKey(key)) return undefined;
  try {
    const result = LauncherSavedAnswerSchema.safeParse(
      JSON.parse(readFileSync(savedAnswerFile(savedDir, key), "utf8"))
    );
    if (!result.success) return undefined;
    const answer = result.data;
    let code: string | undefined;
    try {
      const body: unknown = JSON.parse(answer.body);
      if (body && typeof body === "object" && "code" in body && typeof body.code === "string")
        code = body.code;
    } catch {}
    return isFinalAnswer(answer.status, code) ? answer : undefined;
  } catch {
    return undefined;
  }
}

export function isFinalAnswer(status: number, code: string | undefined): boolean {
  if (status < 200 || status >= 600 || (status >= 300 && status < 400) || status === 401)
    return false;
  if (status === 403 && code?.trim()) return false;
  if (isKeyCommitted(status, code) || isAnswerNotKept(status, code)) return false;
  return !retriesUnderKey(status, code);
}

export function isKeyCommitted(status: number, code: string | undefined): boolean {
  return status === 409 && code === "KEY_COMMITTED";
}

export function isAnswerNotKept(status: number, code: string | undefined): boolean {
  return status >= 200 && status < 300 && code === "ANSWER_NOT_KEPT";
}

export function listPendingRequests(savedDir: string, kind?: SavedRequest["kind"]): SavedRequest[] {
  const pending: SavedRequest[] = [];
  for (const { request } of savedRequests(savedDir)) {
    if (kind !== undefined && request.kind !== kind) continue;
    if (readSavedAnswer(savedDir, request.key) === undefined) pending.push(request);
  }
  return pending;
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

function acceptedAnswer(savedDir: string, request: SavedRequest): SavedAnswer | undefined {
  const answer = readSavedAnswer(savedDir, request.key);
  if (answer === undefined) {
    return undefined;
  }
  if (answer.status < 200 || answer.status >= 300) {
    return undefined;
  }
  if (isHistoricalStatus(answer.body)) {
    return undefined;
  }
  return answer;
}

export function acceptedReports(
  savedDir: string,
  launch: Pick<SavedRequest, "issue" | "attempt" | "launch">
): { path: string; request: SavedRequest; answer: SavedAnswer }[] {
  const accepted: { path: string; request: SavedRequest; answer: SavedAnswer }[] = [];
  for (const item of savedRequests(savedDir)) {
    const { request } = item;
    if (
      request.kind !== "report" ||
      request.issue !== launch.issue ||
      request.attempt !== launch.attempt ||
      request.launch !== launch.launch
    )
      continue;
    const answer = acceptedAnswer(savedDir, request);
    if (answer !== undefined) accepted.push({ ...item, answer });
  }
  return accepted.sort((a, b) => compareSavedOrder(a.request, b.request));
}

function newestEarlier(
  savedDir: string,
  attempt: string,
  currentLaunch: number,
  kind: SavedRequest["kind"]
): string | undefined {
  let newest: { path: string; request: SavedRequest } | undefined;
  for (const item of savedRequests(savedDir)) {
    const { request } = item;
    if (request.kind !== kind || request.attempt !== attempt || request.launch >= currentLaunch)
      continue;
    if (kind === "report" && acceptedAnswer(savedDir, request) !== undefined) continue;
    if (!newest || compareSavedOrder(request, newest.request) > 0) newest = item;
  }
  return newest?.path;
}

export function newestUncountedReport(savedDir: string, attempt: string, currentLaunch: number) {
  return newestEarlier(savedDir, attempt, currentLaunch, "report");
}

export function newestEarlierWait(savedDir: string, attempt: string, currentLaunch: number) {
  return newestEarlier(savedDir, attempt, currentLaunch, "wait");
}

export function taskFilePath(savedDir: string): string {
  return join(savedDir, TASK_FILE);
}

export function readTaskFile(savedDir: string): TaskFile | undefined {
  const filePath = taskFilePath(savedDir);
  if (!existsSync(filePath)) return undefined;
  try {
    const text = readFileSync(filePath, "utf8");
    return LauncherTaskStateSchema.safeParse(JSON.parse(text)).data;
  } catch {
    return undefined;
  }
}

export function writeTaskFile(savedDir: string, state: TaskFile): void {
  writeAtomicSync(taskFilePath(savedDir), `${JSON.stringify(state)}\n`);
}
