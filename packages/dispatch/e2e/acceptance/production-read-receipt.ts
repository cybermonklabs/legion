import { createHash } from "node:crypto";

export const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;
export const issueKey = /^[A-Z][A-Z0-9_]*-[1-9][0-9]*$/u;
export const sha = /^[0-9a-f]{64}$/u;
export const maxEvidenceBytes = 16 * 1024 * 1024;
export const schema = 1;

export class UnknownEvidence extends Error {}

export function requireEvidence(value: unknown, reason: string): asserts value {
  if (!value) throw new UnknownEvidence(reason);
}

export function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function matches(value: unknown, pattern: RegExp): value is string {
  return typeof value === "string" && pattern.test(value);
}

export const releaseCommitPattern = /^[0-9a-f]{40}$/u;

export function digest(content: string | Uint8Array) {
  return createHash("sha256").update(content).digest("hex");
}

export interface Request {
  schema: 1;
  runId: string;
  scenarioSha256: string;
  sqlSha256: string;
  readOrigin: string;
  issue: string | null;
}

type ReadRequest = Omit<Request, "scenarioSha256"> & { phase?: string };

export function namesFor(request: ReadRequest, attempt: number) {
  const stem = `safe-delete-${request.runId}-${attempt}`;
  const kind = "phase" in request ? `registry-${request.phase}` : "doc-updates";
  const requestName = `${stem}-${kind}-read.sql`;
  const outputName = `${stem}-${kind}-output.json`;
  const requestSlug = requestName.replace(".", "-");
  const outputSlug = outputName.replace(".", "-");
  return {
    requestName,
    outputName,
    requestSlug,
    outputSlug,
    requestRef:
      request.issue === null
        ? requestSlug
        : `dispatch://${request.issue}/artifact/${requestSlug}@v1`,
    outputRef:
      request.issue === null ? outputSlug : `dispatch://${request.issue}/artifact/${outputSlug}@v1`,
  };
}

export interface Receipt {
  schema: 1;
  runId: string;
  readOrigin: string;
  requestRef: string;
  outputRef: string;
  sqlSha256: string;
  psqlStatus: number;
  stdoutBytes: number;
  stdoutSha256: string;
  retry: "connection_limit" | "statement_timeout" | null;
}

export function readReceipt(value: unknown, request: ReadRequest, attempt: number): Receipt {
  const names = namesFor(request, attempt);
  requireEvidence(
    record(value) &&
      value.schema === schema &&
      value.runId === request.runId &&
      value.readOrigin === request.readOrigin &&
      value.requestRef === names.requestRef &&
      value.outputRef === names.outputRef &&
      value.sqlSha256 === request.sqlSha256,
    "the output does not refer to the requested query, run and database origin"
  );
  const { psqlStatus, stdoutBytes, stdoutSha256, retry } = value;
  requireEvidence(
    typeof psqlStatus === "number" &&
      Number.isInteger(psqlStatus) &&
      psqlStatus >= 0 &&
      psqlStatus <= 255 &&
      typeof stdoutBytes === "number" &&
      Number.isSafeInteger(stdoutBytes) &&
      stdoutBytes >= 0 &&
      stdoutBytes <= maxEvidenceBytes &&
      matches(stdoutSha256, sha) &&
      (retry === null ||
        (psqlStatus !== 0 && (retry === "connection_limit" || retry === "statement_timeout"))),
    "the database output has invalid status, length or digest metadata"
  );
  return {
    schema,
    runId: request.runId,
    readOrigin: request.readOrigin,
    requestRef: names.requestRef,
    outputRef: names.outputRef,
    sqlSha256: request.sqlSha256,
    psqlStatus,
    stdoutBytes,
    stdoutSha256,
    retry,
  };
}

export function checkedOutput(receipt: Receipt, bytes: Buffer) {
  requireEvidence(
    receipt.stdoutBytes === bytes.length && receipt.stdoutSha256 === digest(bytes),
    "the saved PostgreSQL stdout does not match its length and digest"
  );
  requireEvidence(receipt.psqlStatus === 0, `psql did not succeed (exit ${receipt.psqlStatus})`);
  return bytes;
}

export function withoutReadCredentials(env: NodeJS.ProcessEnv): NodeJS.ProcessEnv {
  const clean = { ...env };
  for (const name of [
    "DISPATCH_CHECK_BEARER",
    "DISPATCH_TOKEN",
    "DISPATCH_TOKEN_FILE",
    "DISPATCH_CHECK_REGISTRY_DATABASE_URL",
    "DISPATCH_CHECK_DATABASE_URL",
    "DATABASE_URL",
  ]) {
    delete clean[name];
  }
  return clean;
}
