import { describe, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { api } from "./client";
import {
  childBranchKey,
  readLegacyChildRemovalAncestors,
  refreshChildIssuePages,
} from "./issue-child-branch";
import { refreshQueries } from "./query-refresh";
import type { DispatchEvent } from "./types";

function issueUpdated(payload: Record<string, unknown>): DispatchEvent {
  return {
    id: "1",
    issue_key: "CORE-3",
    payload,
    type: "issue.updated",
  } as unknown as DispatchEvent;
}

function keysOf(event: DispatchEvent): string[] {
  return refreshChildIssuePages(event).map(({ queryKey }) => JSON.stringify(queryKey));
}

describe("the child branches a live event reads again", () => {
  test("a legacy removal refreshes a never-opened parent and only its visible ancestors", () => {
    const client = new QueryClient();
    client.setQueryData([...childBranchKey, "ROOT-1", "ROOT-1"], {
      pages: [{ nodes: [{ child: { key: "CORE-1" } }] }],
    });
    client.setQueryData([...childBranchKey, "OTHER-1", "ROOT-1"], {
      pages: [{ nodes: [{ child: { key: "OTHER-2" } }] }],
    });
    client.setQueryData(["issue", "CORE-2"], { parent: "CORE-1" });
    const removed = {
      type: "child.removed",
      issue_key: "CORE-2",
      payload: { child_key: "CORE-3" },
    } as DispatchEvent;
    refreshQueries(client, refreshChildIssuePages(removed));
    const changed = client
      .getQueryCache()
      .getAll()
      .filter((query) => query.state.isInvalidated);
    expect(changed.map(({ queryKey }) => queryKey)).toEqual([
      [...childBranchKey, "ROOT-1", "ROOT-1"],
    ]);
  });

  test("a removal outside complete leaf pages makes no ancestry request", async () => {
    const client = new QueryClient();
    const key = [...childBranchKey, "VIEW-1", "VIEW-1"];
    const cacheChild = (subtreeTotal: number) => {
      client.setQueryData(key, {
        pages: [{ nodes: [{ child: { key: "VIEW-2", subtree_total: subtreeTotal } }] }],
      });
    };
    const removed = {
      type: "child.removed",
      issue_key: "FROM-1",
      payload: { child_key: "FROM-2" },
    } as Extract<DispatchEvent, { type: "child.removed" }>;
    const read = spyOn(api, "get").mockRejectedValue(new Error("no visible parent"));
    const signal = new AbortController().signal;
    try {
      cacheChild(3);
      await readLegacyChildRemovalAncestors(
        client,
        { ...removed, payload: { ...removed.payload, ancestors: [] } },
        signal
      );
      expect(read).not.toHaveBeenCalled();

      await readLegacyChildRemovalAncestors(client, removed, signal);
      expect(read).toHaveBeenCalledTimes(1);
      expect(read.mock.calls[0]?.[1]).toEqual({ key: "FROM-1" });

      read.mockClear();
      cacheChild(1);
      await readLegacyChildRemovalAncestors(client, removed, signal);
      expect(read).not.toHaveBeenCalled();
    } finally {
      read.mockRestore();
    }
  });

  test("the projected removal reaches hidden ancestors without following a stale previous home", () => {
    const client = new QueryClient();
    for (const parent of ["OLD-1", "OLD-2", "NEXT-1", "NEXT-2", "REST-1"]) {
      client.setQueryData([...childBranchKey, parent, "ROOT-1"], {
        pages: [{ nodes: [], remaining: 1 }],
      });
    }
    const obsolete = [...childBranchKey, "OLD-2", "ROOT-1"];
    client.setQueryData(obsolete, { pages: [{ nodes: [{ child: { key: "CORE-3" } }] }] });
    client.setQueryData([...childBranchKey, "OLD-1", "ROOT-1"], {
      pages: [{ nodes: [{ child: { key: "OLD-2" } }] }],
    });
    client.getQueryCache().find({ queryKey: obsolete })?.invalidate();
    const removed = {
      type: "child.removed",
      issue_key: "NEXT-2",
      payload: { child_key: "CORE-3", ancestors: ["NEXT-1"] },
    } as unknown as DispatchEvent;
    expect(refreshChildIssuePages({ ...removed, issue_key: null })).toEqual([]);
    const closed = {
      type: "issue.closed",
      issue_key: "CORE-3",
      payload: { changed: ["parent", "status"], ancestors: ["OUT-1"] },
    } as unknown as DispatchEvent;
    refreshQueries(client, [...refreshChildIssuePages(closed), ...refreshChildIssuePages(removed)]);
    const stale = client
      .getQueryCache()
      .getAll()
      .filter((query) => query.state.isInvalidated)
      .map(({ queryKey }) => queryKey[1])
      .sort();
    expect(stale).toEqual(["NEXT-1", "NEXT-2", "OLD-2"]);
  });

  test("a move reads the chain it joined and the branch whose pages still hold it", () => {
    const moved = issueUpdated({ ancestors: ["CORE-2"], changed: ["parent", "rank"] });
    const targets = refreshChildIssuePages(moved);
    expect(
      targets
        .filter(({ when }) => when === undefined)
        .map(({ queryKey }) => JSON.stringify(queryKey))
    ).toEqual([
      JSON.stringify([...childBranchKey, "CORE-3"]),
      JSON.stringify([...childBranchKey, "CORE-2"]),
    ]);
    const pagesOf = (child: string) => ({ pages: [{ nodes: [{ child: { key: child } }] }] });
    const chooses = (data: unknown) =>
      targets.some(
        ({ queryKey, when }) =>
          JSON.stringify(queryKey) === JSON.stringify(childBranchKey) &&
          when?.(data, undefined as never) === true
      );
    expect(chooses(pagesOf("CORE-3"))).toBe(true);
    expect(chooses(pagesOf("CORE-9"))).toBe(false);
    expect(chooses(undefined)).toBe(false);
  });

  test("a move out of a tree reads every cached branch above the parent it left, and no other", () => {
    // CORE-1 > CORE-2 > CORE-5, beside an unrelated open branch, and CORE-5 moves under CORE-9.
    const client = new QueryClient();
    const pagesOf = (...children: string[]) => ({
      pages: [{ nodes: children.map((key) => ({ child: { key } })) }],
    });
    const branches: Record<string, string[]> = {
      "CORE-1": ["CORE-2"],
      "CORE-2": ["CORE-5"],
      "CORE-3": ["CORE-7"],
      "CORE-9": ["CORE-8"],
    };
    for (const [parent, children] of Object.entries(branches)) {
      client.setQueryData([...childBranchKey, parent, "CORE-1"], pagesOf(...children));
    }
    const moved = {
      id: "2",
      issue_key: "CORE-5",
      payload: { ancestors: ["CORE-9"], changed: ["parent"] },
      type: "issue.updated",
    } as unknown as DispatchEvent;
    const checks = refreshChildIssuePages(moved).filter(
      ({ queryKey, when }) =>
        when !== undefined && JSON.stringify(queryKey) === JSON.stringify(childBranchKey)
    );
    const chosen = client
      .getQueryCache()
      .findAll({ queryKey: childBranchKey })
      .filter((query) => checks.some(({ when }) => when?.(query.state.data, query, client)))
      .map((query) => query.queryKey[1])
      .sort();
    expect(chosen).toEqual(["CORE-1", "CORE-2"]);
  });

  test("a move refreshes both trees, including the old parent's other owner and later pages", () => {
    const client = new QueryClient();
    const branch = (owner: string, parent: string, ...children: string[]) => {
      client.setQueryData([...childBranchKey, parent, owner], {
        pages: children.map((key) => ({ nodes: [{ child: { key } }] })),
      });
    };
    branch("OLD-1", "OLD-1", "OLD-2", "OLD-9");
    branch("OLD-1", "OLD-2", "OLD-4");
    branch("OLD-1", "OLD-4", "OLD-5", "CORE-3");
    branch("OLD-4", "OLD-4", "OLD-5", "CORE-3");
    branch("OLD-1", "OLD-9", "OLD-10");
    branch("NEW-1", "NEW-1", "NEW-2", "NEW-9");
    branch("NEW-1", "NEW-2", "NEW-4");
    branch("NEW-1", "NEW-4", "NEW-5");
    branch("NEW-1", "NEW-9", "NEW-10");

    const moved = issueUpdated({ ancestors: ["NEW-4", "NEW-2", "NEW-1"], changed: ["parent"] });
    refreshQueries(client, refreshChildIssuePages(moved));
    const stale = client
      .getQueryCache()
      .getAll()
      .filter((query) => query.state.isInvalidated)
      .map(({ queryKey }) => `${queryKey[2]}/${queryKey[1]}`)
      .sort();
    expect(stale).toEqual([
      "NEW-1/NEW-1",
      "NEW-1/NEW-2",
      "NEW-1/NEW-4",
      "OLD-1/OLD-1",
      "OLD-1/OLD-2",
      "OLD-1/OLD-4",
      "OLD-4/OLD-4",
    ]);
  });

  test("a move off the unread page updates remaining only for the branch it left", () => {
    const client = new QueryClient();
    for (const project of ["CORE", "OTHER"]) {
      const parent = `${project}-1`;
      const first = { key: `${project}-2` };
      client.setQueryData(["issue", parent], { children: [first, { key: `${project}-3` }] });
      client.setQueryData([...childBranchKey, parent, parent], {
        pages: [{ nodes: [{ child: first }], remaining: 1 }],
      });
    }
    const moved = issueUpdated({ ancestors: ["NEW-1"], changed: ["parent"] });
    refreshQueries(client, refreshChildIssuePages(moved));
    const changed = client
      .getQueryCache()
      .getAll()
      .filter((query) => query.state.isInvalidated)
      .map((query) => query.queryKey);
    expect(changed).toEqual([[...childBranchKey, "CORE-1", "CORE-1"]]);
  });

  test("a second move does not revisit the tree that lost its last child", () => {
    const client = new QueryClient();
    const branch = (parent: string, child: string) => {
      client.setQueryData([...childBranchKey, parent, "ROOT-1"], {
        pages: [{ nodes: [{ child: { key: child } }] }],
      });
    };
    branch("OLD-1", "OLD-2");
    branch("OLD-2", "CORE-3");
    branch("NEXT-1", "NEXT-2");
    const move = (ancestors: string[]) => {
      const moved = issueUpdated({ ancestors, changed: ["parent"] });
      refreshQueries(client, refreshChildIssuePages(moved));
    };
    move(["NEXT-2", "NEXT-1"]);
    expect(client.getQueryState([...childBranchKey, "OLD-2", "ROOT-1"])?.isInvalidated).toBe(true);
    // The now-empty branch unmounted before its refetch finished. Its old page is still cached.
    branch("OLD-1", "OLD-2");
    branch("NEXT-1", "NEXT-2");
    branch("NEXT-2", "CORE-3");
    move(["OUT-1"]);
    const stale = (parent: string) =>
      client.getQueryState([...childBranchKey, parent, "ROOT-1"])?.isInvalidated;
    expect(stale("NEXT-2")).toBe(true);
    expect(stale("NEXT-1")).toBe(true);
    expect(stale("OLD-1")).toBe(false);
  });

  test("renaming an issue reads the chain above it and leaves its child page alone", () => {
    const retitled = issueUpdated({ ancestors: ["CORE-2", "CORE-1"], changed: ["title"] });
    expect(keysOf(retitled)).toContain(JSON.stringify([...childBranchKey, "CORE-2"]));
    expect(keysOf(retitled)).toContain(JSON.stringify([...childBranchKey, "CORE-1"]));
    expect(keysOf(retitled)).not.toContain(JSON.stringify([...childBranchKey, "CORE-3"]));
    expect(keysOf(retitled)).not.toEqual([JSON.stringify(childBranchKey)]);
  });
});
