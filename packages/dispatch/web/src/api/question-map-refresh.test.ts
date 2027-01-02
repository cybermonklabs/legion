import { expect, test } from "bun:test";
import type { DispatchEvent, EventType, ReferenceQuestions } from "@legion/contracts";
import { QueryClient, type QueryKey } from "@tanstack/react-query";

import { doneIssuesKey } from "./done-issues";
import { eventRefreshTargets, QUESTION_MAP_RULES, questionMapTargets } from "./event-refresh";
import { type RefreshTarget, refreshQueries } from "./query-refresh";

function eventOf(
  type: EventType,
  payload: Record<string, unknown>,
  owner: { readonly artifact?: string; readonly issue?: string | null } = {}
): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    artifact_id: owner.artifact ?? null,
    created_at: "2026-11-29T00:00:00Z",
    id: 1,
    issue_key: owner.issue === undefined ? "CORE-1" : owner.issue,
    notify: true,
    payload,
    project: "CORE",
    seq: 1,
    type,
  } as unknown as DispatchEvent;
}

function shapeOf(target: RefreshTarget): {
  exact: boolean;
  queryKey: readonly unknown[];
  tested: boolean;
} {
  return {
    exact: target.exact === true,
    queryKey: target.queryKey,
    tested: target.when !== undefined,
  };
}

function acceptsMapHolding(target: RefreshTarget, asks: readonly string[]): boolean {
  const answer: ReferenceQuestions = {
    document: "doc-e",
    questions: asks.map((ask) => ({
      ask,
      block_id: "copy",
      reference: `dispatch://CORE-1/ask/${ask}`,
    })),
  };
  const client = new QueryClient();
  const query = client.getQueryCache().build<unknown, Error, unknown, QueryKey>(client, {
    queryKey: ["references", "questions", "artifact", "doc-e"],
  });
  return target.when === undefined || target.when(answer, query);
}

// If this test fails because it is brittle, delete it.
test("a version reads the map of its own document and no other", () => {
  expect(QUESTION_MAP_RULES["artifact.version"]).toBe("version");
  const ofPayload = questionMapTargets(
    eventOf("artifact.version", { artifact_id: "doc-d", version: { number: 2 } })
  );
  expect(ofPayload.map(shapeOf)).toEqual([
    { exact: true, queryKey: ["references", "questions", "artifact", "doc-d"], tested: false },
  ]);
  const ofEvent = questionMapTargets(
    eventOf("artifact.version", { version: { number: 2 } }, { artifact: "doc-p", issue: null })
  );
  expect(ofEvent.map(shapeOf)).toEqual([
    { exact: true, queryKey: ["references", "questions", "artifact", "doc-p"], tested: false },
  ]);
});

// If this test fails because it is brittle, delete it.
test("a version that names no document reads every document's map", () => {
  const targets = questionMapTargets(eventOf("artifact.version", { version: { number: 2 } }));
  expect(targets.map(shapeOf)).toEqual([
    { exact: false, queryKey: ["references", "questions", "artifact"], tested: false },
  ]);
});

// If this test fails because it is brittle, delete it.
test("each ask event of the ask rule in a block of a document reads that document's map and each map that holds the ask, not every document's", () => {
  for (const type of [
    "ask.anchor_refreshed",
    "ask.answered",
    "ask.edited",
    "ask.handed_back",
    "ask.opened",
    "ask.resolved",
  ] as const) {
    const targets = questionMapTargets(
      eventOf(type, { block_artifact: { id: "doc-d" }, block_id: "q2", id: "ask-1" })
    );
    expect(targets.map(shapeOf), type).toEqual([
      { exact: true, queryKey: ["references", "questions", "artifact", "doc-d"], tested: false },
      { exact: false, queryKey: ["references", "questions", "artifact"], tested: true },
    ]);
    const [, holders] = targets;
    if (holders === undefined) throw new Error("the ask event names no map that holds its ask");
    expect(acceptsMapHolding(holders, ["ask-1"]), type).toBe(true);
    expect(acceptsMapHolding(holders, ["ask-7"]), type).toBe(false);
    expect(acceptsMapHolding(holders, []), type).toBe(false);
  }
});

// If this test fails because it is brittle, delete it.
test("a block ask's event that names its document by its anchor alone reads that document's map", () => {
  const targets = questionMapTargets(
    eventOf("ask.answered", {
      anchor: { artifact_id: "doc-a" },
      block_artifact: null,
      block_id: "q2",
      id: "ask-1",
    })
  );
  expect(targets.map(shapeOf)).toEqual([
    { exact: true, queryKey: ["references", "questions", "artifact", "doc-a"], tested: false },
    { exact: false, queryKey: ["references", "questions", "artifact"], tested: true },
  ]);
});

// If this test fails because it is brittle, delete it.
test("an ask event that names a block and no document reads every document's map", () => {
  const targets = questionMapTargets(
    eventOf("ask.opened", { block_artifact: null, block_id: "q5", id: "ask-new" })
  );
  expect(targets.map(shapeOf)).toEqual([
    { exact: false, queryKey: ["references", "questions", "artifact"], tested: true },
    { exact: false, queryKey: ["references", "questions", "artifact"], tested: false },
  ]);
});

// If this test fails because it is brittle, delete it.
test("an ask event that names no block and no document reads only the maps that hold the ask", () => {
  const targets = questionMapTargets(
    eventOf("ask.resolved", { block_artifact: null, block_id: null, id: "ask-1" })
  );
  expect(targets.map(shapeOf)).toEqual([
    { exact: false, queryKey: ["references", "questions", "artifact"], tested: true },
  ]);
  const [holders] = targets;
  if (holders === undefined) throw new Error("the ask event names no map that holds its ask");
  expect(acceptsMapHolding(holders, ["ask-1"])).toBe(true);
  expect(acceptsMapHolding(holders, ["ask-2"])).toBe(false);
});

// If this test fails because it is brittle, delete it.
test("a change of project access reads every question-map read again, each source's among them", () => {
  expect(QUESTION_MAP_RULES["project.access_changed"]).toBe("access");
  const targets = questionMapTargets(
    eventOf("project.access_changed", { change: "visibility", project: "CORE" }, { issue: null })
  );
  expect(targets.map(shapeOf)).toEqual([
    { exact: false, queryKey: ["references", "questions"], tested: false },
  ]);
});

test("a group's write invalidates cached question maps and leaves unrelated reads fresh", () => {
  const client = new QueryClient();
  const maps = ["doc-first", "doc-second"].map(
    (document) => ["references", "questions", "artifact", document] as const
  );
  const unrelated = ["users"];
  for (const queryKey of maps) {
    client.setQueryData(queryKey, { document: queryKey[3], questions: [] });
  }
  client.setQueryData(unrelated, [{ login: "alice" }]);
  const written = eventOf(
    "access_group.changed",
    { change: "updated", name: "crew" },
    { issue: null }
  );
  try {
    for (const queryKey of maps) expect(client.getQueryState(queryKey)?.isInvalidated).toBe(false);
    refreshQueries(client, eventRefreshTargets(written, "alice"));
    for (const queryKey of maps) expect(client.getQueryState(queryKey)?.isInvalidated).toBe(true);
    expect(client.getQueryState(unrelated)?.isInvalidated).toBe(false);
  } finally {
    client.clear();
  }
});

// If this test fails because it is brittle, delete it.
test("a group's write rereads question maps, navigation, Done, Steps, and every open run", () => {
  expect(QUESTION_MAP_RULES["access_group.changed"]).toBe("access");
  const written = eventOf(
    "access_group.changed",
    { change: "updated", name: "crew" },
    { issue: null }
  );
  const everyMap = [{ exact: false, queryKey: ["references", "questions"], tested: false }];
  expect(questionMapTargets(written).map(shapeOf)).toEqual(everyMap);
  const targets = eventRefreshTargets(written, "alice");
  expect(targets.map(shapeOf)).toEqual(
    expect.arrayContaining([
      { exact: false, queryKey: ["going-run"], tested: false },
      ...everyMap,
      { exact: false, queryKey: ["projects"], tested: false },
    ])
  );
  const lists = targets.find(
    ({ queryKey, discardData }) => queryKey[1] === "project" && discardData
  );
  expect(lists?.matchesKey?.(doneIssuesKey("CORE"))).toBe(true);
  expect(lists?.matchesKey?.(["issues", "project", "CORE", "open"])).toBe(false);
  const steps = targets.find(({ queryKey, discardData }) => queryKey[0] === "issue" && discardData);
  expect(steps?.matchesKey?.(["issue", "CORE-1", "steps"])).toBe(true);
  expect(steps?.matchesKey?.(["issue", "CORE-1"])).toBe(false);
});

test("a change of project access reads each open run again: its answer may hide or show its words now", () => {
  const changed = eventOf(
    "project.access_changed",
    { change: "persons", project: "CORE" },
    { issue: null }
  );
  expect(eventRefreshTargets(changed, "alice").map(shapeOf)).toContainEqual({
    exact: false,
    queryKey: ["going-run"],
    tested: false,
  });
});
