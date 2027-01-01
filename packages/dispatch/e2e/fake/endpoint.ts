import type { PathsOf, Result } from "../../web/src/api/paths";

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

/** A path segment as Go's router reads it: percent-decoded after the path is split, so `%70`
 *  is `p` and `%2F` stays inside its segment. A segment with a malformed escape stays as sent. */
export function segmentOf(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

/** The segments of a request path as Go's router reads them (`segmentOf`). */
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
      return parameter(part) === undefined ? part === value : value !== undefined && value !== "";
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

export interface Unanswered {
  readonly unanswered: string;
}

export const NO_ENDPOINT = "no endpoint takes this request";

/** The answer the endpoints give `ask` in `world`, or why none does. Each transport (the
 *  Playwright routes of `e2e/stub/fixtures/fixtured.ts` and the dev server of `server.ts`) calls
 *  this, so the two answer a request the same way. */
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
