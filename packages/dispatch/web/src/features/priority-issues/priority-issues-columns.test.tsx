import { expect, test } from "bun:test";
import type { IssueListItemV2 } from "@legion/contracts/dispatch-api-v2";
import { render, screen } from "@testing-library/react";

import { dayWords, READING } from "./priority-issue-lines";
import {
  OrderCell,
  type PriorityIssueRowActions,
  PriorityIssueRowActionsContext,
} from "./priority-issues-columns";
import type { PriorityIssueItem } from "./priority-issues-model";

const ITEM: PriorityIssueItem = {
  issue: { key: "CORE-1", title: "First priority" } as IssueListItemV2,
  milestones: READING,
  order: "#1",
  place: 1,
  project: "CORE",
};

function actions(canReorder: boolean): PriorityIssueRowActions {
  return {
    canReorder,
    canWrite: true,
    compact: false,
    days: dayWords("UTC", 0),
    onDragEnd: () => undefined,
    onDragStart: () => undefined,
    onMove: () => undefined,
    onOpen: () => undefined,
    onSeen: () => undefined,
    openKey: undefined,
  };
}

test("the drag handle tells, on hover and to a screen reader, what a new order changes", () => {
  render(
    <PriorityIssueRowActionsContext.Provider value={actions(true)}>
      <OrderCell item={ITEM} />
    </PriorityIssueRowActionsContext.Provider>
  );

  const handle = screen.getByRole("button", {
    name: "Move #1 CORE-1 First priority: drag it, or press the up and down arrows",
  });
  expect(handle.getAttribute("title")).toBe(
    "The order steers the agents only for the issues that block a priority."
  );
});
