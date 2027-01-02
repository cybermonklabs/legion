import { expect, mock, test } from "bun:test";
import { type ColumnDef, getCoreRowModel, useReactTable } from "@tanstack/react-table";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import type { IssueSummary } from "../../api/types";
import { AllInContext } from "./issues-table-columns";
import type { Item } from "./issues-table-model";
import { IssueTableSelection } from "./issues-table-page";

const item = (key: string): Item => ({
  author: "ann",
  claimedBy: "",
  claimFree: true,
  epic: "",
  issue: { key, title: `Issue ${key}` } as IssueSummary,
  search: key,
});

const ITEMS = [item("CORE-1"), item("CORE-2")];
const COLUMNS: ColumnDef<Item>[] = [{ accessorFn: ({ issue }) => issue.key, id: "key" }];
const SELECTED = { "0": true };
const nothing = () => {};

function Selection({
  allIn = true,
  busy = false,
  onPress,
  unansweredEpic,
  unread,
}: {
  allIn?: boolean;
  busy?: boolean;
  onPress: () => void;
  unansweredEpic?: string;
  unread?: string;
}): ReactNode {
  const table = useReactTable({
    columns: COLUMNS,
    data: ITEMS,
    getCoreRowModel: getCoreRowModel(),
    onRowSelectionChange: onPress,
    state: { rowSelection: SELECTED },
  });
  return (
    <AllInContext.Provider value={allIn}>
      <IssueTableSelection
        barRef={{ current: null }}
        busy={busy}
        epics={[]}
        marked={() => []}
        moveTo={onPress}
        newEpic={onPress}
        returnFocus={() => null}
        startNext={onPress}
        table={table}
        unansweredEpic={unansweredEpic}
        unread={unread}
      />
    </AllInContext.Provider>
  );
}

const STEPS = [
  "Select all 2 matching",
  "Start next",
  "Move",
  "Take out of epic",
  "New epic from these",
  "Clear selection",
];

const step = (name: string) => screen.getByRole("button", { name });

test("while a change is out each step of the selection bar is busy, stays in the tab order and takes no press", async () => {
  const user = userEvent.setup();
  const onPress = mock(nothing);
  const view = render(<Selection busy onPress={onPress} />);
  try {
    for (const name of STEPS) {
      expect(step(name)).toHaveAttribute("aria-busy", "true");
      await user.click(step(name));
      expect(step(name)).toHaveFocus();
    }
    expect(onPress).not.toHaveBeenCalled();
    expect(step("Move")).not.toHaveAccessibleDescription();

    view.rerender(<Selection onPress={onPress} />);
    for (const name of STEPS) expect(step(name)).not.toHaveAttribute("aria-busy");
    await user.click(step("Take out of epic"));
    expect(onPress).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("Move and New epic from these say what they wait for", async () => {
  const user = userEvent.setup();
  const onPress = mock(nothing);
  const view = render(<Selection onPress={onPress} unansweredEpic="Platform" />);
  try {
    expect(step("Move")).toHaveAccessibleDescription("Choose an epic first.");
    expect(step("New epic from these")).toHaveAccessibleDescription(
      "Dismiss the note about the epic “Platform” first."
    );
    await user.click(step("Move"));
    await user.click(step("New epic from these"));
    expect(onPress).not.toHaveBeenCalled();

    view.rerender(<Selection onPress={onPress} />);
    expect(step("New epic from these")).not.toHaveAccessibleDescription();
  } finally {
    view.unmount();
  }
});

test("Start next is busy until every issue is in, and says so when they could not be read", () => {
  const view = render(<Selection allIn={false} onPress={nothing} />);
  try {
    const start = step("Start next once every issue is in");
    expect(start).toHaveAttribute("aria-busy", "true");
    expect(start).toHaveAttribute("aria-disabled", "true");
    expect(start).not.toHaveAccessibleDescription();

    view.rerender(<Selection allIn={false} onPress={nothing} unread="Could not load issues." />);
    expect(start).not.toHaveAttribute("aria-busy");
    expect(start).toHaveAttribute("aria-disabled", "true");
    expect(start).toHaveAccessibleDescription("Could not load issues.");
  } finally {
    view.unmount();
  }
});
