import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { requireEventReload, subscribeEventReload } from "./event-compatibility";
import { unknownEventTargets } from "./event-refresh";
import { refreshQueries } from "./query-refresh";

const DOCUMENT = "11111111-1111-4111-8111-111111111111";
const OTHER_DOCUMENT = "22222222-2222-4222-8222-222222222222";

// Literal reader keys from reference-target.ts, not the selector being checked.
const cached = [
  { key: ["issue-summary", "CORE-1"], data: {} },
  { key: ["issue-summary", "CORE-2"], data: {} },
  { key: ["ask", "a"], data: { ask: { issue_key: "CORE-1" } } },
  { key: ["ask", "b"], data: { ask: { issue_key: "CORE-2" } } },
  { key: ["comment", "a"], data: { comment: { issue_key: "CORE-1" } } },
  { key: ["comment", "b"], data: { comment: { issue_key: "CORE-2" } } },
  { key: ["references", "to", "dispatch://CORE-1"], data: { node: { issue_key: "CORE-1" } } },
  { key: ["references", "to", "dispatch://CORE-2"], data: { node: { issue_key: "CORE-2" } } },
  { key: ["artifact-ref", "CORE", "a.md"], data: { id: DOCUMENT, issue_key: null } },
  { key: ["artifact-ref", "CORE", "b.md"], data: { id: OTHER_DOCUMENT, issue_key: null } },
  { key: ["doc-summary", "CORE", "a.md"], data: { id: DOCUMENT } },
  { key: ["doc-summary", "CORE", "b.md"], data: { id: OTHER_DOCUMENT } },
  { key: ["references", "questions", "artifact", DOCUMENT], data: { document: { id: DOCUMENT } } },
  {
    key: ["references", "questions", "artifact", OTHER_DOCUMENT],
    data: { document: { id: OTHER_DOCUMENT } },
  },
  { key: ["ask", "document-a"], data: { ask: { issue_key: "CORE-1", artifact_id: DOCUMENT } } },
  {
    key: ["ask", "document-b"],
    data: { ask: { issue_key: "CORE-1", artifact_id: OTHER_DOCUMENT } },
  },
  { key: ["issue-messages", "CORE-1"], data: [] },
  { key: ["issue-messages", "CORE-2"], data: [] },
] as const;

for (const [name, raw, selected] of [
  ["issue", { issue_key: "CORE-1", project: "CORE" }, [0, 2, 4, 6, 14, 15, 16]],
  ["document", { artifact_id: DOCUMENT, project: "CORE" }, [8, 10, 12, 14]],
  ["anchored payload", { payload: { anchor: { artifact_id: DOCUMENT } } }, [8, 10, 12, 14]],
  ["block payload", { payload: { block_artifact: { id: DOCUMENT } } }, [8, 10, 12, 14]],
  [
    "document narrows cached content owner",
    { issue_key: "CORE-1", artifact_id: DOCUMENT },
    [0, 6, 8, 10, 12, 14, 16],
  ],
  ["unscoped", { payload: {} }, []],
] as const) {
  test(`unknown ${name} invalidates exactly its cached readers`, () => {
    const client = new QueryClient();
    try {
      for (const { key, data } of cached) client.setQueryData(key, data);
      refreshQueries(client, unknownEventTargets(raw));
      expect(
        cached.flatMap(({ key }, index) =>
          client.getQueryState(key)?.isInvalidated ? [index] : []
        )
      ).toEqual([...selected]);
    } finally {
      client.clear();
    }
  });
}

test("reload subscriptions stop receiving events after cleanup", () => {
  let first = 0;
  let second = 0;
  const stopFirst = subscribeEventReload(() => {
    first += 1;
  });
  const stopSecond = subscribeEventReload(() => {
    second += 1;
  });
  try {
    requireEventReload();
    stopFirst();
    requireEventReload();
    expect([first, second]).toEqual([1, 2]);
  } finally {
    stopFirst();
    stopSecond();
  }
});
