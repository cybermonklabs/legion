import { STATUS_CODES } from "node:http";
import { IDEMPOTENCY_ANSWER_NOT_KEPT } from "@legion/contracts/dispatch-api-constants";

import { type Answer, isJsonObject, segmentOf } from "./endpoint";
import { mountedRoute } from "./request-keys";

export const INTERNAL_API_ROOT = "/api/internal";
const PROBLEM_ROOTS = ["/api/v2", INTERNAL_API_ROOT];
const PROBLEM_TYPE_BASE = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/";

const GO_STATUS_TEXT: Readonly<Record<number, string>> = {
  413: "Request Entity Too Large",
  414: "Request URI Too Long",
  416: "Requested Range Not Satisfiable",
  418: "I'm a teapot",
  509: "",
};

export function contractPathOf(path: string): string {
  const [, namespace, version, ...tail] = path.split("/");
  if (namespace === undefined || version === undefined || segmentOf(namespace) !== "api") {
    return path;
  }
  const decoded = segmentOf(version);
  if (decoded.includes("/")) return path;
  return ["", "api", decoded, ...tail].join("/");
}

export function refusalFor(
  method: string,
  path: string,
  code: string,
  error: string,
  status: number
): Answer {
  const contractPath = contractPathOf(path);
  const problem =
    mountedRoute(method, contractPath)?.problem ??
    PROBLEM_ROOTS.some((root) => contractPath === root || contractPath.startsWith(`${root}/`));
  if (!problem) return { body: { code, error }, status };
  return {
    body: {
      type: `${PROBLEM_TYPE_BASE}#${code.toLowerCase()}`,
      title:
        code === IDEMPOTENCY_ANSWER_NOT_KEPT
          ? "Answer Not Kept"
          : (GO_STATUS_TEXT[status] ?? STATUS_CODES[status] ?? ""),
      status,
      detail: error,
      code,
      error,
    },
    headers: { "content-type": "application/problem+json" },
    status,
  };
}

export function asRefused(method: string, path: string, answer: Answer): Answer {
  const { body, headers, status } = answer;
  if (status < 400 || headers !== undefined || !isJsonObject(body)) return answer;
  const { code, error, ...rest } = body;
  return typeof code === "string" && typeof error === "string" && Object.keys(rest).length === 0
    ? refusalFor(method, path, code, error, status)
    : answer;
}
