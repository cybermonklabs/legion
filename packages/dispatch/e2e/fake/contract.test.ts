import { expect, test } from "bun:test";

import { contractReader, offContract } from "./contract";

const project = {
  created_at: "2026-01-01T00:00:00.000Z",
  gated_steps: [],
  key: "CORE",
  name: "Core",
  open_asks: 0,
  proven_sessions: false,
  rank_revision: 0,
};

test("an answer that fits its route's schema is on the contract", () => {
  expect(offContract("GET", "/api/v1/projects", 200, [project])).toBeUndefined();
});

test("an answer that breaks its route's schema is off the contract, with the reason", () => {
  expect(offContract("GET", "/api/v1/projects", 200, [{ ...project, key: 7 }])).toMatch(
    /^GET \/api\/v1\/projects 200: the answer fails the contract's schema - .*key/u
  );
});

test("a route the Go route table does not have yet is named as a draft", () => {
  expect(offContract("GET", "/api/v2/sketched-panel", 200, {})).toBe(
    "GET /api/v2/sketched-panel 200: no route of the contract takes this path, so it is a draft route until Dispatch serves it"
  );
});

test("a method the route does not declare is off the contract", () => {
  expect(offContract("DELETE", "/api/v1/projects", 200, {})).toBe(
    "DELETE /api/v1/projects 200: the contract declares no DELETE on /api/v1/projects"
  );
});

test("a status the operation does not declare is read against its default answer", () => {
  expect(offContract("GET", "/api/v1/projects", 418, {})).toMatch(
    /^GET \/api\/v1\/projects 418: the answer fails the contract's schema - .*code/u
  );
  expect(
    offContract("GET", "/api/v1/projects", 418, { code: "TEAPOT", error: "short" })
  ).toBeUndefined();
});

test("a path outside the versioned API is not checked", () => {
  expect(offContract("GET", "/auth/whoami", 200, { login: "alice" })).toBeUndefined();
});

test("a templated route takes a concrete path, and not an empty segment", () => {
  expect(offContract("GET", "/api/v1/issues/CORE-1/handoffs", 200, [])).toBeUndefined();
  expect(offContract("GET", "/api/v1/issues//handoffs", 200, [])).toBe(
    "GET /api/v1/issues//handoffs 200: no route of the contract takes this path, so it is a draft route until Dispatch serves it"
  );
});

test("the API root itself is read against the contract", () => {
  expect(offContract("GET", "/api/v2", 200, false)).toMatch(
    /^GET \/api\/v2 200: the answer fails the contract's schema - /u
  );
});

test("a method picks the route that declares it, as Go's router does", () => {
  // GET /api/v1/asks/open is a literal route; PATCH on that path is PATCH /api/v1/asks/{id}.
  expect(offContract("PATCH", "/api/v1/asks/open", 200, false)).toMatch(
    /^PATCH \/api\/v1\/asks\/open 200: the answer fails the contract's schema - /u
  );
  expect(offContract("DELETE", "/api/v1/asks/open", 200, {})).toBe(
    "DELETE /api/v1/asks/open 200: the contract declares no DELETE on /api/v1/asks/open"
  );
});

test("an answer is read against the schema of its own media type", () => {
  const problem = { detail: "x", status: 400, title: "Bad request", type: "about:blank" };
  expect(offContract("POST", "/api/v2/issues", 400, problem)).toBe(
    "POST /api/v2/issues 400: the answer is application/json, and the contract declares application/problem+json for POST /api/v2/issues 400"
  );
  expect(
    offContract("POST", "/api/v2/issues", 400, false, "application/problem+json; charset=utf-8")
  ).toMatch(/^POST \/api\/v2\/issues 400: the answer fails the contract's schema - /u);
});

test("a declared schema that does not compile is off the contract, not a pass", () => {
  const read = contractReader([
    {
      document: {
        paths: {
          "/api/v9/broken": {
            get: {
              responses: {
                "200": {
                  content: {
                    "application/json": { schema: { $ref: "#/components/schemas/Missing" } },
                  },
                },
              },
            },
          },
        },
      },
      id: "broken",
      root: "/api/v9",
    },
  ]);

  expect(read("GET", "/api/v9/broken", 200, {})).toMatch(
    /^GET \/api\/v9\/broken 200: the contract's schema at broken#.* does not compile - /u
  );
});

test("a declared answer with no JSON body is not checked", () => {
  const read = contractReader([
    {
      document: { paths: { "/api/v9/empty": { delete: { responses: { "204": {} } } } } },
      id: "empty",
      root: "/api/v9",
    },
  ]);

  expect(read("DELETE", "/api/v9/empty", 204, undefined)).toBeUndefined();
});
