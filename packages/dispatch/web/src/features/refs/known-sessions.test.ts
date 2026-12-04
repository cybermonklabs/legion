import { expect, test } from "bun:test";
import { MAX_REFERENCE_TARGET_BYTES } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";

import { received, serve } from "../../__tests__/fake-server";
import { knownSessionQuery } from "./known-sessions";

/** Answers `GET /api/v2/known-sessions` as Dispatch would for a registry listing `s-listed`
 *  alone. */
function serveKnownSessions(): void {
  serve("get", "/api/v2/known-sessions", ({ query }) => {
    const items = [query.id ?? []]
      .flat()
      .filter((id) => id === "s-listed")
      .map((id) => ({ session_id: id, title: "Planner" }));
    return { items, limit: 100, offset: 0, total: items.length };
  });
}

test("a page's session reads are one request naming each session in an id parameter", async () => {
  serveKnownSessions();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  const [listed, never] = await Promise.all([
    client.fetchQuery(knownSessionQuery("s-listed")),
    client.fetchQuery(knownSessionQuery("s-never")),
  ]);

  const asked = received({ method: "get", route: "/api/v2/known-sessions" });
  expect(asked.map(({ query }) => [query.id ?? []].flat())).toEqual([["s-listed", "s-never"]]);
  expect(asked[0]?.query).not.toHaveProperty("session");
  expect(listed).toEqual({ known: true, title: "Planner" });
  expect(never).toEqual({ known: false, title: undefined });
});

test("an id longer than a reference names is answered unknown and never sent, and its batch still reads", async () => {
  serveKnownSessions();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const longest = "s".repeat(MAX_REFERENCE_TARGET_BYTES);
  const past = `${longest}s`;

  const [listed, atBound, pastBound] = await Promise.all([
    client.fetchQuery(knownSessionQuery("s-listed")),
    client.fetchQuery(knownSessionQuery(longest)),
    client.fetchQuery(knownSessionQuery(past)),
  ]);

  expect(
    received({ method: "get", route: "/api/v2/known-sessions" }).map(({ query }) =>
      [query.id ?? []].flat()
    )
  ).toEqual([["s-listed", longest]]);
  expect(listed).toEqual({ known: true, title: "Planner" });
  expect(atBound).toEqual({ known: false, title: undefined });
  expect(pastBound).toEqual({ known: false, title: undefined });
});
