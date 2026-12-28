import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import {
  type BoardCellAddress,
  type BoardPages,
  type BoardReadScope,
  boardPageQuery,
} from "../../api/board-reads";
import type { IssueSummary } from "../../api/types";
import { cachedBoardCards, placeInBoardCache } from "./board-cache";
import { moveIssueToLane } from "./board-model";

function issue(overrides: Partial<IssueSummary>): IssueSummary {
  return {
    advances: [],
    advances_revision: 0,
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    key: "CORE-1",
    title: "Core work",
    status: "todo",
    priority: null,
    resolved_priority: overrides.priority ?? null,
    priority_from: null,
    rank: "U",
    labels: [],
    parent: null,
    blocked_by: [],
    needs: [],
    primary_artifact_id: "artifact-1",
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    updated_at: "2026-09-12T00:00:00Z",
    closed_at: null,
    created_by: null,
    created_at: "2026-09-12T00:00:00Z",
    last_seq: 1,
    status_seq: null,
    legion_label_seq: null,
    legion_label_by: null,
    open_asks: 0,
    progress: { tasks: null, children: null },
    ...overrides,
  };
}

const scope: BoardReadScope = { project: "CORE", filters: {}, lanes: true };

function page(items: IssueSummary[]): BoardPages {
  return {
    pageParams: [0],
    pages: [{ items, limit: 50, offset: 0, total: items.length }],
  };
}

function cell(client: QueryClient, address: BoardCellAddress): BoardPages | undefined {
  return client.getQueryData<BoardPages>(
    boardPageQuery(scope.project, scope.filters, address).queryKey
  );
}

test("a lane drop of a card shown in another lane by a pick that is out takes it from the cell that holds it", () => {
  const client = new QueryClient();
  const anchor = issue({ key: "CORE-1", priority: 0, rank: "a" });
  const picked = issue({ key: "CORE-2", priority: 1, rank: "b" });
  const seeded: [BoardCellAddress, IssueSummary[]][] = [
    [{ status: "todo", lane: 0 }, [anchor]],
    [{ status: "todo", lane: 1 }, []],
    [{ status: "todo", lane: 3 }, [picked]],
  ];
  for (const [address, items] of seeded) {
    client.setQueryData(
      boardPageQuery(scope.project, scope.filters, address).queryKey,
      page(items)
    );
  }
  const previous = cachedBoardCards(client, scope);
  const moved = moveIssueToLane(previous, "CORE-2", "todo", 0, 0);
  expect(moved).toBeDefined();

  placeInBoardCache(client, scope, moved?.issues ?? [], previous);

  const left = cell(client, { status: "todo", lane: 1 })?.pages[0];
  expect(left, "the P1 cell, which showed the card but never held it").toMatchObject({
    items: [],
    total: 0,
  });
  const held = cell(client, { status: "todo", lane: 3 })?.pages[0];
  expect(held, "the P3 cell, whose page held the card").toMatchObject({ items: [], total: 0 });
  const landed = cell(client, { status: "todo", lane: 0 })?.pages[0];
  expect(landed?.items?.map(({ key }) => key)).toEqual(["CORE-2", "CORE-1"]);
  expect(landed?.total).toBe(2);
});
