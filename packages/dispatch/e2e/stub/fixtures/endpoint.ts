import type { PathsOf, Result } from "../../../web/src/api/paths";
import { ISSUE_DETAILS } from "../../../web/src/api/types";

import type { World } from "./world";

export interface Ask {
  readonly method: string;
  readonly path: string;
  readonly query: URLSearchParams;
  readonly body: Buffer | null;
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

export function taken(endpoint: Endpoint, ask: Ask): boolean {
  if (endpoint.method !== ask.method) return false;
  const wanted = endpoint.path.split("/");
  const given = ask.path.split("/");
  return (
    wanted.length === given.length &&
    wanted.every((part, index) => {
      const value = given[index];
      return parameter(part) === undefined ? part === value : value !== undefined && value !== "";
    })
  );
}

export function named(endpoint: Endpoint, ask: Ask): Record<string, string> {
  const given = ask.path.split("/");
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

export function readsIssueDetails(ask: Ask): void {
  if (ask.query.getAll("include").join() !== ISSUE_DETAILS.join()) {
    throw new UnmodelledQuery(`expected include=${ISSUE_DETAILS.join("&include=")}`);
  }
}

export function singleQuery(ask: Ask, name: string): string | undefined {
  const values = ask.query.getAll(name);
  if (values.length > 1)
    throw new UnmodelledQuery(`query parameter ${name} must occur once at most`);
  return values[0];
}
