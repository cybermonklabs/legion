// Log lines of codegraph-query: one JSON object per line on stdout. Only the fields below reach a line, each only in its
// own shape, so a token, a query text, a symbol, a path or source can never be written (rulings 102, 145).
import { ACTIONS } from "./argv.mjs";
import { REFUSAL_FIELDS } from "./buckets.mjs";
import { WITHDRAWAL_FIELDS } from "./marks.mjs";

const WORD = /^[a-z][a-z0-9-]{0,39}$/;
const COUNT = (v) => Number.isSafeInteger(v) && v >= 0;

const FIELDS = {
  event: (v) => typeof v === "string" && /^[a-z][a-z0-9.-]{0,39}$/.test(v),
  repositoryId: (v) => Number.isSafeInteger(v) && v > 0,
  commit: (v) => typeof v === "string" && /^[0-9a-f]{40}$/.test(v),
  requestedCommit: (v) => typeof v === "string" && /^[0-9a-f]{40}$/.test(v),
  action: (v) => ACTIONS.includes(v),
  state: (v) => typeof v === "string" && WORD.test(v),
  reason: (v) => typeof v === "string" && WORD.test(v),
  source: (v) => v === "bucket" || v === "build",
  refKind: (v) => ["default", "branch", "pr", "commit"].includes(v),
  job: (v) => typeof v === "string" && /^[a-z0-9][a-z0-9-]{0,62}$/.test(v),
  status: COUNT,
  exitCode: (v) => v === null || Number.isSafeInteger(v),
  bytes: COUNT,
  count: COUNT,
  ms: COUNT,
  authMs: COUNT,
  port: COUNT,
  compressedBytes: COUNT,
  initMs: COUNT,
  entries: COUNT,
  field: (v) => REFUSAL_FIELDS.includes(v) || WITHDRAWAL_FIELDS.includes(v),
  objectGeneration: (v) =>
    (Number.isSafeInteger(v) && v >= 0) || (typeof v === "string" && /^[0-9]{1,20}$/.test(v)),
  sha256: (v) => typeof v === "string" && /^[0-9a-f]{64}$/.test(v),
  generation: (v) => typeof v === "string" && /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(v),
  bucket: (v) => typeof v === "string" && /^[a-z0-9][a-z0-9._-]{1,221}$/.test(v),
  listed: (v) => v === false, // a build taken back at a start whose Job list failed
  // An error's cause, from errorFields: its class's name, an HTTP status, a system or undici error code.
  errorClass: (v) => typeof v === "string" && /^[A-Z][A-Za-z0-9]{0,39}$/.test(v),
  httpStatus: (v) => Number.isSafeInteger(v) && v >= 100 && v <= 599,
  errno: (v) => typeof v === "string" && /^[A-Z][A-Z0-9_]{1,39}$/.test(v),
};

export function createLogger(write = (line) => process.stdout.write(line)) {
  return (fields) => {
    const row = { t: new Date().toISOString() };
    for (const [key, value] of Object.entries(fields)) if (FIELDS[key]?.(value)) row[key] = value;
    write(`${JSON.stringify(row)}\n`);
  };
}

// The log fields of an error: its class (Error, TypeError, ...), the HTTP status of the reply it reports (a Kubernetes
// API error of kube.mjs carries one), and its code: a Node.js system error's (ECONNREFUSED, ETIMEDOUT, ENOTFOUND, ...)
// or, for fetch's TypeError, undici's on its cause (ECONNREFUSED, UND_ERR_*); a number (a DOMException's code) is no
// code. Never its message, which can name a URL, a path or a repository. The logger drops each field that is missing
// or not of its shape.
export function errorFields(error) {
  return {
    errorClass: error?.constructor?.name,
    httpStatus: error?.status,
    errno: [error?.code, error?.cause?.code].find((code) => typeof code === "string"),
  };
}
