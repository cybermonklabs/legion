import { expect, mock, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import type { ColumnDef } from "@tanstack/react-table";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { getCoreRowModel, useReactTable } from "../../components/DataTable";
import { AllInContext } from "./issues-table-columns";
import type { Item } from "./issues-table-model";
import { IssueTableSelection } from "./issues-table-page";

const item = (key: string): Item => ({
  author: "ann",
  claimedBy: "",
  claimFree: true,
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
  unread,
}: {
  allIn?: boolean;
  busy?: boolean;
  onPress: () => void;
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
        marked={() => []}
        returnFocus={() => null}
        starting={undefined}
        startNext={onPress}
        table={table}
        unread={unread}
      />
    </AllInContext.Provider>
  );
}

const STEPS = ["Select all 2 matching", "Start next", "Clear selection"];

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

    view.rerender(<Selection onPress={onPress} />);
    for (const name of STEPS) expect(step(name)).not.toHaveAttribute("aria-busy");
    await user.click(step("Start next"));
    expect(onPress).toHaveBeenCalledTimes(1);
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
