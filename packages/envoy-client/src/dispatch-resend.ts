import { dlopen, FFIType } from "bun:ffi";
import { closeSync, openSync } from "node:fs";
import { dirname } from "node:path";
import { IDEMPOTENCY_REPLAYED_HEADER } from "@legion/contracts/dispatch-api-constants";
import type { RequestCredential } from "./bearer";
import {
  isAllowedReportPath,
  isAnswerNotKept,
  isFinalAnswer,
  isKeyCommitted,
  readSavedAnswer,
  readSavedRequest,
  reportPathFields,
  reportReceiptPath,
  reportSubmitPath,
  type SavedAnswer,
  type SavedRequest,
  saveAnswer,
} from "./dispatch-saved-request";

export const RESEND_COMMAND = "resend";

export interface ResendResult {
  readonly sent: boolean;
  readonly answer: SavedAnswer | undefined;
  readonly alreadyAnswered: boolean;
  readonly refusalReason: string | undefined;
  readonly receiptFetched: boolean;
}

export type ResendCredentialResult =
  | { readonly credential: RequestCredential; readonly dispatchUrl: string }
  | { readonly reason: string };

interface ResendOptions {
  readonly fetchImpl?: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
  readonly credential?: RequestCredential;
  readonly dispatchUrl?: string;
  readonly resolveCredential?: (session: string) => Promise<ResendCredentialResult>;
}

const LOCK_EX = 2;
const LOCK_NB = 4;

let flockFn: ((fd: number, operation: number) => number) | undefined;

function loadFlock(): (fd: number, operation: number) => number {
  if (flockFn !== undefined) return flockFn;
  const lib = process.platform === "darwin" ? "/usr/lib/libSystem.B.dylib" : "libc.so.6";
  flockFn = dlopen(lib, {
    flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 },
  }).symbols.flock;
  return flockFn;
}

function acquireLock(filePath: string): number | undefined {
  const lockPath = `${filePath}.lock`;
  const fd = openSync(lockPath, "a");
  try {
    const flock = loadFlock();
    if (flock(fd, LOCK_EX | LOCK_NB) !== 0) {
      closeSync(fd);
      return undefined;
    }
    return fd;
  } catch {
    try {
      closeSync(fd);
    } catch {}
    return undefined;
  }
}

function releaseLock(fd: number): void {
  try {
    closeSync(fd);
  } catch {}
}

function extractCode(bodyText: string): string | undefined {
  try {
    const parsed: unknown = JSON.parse(bodyText);
    if (typeof parsed === "object" && parsed !== null && "code" in parsed) {
      const code = (parsed as Record<string, unknown>)["code"];
      return typeof code === "string" ? code : undefined;
    }
  } catch {}
  return undefined;
}

async function fetchReceipt(
  saved: SavedRequest,
  credential: RequestCredential,
  dispatchUrl: string,
  fetchFn: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>,
  secrets: Set<string>
): Promise<SavedAnswer> {
  if (saved.path === undefined) throw new Error("fetchReceipt: saved.path is undefined");
  const url = `${dispatchUrl}${reportReceiptPath(saved.path)}`;

  let headers = await credential.headers("GET", url);
  let currentSecret = credential.secret();
  if (currentSecret !== "") secrets.add(currentSecret);

  let response = await fetchFn(url, { method: "GET", headers });

  if (response.status === 401) {
    credential.stale?.(undefined, headers);
    headers = await credential.headers("GET", url);
    currentSecret = credential.secret();
    if (currentSecret !== "") secrets.add(currentSecret);
    response = await fetchFn(url, { method: "GET", headers });
  }

  let body = await response.text();
  for (const s of secrets) {
    body = body.replaceAll(s, "[REDACTED]");
  }
  return {
    status: response.status,
    body,
    at: new Date().toISOString(),
  };
}

export async function resendSavedRequest(
  filePath: string,
  options: ResendOptions
): Promise<ResendResult> {
  let saved: SavedRequest;
  try {
    saved = readSavedRequest(filePath);
  } catch (error) {
    return {
      sent: false,
      answer: undefined,
      alreadyAnswered: false,
      refusalReason: `cannot read saved request: ${error instanceof Error ? error.message : String(error)}`,
      receiptFetched: false,
    };
  }

  if (saved.kind !== "report") {
    return {
      sent: false,
      answer: undefined,
      alreadyAnswered: false,
      refusalReason: `resend refused: only reports can be resent, got ${saved.kind}`,
      receiptFetched: false,
    };
  }

  if (saved.path === undefined || saved.method === undefined) {
    return {
      sent: false,
      answer: undefined,
      alreadyAnswered: false,
      refusalReason: "resend refused: saved report missing method or path",
      receiptFetched: false,
    };
  }

  if (!isAllowedReportPath(saved.path)) {
    return {
      sent: false,
      answer: undefined,
      alreadyAnswered: false,
      refusalReason: `resend refused: ${saved.path} is not in the report endpoint allowlist`,
      receiptFetched: false,
    };
  }

  if (saved.method !== "PUT") {
    return {
      sent: false,
      answer: undefined,
      alreadyAnswered: false,
      refusalReason: `resend refused: report method must be PUT, got ${saved.method}`,
      receiptFetched: false,
    };
  }

  const pathFields = reportPathFields(saved.path);
  if (pathFields !== undefined) {
    if (pathFields.issue !== saved.issue) {
      return {
        sent: false,
        answer: undefined,
        alreadyAnswered: false,
        refusalReason: `resend refused: path issue ${pathFields.issue} does not match saved issue ${saved.issue}`,
        receiptFetched: false,
      };
    }
    if (pathFields.attempt !== saved.attempt) {
      return {
        sent: false,
        answer: undefined,
        alreadyAnswered: false,
        refusalReason: `resend refused: path attempt ${pathFields.attempt} does not match saved attempt ${saved.attempt}`,
        receiptFetched: false,
      };
    }
  }

  const savedDir = dirname(filePath);

  const existing = readSavedAnswer(savedDir, saved.key);
  if (existing !== undefined) {
    return {
      sent: false,
      answer: existing,
      alreadyAnswered: true,
      refusalReason: undefined,
      receiptFetched: false,
    };
  }

  const lockFd = acquireLock(filePath);
  if (lockFd === undefined) {
    return {
      sent: false,
      answer: undefined,
      alreadyAnswered: false,
      refusalReason: "another process holds the lock on this saved request",
      receiptFetched: false,
    };
  }

  const secrets = new Set<string>();
  function redact(text: string): string {
    for (const s of secrets) {
      text = text.replaceAll(s, "[REDACTED]");
    }
    return text;
  }

  let credential: RequestCredential | undefined;
  try {
    const afterLock = readSavedAnswer(savedDir, saved.key);
    if (afterLock !== undefined) {
      return {
        sent: false,
        answer: afterLock,
        alreadyAnswered: true,
        refusalReason: undefined,
        receiptFetched: false,
      };
    }

    if (typeof saved.session !== "string" || saved.session === "") {
      return {
        sent: false,
        answer: undefined,
        alreadyAnswered: false,
        refusalReason: "resend refused: saved report has no session",
        receiptFetched: false,
      };
    }

    let dispatchUrl: string;
    if (options.resolveCredential !== undefined) {
      const resolved = await options.resolveCredential(saved.session);
      if ("reason" in resolved) {
        return {
          sent: false,
          answer: undefined,
          alreadyAnswered: false,
          refusalReason: resolved.reason,
          receiptFetched: false,
        };
      }
      credential = resolved.credential;
      dispatchUrl = resolved.dispatchUrl;
    } else if (options.credential !== undefined && options.dispatchUrl !== undefined) {
      credential = options.credential;
      dispatchUrl = options.dispatchUrl;
    } else {
      return {
        sent: false,
        answer: undefined,
        alreadyAnswered: false,
        refusalReason: "resend refused: no credential provided",
        receiptFetched: false,
      };
    }

    const activeCredential = credential!;
    const url = `${dispatchUrl}${reportSubmitPath(saved.path)}`;
    const fetchFn = options.fetchImpl ?? fetch;

    let authHeaders = await activeCredential.headers(saved.method, url);
    let putSecret = activeCredential.secret();
    if (putSecret !== "") secrets.add(putSecret);

    let response = await fetchFn(url, {
      method: saved.method,
      headers: {
        "Content-Type": "application/json",
        "Idempotency-Key": saved.key,
        ...authHeaders,
      },
      body: saved.body,
    });

    if (response.status === 401) {
      activeCredential.stale?.(undefined, authHeaders);
      authHeaders = await activeCredential.headers(saved.method, url);
      putSecret = activeCredential.secret();
      if (putSecret !== "") secrets.add(putSecret);
      response = await fetchFn(url, {
        method: saved.method,
        headers: {
          "Content-Type": "application/json",
          "Idempotency-Key": saved.key,
          ...authHeaders,
        },
        body: saved.body,
      });
    }

    const responseBody = await response.text();
    const code = extractCode(responseBody);
    const replayed = response.headers.get(IDEMPOTENCY_REPLAYED_HEADER) !== null;
    const now = new Date().toISOString();

    if (isKeyCommitted(response.status, code)) {
      const receipt = await fetchReceipt(saved, activeCredential, dispatchUrl, fetchFn, secrets);
      const receiptCode = extractCode(receipt.body);
      if (isFinalAnswer(receipt.status, receiptCode)) {
        saveAnswer(savedDir, saved.key, receipt);
      }
      return {
        sent: true,
        answer: receipt,
        alreadyAnswered: false,
        refusalReason: undefined,
        receiptFetched: true,
      };
    }

    let parsedBody: unknown;
    try {
      parsedBody = JSON.parse(responseBody);
    } catch {
      parsedBody = undefined;
    }

    if (isAnswerNotKept(response.status, replayed, parsedBody)) {
      const receipt = await fetchReceipt(saved, activeCredential, dispatchUrl, fetchFn, secrets);
      const receiptCode = extractCode(receipt.body);
      if (isFinalAnswer(receipt.status, receiptCode)) {
        saveAnswer(savedDir, saved.key, receipt);
      }
      return {
        sent: true,
        answer: receipt,
        alreadyAnswered: false,
        refusalReason: undefined,
        receiptFetched: true,
      };
    }

    const answer: SavedAnswer = {
      status: response.status,
      body: redact(responseBody),
      at: now,
    };

    if (isFinalAnswer(response.status, code)) {
      saveAnswer(savedDir, saved.key, answer);
    }

    return {
      sent: true,
      answer,
      alreadyAnswered: false,
      refusalReason: undefined,
      receiptFetched: false,
    };
  } catch (error) {
    const catchSecret = credential?.secret() ?? "";
    if (catchSecret !== "") secrets.add(catchSecret);
    const msg = error instanceof Error ? error.message : String(error);
    throw new Error(redact(msg));
  } finally {
    releaseLock(lockFd);
  }
}

export function parseResendArgv(argv: readonly string[]): {
  readonly filePath: string | undefined;
  readonly help: boolean;
} {
  if (argv.length === 0 || argv[0] === "--help") {
    return { filePath: undefined, help: true };
  }
  return { filePath: argv[0], help: false };
}

export function resendHelp(): string {
  return [
    "dispatch resend <file>",
    "",
    "Resend a saved report.",
    "The file must be a saved request JSON created by the dispatch command.",
    "The request is sent with the original Idempotency-Key and identical body bytes.",
    "Only report endpoints are allowed; waits go through declare-wait to the launcher.",
    "On KEY_COMMITTED or ANSWER_NOT_KEPT, reads the receipt with GET.",
    "",
    "The launcher runs this command at each end of a turn, before it passes",
    "start-task on, when an agent ends, when the launcher starts, and before",
    "the disk goes. While there is no final answer, it tries again after a",
    "growing delay, also when the agent is idle. When the agent of that launch",
    "no longer runs, the launcher gives the file to the daemon, which sends",
    "for the original session. The daemon adds the session field; the worker's",
    "own login does not.",
  ].join("\n");
}
