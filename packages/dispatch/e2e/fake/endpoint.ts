import { STATUS_CODES } from "node:http";
import type { ErrorBody } from "@legion/contracts";
import { IDEMPOTENCY_ANSWER_NOT_KEPT } from "@legion/contracts/dispatch-api-constants";
import type { Problem } from "@legion/contracts/dispatch-api-v2";

import type { PathsOf, Result } from "../../web/src/api/paths";

import type { World } from "./world";

export const MAX_INTEGER_COLUMN = 2_147_483_647;

export interface Ask {
  readonly method: string;
  readonly path: string;
  readonly query: URLSearchParams;
  readonly body: Buffer | null;
  readonly headers: Headers;
}

export interface Answer {
  readonly status: number;
  readonly body: unknown;
  readonly headers?: Record<string, string>;
}

export interface Endpoint {
  readonly method: string;
  readonly path: string;
  readonly queries?: readonly string[];
  answer(world: World, ask: Ask): Answer;
}

export function answers(body: unknown, status = 200): Answer {
  return { body, status };
}

export function refusal(code: string, error: string, status: number): Answer {
  return answers({ code, error } satisfies ErrorBody, status);
}

const PROBLEM_TYPE_BASE = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/";

const GO_STATUS_TEXT: Readonly<Record<number, string>> = {
  413: "Request Entity Too Large",
  414: "Request URI Too Long",
  416: "Requested Range Not Satisfiable",
  418: "I'm a teapot",
  509: "",
};

export function problemRefusal(code: string, error: string, status: number): Answer {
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
    } satisfies Problem,
    headers: { "content-type": "application/problem+json" },
    status,
  };
}

export function getEndpoint<Path extends PathsOf<"get">>(
  path: Path,
  body: (world: World, ask: Ask) => Result<Path, "get">,
  queries: readonly string[] = []
): Endpoint {
  return {
    answer: (world, ask) => answers(body(world, ask)),
    method: "GET",
    path,
    queries,
  };
}

export class UnmodelledRequest extends Error {}

export class UnmodelledQuery extends UnmodelledRequest {}

function parameter(segment: string): string | undefined {
  return /^\{([^{}]+)\}$/u.exec(segment)?.[1];
}

export function segmentOf(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

export function segmentsOf(path: string): string[] {
  return path.split("/").map(segmentOf);
}

export function taken(
  endpoint: Pick<Endpoint, "method" | "path">,
  ask: Pick<Ask, "method" | "path">
): boolean {
  if (endpoint.method !== ask.method) return false;
  const wanted = endpoint.path.split("/");
  const given = segmentsOf(ask.path);
  return (
    wanted.length === given.length &&
    wanted.every((part, index) => {
      const value = given[index];
      return parameter(part) === undefined
        ? segmentOf(part) === value
        : value !== undefined && value !== "";
    })
  );
}

export function named(endpoint: Endpoint, ask: Ask): Record<string, string> {
  const given = segmentsOf(ask.path);
  const found: Record<string, string> = {};
  for (const [index, part] of endpoint.path.split("/").entries()) {
    const name = parameter(part);
    const value = given[index];
    if (name !== undefined && value !== undefined) found[name] = value;
  }
  return found;
}

export function modelled(endpoint: Endpoint, ask: Ask): void {
  const allowed = new Set(endpoint.queries ?? []);
  const unmodelled = [...new Set(ask.query.keys())].filter((name) => !allowed.has(name));
  if (unmodelled.length > 0) {
    throw new UnmodelledQuery(`unmodelled query: ${unmodelled.sort().join(", ")}`);
  }
}

export function singleQuery(ask: Ask, name: string): string | undefined {
  const values = ask.query.getAll(name);
  if (values.length > 1)
    throw new UnmodelledQuery(`query parameter ${name} must occur once at most`);
  return values[0];
}

export function isJsonObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function jsonBody(ask: Ask): Record<string, unknown> {
  let input: unknown;
  try {
    input = JSON.parse(ask.body?.toString("utf8") ?? "");
  } catch {
    throw new UnmodelledRequest("expected a JSON body");
  }
  if (!isJsonObject(input)) throw new UnmodelledRequest("expected a JSON object");
  return input;
}

export interface Unanswered {
  readonly unanswered: string;
}

export const NO_ENDPOINT = "no endpoint takes this request";

export function respond(
  endpoints: readonly Endpoint[],
  world: World,
  ask: Ask
): Answer | Unanswered {
  const endpoint = endpoints.find((candidate) => taken(candidate, ask));
  if (endpoint === undefined) return { unanswered: NO_ENDPOINT };
  try {
    modelled(endpoint, ask);
    return endpoint.answer(world, ask);
  } catch (error) {
    if (error instanceof UnmodelledRequest) return { unanswered: error.message };
    throw error;
  }
}
