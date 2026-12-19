import { expect, test } from "bun:test";
import type { QueryKey } from "@tanstack/react-query";

import { eventRefreshTargets, QUESTION_MAP_RULES, questionMapTargets } from "./event-refresh";
import { DispatchQueryClient } from "./query-client";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent, EventType, ReferenceQuestions } from "./types";

/**
 * What refreshes the question maps a `#id` resolves against: the read of each text's source
 * (`["references", "questions", <kind>, <id>]`), which only says which document the text belongs
 * to, and the read of each document's map (`["references", "questions", "artifact", <id>]`),
 * which the page draws every `#id` bound to that document from. Each event type has one rule
 * (`QUESTION_MAP_RULES`), and `questionMapTargets` applies it: a version reads its document's
 * map, an ask event the map of its document and of each document that holds the ask, a change
 * of project access or of a group every question-map read, a document's delete and its restore
 * the maps of that document and of its texts (held by `artifact-way-back-refresh.test.ts`), and
 * any other event none.
 */

/** An event of `type`, with the payload its rule reads; the feed's union is wider than this test
 *  needs. */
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

/** A target as it reads without its test: its key, whether it is exact, and whether it tests the
 *  answer. */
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

/** Whether a target's test accepts a document map that holds `asks`; a target with no test
 *  accepts every answer. */
function acceptsMapHolding(target: RefreshTarget, asks: readonly string[]): boolean {
  const answer: ReferenceQuestions = {
    document: "doc-e",
    questions: asks.map((ask) => ({
      ask,
      block_id: "copy",
      reference: `dispatch://CORE-1/ask/${ask}`,
    })),
  };
  const client = new DispatchQueryClient();
  const query = client.getQueryCache().build<unknown, Error, unknown, QueryKey>(client, {
    queryKey: ["references", "questions", "artifact", "doc-e"],
  });
  return target.when === undefined || target.when(answer, query);
}

test("a version reads the map of its own document and no other", () => {
  expect(QUESTION_MAP_RULES["artifact.version"]).toBe("version");
  const ofPayload = questionMapTargets(
    eventOf("artifact.version", { artifact_id: "doc-d", version: { number: 2 } })
  );
  expect(ofPayload.map(shapeOf)).toEqual([
    { exact: true, queryKey: ["references", "questions", "artifact", "doc-d"], tested: false },
  ]);
  // A project document's version, whose payload left the id out, is named by the event's own.
  const ofEvent = questionMapTargets(
    eventOf("artifact.version", { version: { number: 2 } }, { artifact: "doc-p", issue: null })
  );
  expect(ofEvent.map(shapeOf)).toEqual([
    { exact: true, queryKey: ["references", "questions", "artifact", "doc-p"], tested: false },
  ]);
});

test("a version that names no document reads every document's map", () => {
  const targets = questionMapTargets(eventOf("artifact.version", { version: { number: 2 } }));
  expect(targets.map(shapeOf)).toEqual([
    { exact: false, queryKey: ["references", "questions", "artifact"], tested: false },
  ]);
});

// Every ask event of the ask rule carries the ask's own payload, its block's document among it, so
// each of them reads that document's map and the maps that hold the ask, never every document's.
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

// A hand-on of an ask to another person (ask.asked_of) moves whose list the ask sits in and no
// block: it reads no question map, and no read of the document its block is in.
test("a hand-on of a block ask reads no question map and no read of its document", () => {
  const handOn = eventOf("ask.asked_of", {
    asked_of: "bob",
    block_artifact: { id: "doc-d" },
    block_id: "q2",
    id: "ask-1",
  });
  expect(QUESTION_MAP_RULES["ask.asked_of"]).toBe("none");
  expect(questionMapTargets(handOn)).toEqual([]);
  const documentReads = eventRefreshTargets(handOn, "alice").filter(
    ({ queryKey }) =>
      queryKey.includes("doc-d") || (queryKey[0] === "references" && queryKey[1] === "questions")
  );
  expect(documentReads.map(shapeOf)).toEqual([]);
});

// An ask on no block is in no question map, so an event of one anchored to a document reads no
// document's map, only the maps that hold the ask (a copied block's source).
test("an ask event anchored to a document on no block reads only the maps that hold the ask", () => {
  const targets = questionMapTargets(
    eventOf("ask.edited", { anchor: { artifact_id: "doc-a" }, block_id: null, id: "ask-1" })
  );
  expect(targets.map(shapeOf)).toEqual([
    { exact: false, queryKey: ["references", "questions", "artifact"], tested: true },
  ]);
});

// A block ask's event from a server that writes no `block_artifact` names its document by its
// anchor alone.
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

test("an ask event that names a block and no document reads every document's map", () => {
  const targets = questionMapTargets(
    eventOf("ask.opened", { block_artifact: null, block_id: "q5", id: "ask-new" })
  );
  expect(targets.map(shapeOf)).toEqual([
    { exact: false, queryKey: ["references", "questions", "artifact"], tested: true },
    { exact: false, queryKey: ["references", "questions", "artifact"], tested: false },
  ]);
});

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

test("a change of project access reads every question-map read again, each source's among them", () => {
  expect(QUESTION_MAP_RULES["project.access_changed"]).toBe("access");
  const targets = questionMapTargets(
    eventOf("project.access_changed", { change: "visibility", project: "CORE" }, { issue: null })
  );
  expect(targets.map(shapeOf)).toEqual([
    { exact: false, queryKey: ["references", "questions"], tested: false },
  ]);
});

// A group's write changes who may see each project whose access list names the group, so it reads
// every question-map read again, as a change of a project's own access does, and no other read.
test("a group's write reads every question-map read again, and no other read", () => {
  expect(QUESTION_MAP_RULES["access_group.changed"]).toBe("access");
  const written = eventOf(
    "access_group.changed",
    { change: "updated", name: "crew" },
    { issue: null }
  );
  const everyMap = [{ exact: false, queryKey: ["references", "questions"], tested: false }];
  expect(questionMapTargets(written).map(shapeOf)).toEqual(everyMap);
  expect(eventRefreshTargets(written, "alice").map(shapeOf)).toEqual(everyMap);
});

test("an event that can move no question block reads no question map", () => {
  const follower = eventOf("ask.follower_added", { ask_id: "ask-1", session_id: "s-1" });
  expect(questionMapTargets(follower)).toEqual([]);
  const unfollowed = eventOf("ask.follower_removed", { ask_id: "ask-1", session_id: "s-1" });
  expect(questionMapTargets(unfollowed)).toEqual([]);
  const reply = eventOf("comment.created", { body: "Noted.", id: "comment-1" });
  expect(questionMapTargets(reply)).toEqual([]);
  const updated = eventOf("issue.updated", { changed: ["status"], key: "CORE-1" });
  expect(questionMapTargets(updated)).toEqual([]);
});
