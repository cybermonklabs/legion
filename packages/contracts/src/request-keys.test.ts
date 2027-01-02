import { expect, test } from "bun:test";

import document from "../schemas/dispatch-openapi-v2.json";
import {
  IDEMPOTENCY_KEY_HEADER,
  putOrDeleteReadsKey,
  UNKEYED_V2_ROUTES,
} from "./dispatch-api-constants";

interface Operation {
  readonly parameters?: readonly { readonly in: string; readonly name: string }[];
}

const PATHS = document.paths as unknown as Readonly<
  Record<string, Readonly<Partial<Record<string, Operation>>>>
>;

const CHANGES = Object.entries(PATHS).flatMap(([route, operations]) =>
  (["put", "delete"] as const).flatMap((method) => {
    const operation = operations[method];
    if (operation === undefined) return [];
    const reads = (operation.parameters ?? []).some(
      (parameter) => parameter.in === "header" && parameter.name === IDEMPOTENCY_KEY_HEADER
    );
    return [{ method, reads, route }];
  })
);

const sentTo = (route: string): string => route.replaceAll(/\{[^}]+\}/g, "a%2Fvalue");

test("a PUT or DELETE to /api/v2 is keyed exactly where its operation declares the key's header", () => {
  expect(CHANGES.some(({ reads }) => reads)).toBe(true);
  expect(
    CHANGES.filter(({ reads, route }) => putOrDeleteReadsKey(sentTo(route)) !== reads).map(
      ({ method, reads, route }) => `${method} ${route} ${reads ? "reads" : "ignores"} the key`
    )
  ).toEqual([]);
});

test("the list of routes that ignore the key names no route without such a PUT or DELETE", () => {
  const ignoring = new Set(CHANGES.filter(({ reads }) => !reads).map(({ route }) => route));
  expect([...UNKEYED_V2_ROUTES].sort()).toEqual([...ignoring].sort());
});

test("each PATCH under /api/v2 reads a key", () => {
  const patches = Object.entries(PATHS).flatMap(([route, { patch }]) =>
    patch === undefined ? [] : [{ parameters: patch.parameters ?? [], route }]
  );
  expect(patches.length).toBeGreaterThan(5);
  expect(
    patches.filter(
      ({ parameters }) =>
        !parameters.some(
          ({ in: place, name }) => place === "header" && name === IDEMPOTENCY_KEY_HEADER
        )
    )
  ).toEqual([]);
});

test("a query is no part of the route, a longer path is another route, and /api/v1 reads no key", () => {
  expect({
    longer: putOrDeleteReadsKey("/api/v2/settings/delivery/history"),
    query: putOrDeleteReadsKey("/api/v2/settings/delivery?session=planner"),
    v1: putOrDeleteReadsKey("/api/v1/settings/new-issue"),
    v2: putOrDeleteReadsKey("/api/v2/settings/new-issue"),
  }).toEqual({ longer: true, query: false, v1: false, v2: true });
});
