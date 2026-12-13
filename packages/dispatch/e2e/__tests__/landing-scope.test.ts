import { expect, test } from "bun:test";

import { scopeEvidence, scopeFaults } from "../landing-scope";
import type { Read } from "../landing-waves";

function states(search: string, startedAt: number, respondedAt: number): Read {
  const pathname = "/api/v1/agents/states";
  return { path: pathname + search, pathname, respondedAt, search, startedAt, status: 200 };
}

test("the observed initial scope includes every chunk and request membership is deduplicated", () => {
  const evidence = scopeEvidence(
    [states("?id=one&id=two&role=reviewer", 1, 5), states("?id=two&id=three", 2, 6)],
    { roles: ["reviewer"], sessions: ["one", "three", "two"], unresolved: [] },
    { roles: ["reviewer"], sessions: ["one", "three", "two"] }
  );
  expect(evidence.initial).toEqual({ roles: ["reviewer"], sessions: ["one", "three", "two"] });
  expect(scopeFaults(evidence)).toEqual([]);
});

test("a session registered after the first request is refused even before its response", () => {
  const evidence = scopeEvidence(
    [states("?id=one", 1, 5), states("?id=late", 3, 6)],
    { roles: [], sessions: ["late", "one"], unresolved: [] },
    { roles: [], sessions: ["one"] }
  );
  expect(scopeFaults(evidence)).toEqual([
    "sessions: late registered after the first scoped request",
    "sessions: drawn late missing from initial registered scope",
  ]);
});

test("scope evidence refuses hidden-only registration, an unregistered name and an unresolved name", () => {
  const evidence = scopeEvidence(
    [states("?id=hidden&role=reviewer", 1, 2)],
    {
      roles: [],
      sessions: ["drawn"],
      unresolved: ["drawn"],
    },
    { roles: ["reviewer"], sessions: ["hidden"] }
  );
  expect(scopeFaults(evidence)).toEqual([
    "sessions: hidden registered only for hidden content",
    "sessions: drawn drawn missing from initial registered scope",
    "roles: reviewer registered only for hidden content",
    "missing final name/state for drawn",
  ]);
});

test("a scoped read without a before-request registry observation supplies no evidence", () => {
  expect(() =>
    scopeEvidence(
      [states("?id=one", 1, 2)],
      {
        roles: [],
        sessions: ["one"],
        unresolved: [],
      },
      undefined
    )
  ).toThrow("No registry scope was captured before its first scoped request");
});
