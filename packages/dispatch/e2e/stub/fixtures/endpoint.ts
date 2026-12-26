import type { World } from "./world";

export interface Ask {
  readonly method: string;
  readonly path: string;
  readonly query: URLSearchParams;
}

export interface Answer {
  readonly status: number;
  readonly body: unknown;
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

export class UnmodelledQuery extends Error {}

export function taken(endpoint: Endpoint, ask: Ask): boolean {
  if (endpoint.method !== ask.method) return false;
  const wanted = endpoint.path.split("/").filter((part) => part !== "");
  const given = ask.path.split("/").filter((part) => part !== "");
  if (wanted.length !== given.length) return false;
  return wanted.every(
    (part, at) => (part.startsWith("{") && part.endsWith("}")) || part === given[at]
  );
}

export function named(endpoint: Endpoint, ask: Ask): Record<string, string> {
  const wanted = endpoint.path.split("/").filter((part) => part !== "");
  const given = ask.path.split("/").filter((part) => part !== "");
  const found: Record<string, string> = {};
  wanted.forEach((part, at) => {
    if (part.startsWith("{") && part.endsWith("}")) {
      found[part.slice(1, -1)] = given[at] ?? "";
    }
  });
  return found;
}

export function modelled(endpoint: Endpoint, ask: Ask): void {
  const allowed = new Set(endpoint.queries ?? []);
  const unmodelled = [...ask.query.keys()].filter((name) => !allowed.has(name));
  if (unmodelled.length === 0) return;
  throw new UnmodelledQuery(
    `${endpoint.method} ${endpoint.path} does not model the query ${unmodelled.sort().join(", ")}, ` +
      `which the page sent. Answer it in the endpoint's own file, or say in the row what it ` +
      `should read, rather than letting the endpoint guess.`
  );
}
