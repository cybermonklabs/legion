import { expect, test } from "bun:test";
import type { IssueMapResponse } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";

import { eventRefreshTargets } from "./event-refresh";
import { issueMapQuery } from "./issue-map";
import { refreshQueries } from "./query-refresh";
import type { DispatchEvent } from "./types";

// The tree every rule is read against: CORE-4 is a child of CORE-3, which is a child of CORE-2,
// which is a child of CORE-1, and CORE-9 stands in another tree. All five have their map open at
// once - no page shows five, but one cache can hold the maps of every issue a reader has opened -
// so a rule says which of the five an event marks stale and which it leaves alone.
const OPEN_MAPS = ["CORE-1", "CORE-2", "CORE-3", "CORE-4", "CORE-9"] as const;

/** CORE-4's parent chain, parent first, as the server writes it on each event of CORE-4. */
const ABOVE_CORE_4 = ["CORE-3", "CORE-2", "CORE-1"];

/** The maps of `OPEN_MAPS` that `event` marks stale, in that order. */
function refreshedMaps(event: DispatchEvent): string[] {
  const queryClient = new QueryClient();
  for (const key of OPEN_MAPS) {
    queryClient.setQueryData<IssueMapResponse>(issueMapQuery(key).queryKey, {
      arrows: [],
      lanes: [],
      outside: [],
    });
  }
  refreshQueries(queryClient, eventRefreshTargets(event));
  return OPEN_MAPS.filter(
    (key) => queryClient.getQueryState(issueMapQuery(key).queryKey)?.isInvalidated === true
  );
}

/** An event of issue `key`, with the payload the server writes for its type. */
function issueEvent(
  type: DispatchEvent["type"],
  key: string,
  payload: Record<string, unknown>
): DispatchEvent {
  const event = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-12-04T00:00:00Z",
    id: 1,
    issue_key: key,
    notify: true,
    payload: { key, ...payload },
    project: "CORE",
    seq: 1,
    type,
  };
  // The feed's event union is wider than these rules need; this is the shape its reader reads.
  return event as unknown as DispatchEvent;
}

test("a status move refreshes the map of each issue above it and its own, and no other tree's", () => {
  const moved = issueEvent("issue.updated", "CORE-4", {
    ancestors: ABOVE_CORE_4,
    changed: ["status"],
    status: "in_progress",
  });

  expect(refreshedMaps(moved)).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-4"]);
});

test("a new issue and a closed one refresh the maps of the issues above them", () => {
  const created = issueEvent("issue.created", "CORE-4", {
    ancestors: ABOVE_CORE_4,
    changed: ["parent", "status", "title"],
  });
  const closed = issueEvent("issue.closed", "CORE-4", {
    ancestors: ABOVE_CORE_4,
    changed: ["closed_at", "status"],
  });

  expect(refreshedMaps(created)).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-4"]);
  expect(refreshedMaps(closed)).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-4"]);
});

test("a blocked_by write refreshes the maps of the issues above the issue it changed", () => {
  const blocked = issueEvent("issue.updated", "CORE-4", {
    ancestors: ABOVE_CORE_4,
    blocked_by: ["CORE-9"],
    changed: ["blocked_by"],
  });

  expect(refreshedMaps(blocked)).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-4"]);
});

test("a reparent refreshes every map, since the event names only the chain it ended in", () => {
  const reparented = issueEvent("issue.updated", "CORE-4", {
    ancestors: ABOVE_CORE_4,
    changed: ["parent"],
    parent: "CORE-3",
  });

  expect(refreshedMaps(reparented)).toEqual([...OPEN_MAPS]);
});

test("moving an issue to a root still refreshes the maps of the tree it left", () => {
  const detached = issueEvent("issue.updated", "CORE-4", {
    ancestors: [],
    changed: ["parent"],
    parent: null,
  });

  expect(refreshedMaps(detached)).toEqual([...OPEN_MAPS]);
});

// A card draws neither the components of its issue nor its repository, and both are inherited
// downward, so such a move changes every descendant's detail and no card of another tree.
test("a components move and a repository move refresh the maps above the issue and its own, and no other tree's", () => {
  const components = issueEvent("issue.updated", "CORE-4", {
    ancestors: ABOVE_CORE_4,
    changed: ["components"],
  });
  const repo = issueEvent("issue.updated", "CORE-4", {
    ancestors: ABOVE_CORE_4,
    changed: ["repo"],
  });

  expect(refreshedMaps(components)).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-4"]);
  expect(refreshedMaps(repo)).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-4"]);
});

test("an issue write that says neither what it changed nor what it sits under refreshes every map", () => {
  const noChanged = issueEvent("issue.updated", "CORE-4", { ancestors: ABOVE_CORE_4 });
  const noAncestors = issueEvent("issue.updated", "CORE-4", { changed: ["status"] });

  expect(refreshedMaps(noChanged)).toEqual([...OPEN_MAPS]);
  expect(refreshedMaps(noAncestors)).toEqual([...OPEN_MAPS]);
});

test("a claim and a release refresh the maps of the issues above the issue, and no other tree's", () => {
  const claimed = issueEvent("issue.claimed", "CORE-4", {
    ancestors: ABOVE_CORE_4,
    claim: { actor: { id: "implementer", kind: "session" }, at: "2026-12-04T00:00:00Z" },
    reason: "claimed",
  });
  const released = issueEvent("issue.released", "CORE-4", {
    ancestors: ABOVE_CORE_4,
    claim: null,
    reason: "released",
  });

  expect(refreshedMaps(claimed)).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-4"]);
  expect(refreshedMaps(released)).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-4"]);
});

test.each(["issue.claimed", "issue.released"] as const)(
  "%s from a server that names no ancestors refreshes every map",
  (type) => {
    const event = issueEvent(type, "CORE-4", {
      claim:
        type === "issue.claimed"
          ? { actor: { id: "implementer", kind: "session" }, at: "2026-12-04T00:00:00Z" }
          : null,
      reason: type === "issue.claimed" ? "claimed" : "released",
    });

    expect(refreshedMaps(event)).toEqual([...OPEN_MAPS]);
  }
);

test.each(["issue.claimed", "issue.released"] as const)(
  "%s of a root with an explicit empty ancestor chain refreshes only its own map",
  (type) => {
    const event = issueEvent(type, "CORE-4", {
      ancestors: [],
      claim:
        type === "issue.claimed"
          ? { actor: { id: "implementer", kind: "session" }, at: "2026-12-04T00:00:00Z" }
          : null,
      reason: type === "issue.claimed" ? "claimed" : "released",
    });

    expect(refreshedMaps(event)).toEqual(["CORE-4"]);
  }
);

test("a deploy leaves every map alone, since it draws no card", () => {
  const deployed = issueEvent("issue.deployed", "CORE-4", { number: 1, repo: "acme/widgets" });

  expect(refreshedMaps(deployed)).toEqual([]);
});
