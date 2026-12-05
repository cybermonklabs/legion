import { expect, test } from "bun:test";
import { QueryClient, type QueryKey } from "@tanstack/react-query";

import { askThreadsIssue, eventRefreshTargets, questionMapTargets } from "./event-refresh";
import { type RefreshTarget, refreshQueries } from "./query-refresh";
import type { DispatchEvent } from "./types";

/**
 * What an `ask.opened` refreshes is read from the ask it carries: its id, its issue, the document
 * its block or its anchor is on. An agent session that asks with `force` past the repeat check
 * has `forced` on that event (what the ask went past, in one of three states), which names no
 * read of the page, so the refresh of a forced opening is the refresh of any opening.
 */

const DOCUMENT = "11111111-1111-4111-8111-111111111111";

const opened: Extract<DispatchEvent, { type: "ask.opened" }> = {
  actor: { id: "session-1", kind: "session" },
  created_at: "2026-12-02T09:00:00Z",
  id: 3,
  issue_key: "CORE-1",
  notify: true,
  payload: {
    anchor: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    block_artifact: { id: DOCUMENT, primary: false, slug: "plan" },
    block_id: "q1",
    answer: null,
    author: { id: "session-1", kind: "session" },
    created_at: "2026-12-02T09:00:00Z",
    edited_at: null,
    id: "ask-3",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 3,
    options: [{ label: "Publish" }, { label: "Hold" }],
    question: "Publish?",
    state: "open",
    urgency: "med",
  },
  project: "CORE",
  seq: 3,
  type: "ask.opened",
};

const STATES: NonNullable<(typeof opened)["payload"]["forced"]>[] = [
  {
    past: [
      { kind: "ask", ref: "dispatch://CORE-1/ask/ask-1" },
      {
        heading: "Publish on Fridays",
        kind: "decision",
        occurrence: 1,
        ref: "dispatch://CORE-2/artifact/decisions-md@v3",
      },
    ],
  },
  { past: [] },
  { not_made: true, past: [] },
];

/** The reads the page may hold: those of the opening's own ask, issue and document, and those of
 *  the items a forced record names, which the opening must not reach. */
const CACHED: readonly QueryKey[] = [
  ["asks", "CORE-1"],
  ["ask", "ask-3"],
  ["ask-thread", "ask-3"],
  ["ask", "ask-1"],
  ["ask-thread", "ask-1"],
  ["asks", "CORE-2"],
  ["issue", "CORE-2"],
];

/** Each target without its check, which is a function of its own at every call: its key, whether
 *  the key is exact, and whether it carries a check. */
function shapes(targets: readonly RefreshTarget[]) {
  return targets.map(({ exact, queryKey, when }) => ({
    checked: when !== undefined,
    exact: exact === true,
    queryKey,
  }));
}

/** The reads of `CACHED` a refresh for `event` reaches, in that order. */
function refreshedBy(event: DispatchEvent): QueryKey[] {
  const client = new QueryClient();
  try {
    for (const key of CACHED) client.setQueryData(key, []);
    refreshQueries(client, eventRefreshTargets(event, "alice"));
    return CACHED.filter((key) => client.getQueryState(key)?.isInvalidated === true);
  } finally {
    client.clear();
  }
}

test("an ask.opened carrying forced reads as an ordinary one", () => {
  const ordinary = shapes(eventRefreshTargets(opened, "alice"));
  expect(ordinary).toContainEqual({ checked: false, exact: false, queryKey: ["asks", "CORE-1"] });
  const reached = refreshedBy(opened);
  expect(reached).toEqual([
    ["asks", "CORE-1"],
    ["ask", "ask-3"],
    ["ask-thread", "ask-3"],
  ]);

  for (const forced of STATES) {
    const event = { ...opened, payload: { ...opened.payload, forced } };
    const label = JSON.stringify(forced);
    expect(shapes(eventRefreshTargets(event, "alice")), label).toEqual(ordinary);
    expect(shapes(eventRefreshTargets(event)), label).toEqual(shapes(eventRefreshTargets(opened)));
    expect(shapes(questionMapTargets(event)), label).toEqual(shapes(questionMapTargets(opened)));
    expect(askThreadsIssue(event), label).toBe(askThreadsIssue(opened));
    // No read of an item the record names is reached: not the earlier ask's, nor the issue's
    // whose decisions it went past.
    expect(refreshedBy(event), label).toEqual(reached);
  }
});
