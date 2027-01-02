import { expect, test } from "bun:test";
import type { Column } from "@tanstack/react-table";
import { render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { ColumnFilter } from "./ColumnFilter";
import { rangeWords } from "./RangeFilter";

function closed(
  value: string | undefined,
  wrote: (string | undefined)[]
): Column<unknown, unknown> {
  return {
    columnDef: { header: "Closed", meta: { range: true } },
    getFilterValue: () => value,
    id: "closed",
    setFilterValue: (next: string | undefined) => wrote.push(next),
  } as unknown as Column<unknown, unknown>;
}

function Header({ column }: { column: Column<unknown, unknown> }): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <ColumnFilter
      column={column}
      counts={new Map()}
      noun={{
        group: { many: "groups", one: "group" },
        line: { many: "rows", one: "row" },
        many: "issues",
        one: "issue",
      }}
      onOpenChange={setOpen}
      open={open}
      unloaded={[]}
    />
  );
}

async function enter(user: UserEvent, label: string, day: string) {
  await user.click(screen.getByLabelText(label));
  await user.paste(day);
}

test("the days from and to are both included, and the choice closes the panel and keeps the reader on its button", async () => {
  const user = userEvent.setup();
  const wrote: (string | undefined)[] = [];
  render(<Header column={closed(undefined, wrote)} />);
  const trigger = screen.getByRole("button", { name: "Filter Closed" });
  await user.click(trigger);
  await enter(user, "Closed from", "2026-11-03");
  await enter(user, "Closed to", "2026-11-09");
  await user.click(screen.getByRole("button", { name: "Apply" }));
  expect(wrote).toEqual(["2026-11-03..2026-11-10"]);
  expect(screen.queryByLabelText("Closed from")).toBeNull();
  expect(trigger).toHaveFocus();
});

test("a range with one end leaves the other open, and no end at all writes nothing", async () => {
  const user = userEvent.setup();
  const wrote: (string | undefined)[] = [];
  render(<Header column={closed(undefined, wrote)} />);
  await user.click(screen.getByRole("button", { name: "Filter Closed" }));
  await user.click(screen.getByRole("button", { name: "Apply" }));
  expect(wrote).toEqual([]);
  await enter(user, "Closed to", "2026-11-09");
  await user.click(screen.getByRole("button", { name: "Apply" }));
  await user.click(screen.getByRole("button", { name: "Filter Closed" }));
  await enter(user, "Closed from", "2026-11-03");
  await user.click(screen.getByRole("button", { name: "Apply" }));
  expect(wrote).toEqual(["..2026-11-10", "2026-11-03.."]);
});

test("a last day before the first one is refused, and the panel keeps both days to change", async () => {
  const user = userEvent.setup();
  const wrote: (string | undefined)[] = [];
  render(<Header column={closed(undefined, wrote)} />);
  await user.click(screen.getByRole("button", { name: "Filter Closed" }));
  await enter(user, "Closed from", "2026-11-10");
  expect(screen.getByLabelText("Closed to")).toHaveAttribute("min", "2026-11-10");
  await enter(user, "Closed to", "2026-11-03");
  expect(screen.getByLabelText("Closed from")).toHaveAttribute("max", "2026-11-03");
  await user.click(screen.getByRole("button", { name: "Apply" }));
  expect(wrote).toEqual([]);
  expect(screen.getByLabelText("Closed from")).toHaveValue("2026-11-10");
  expect(screen.getByLabelText("Closed to")).toHaveValue("2026-11-03");
});

test("one press sets the last 1, 7, 28 or 90 days, or takes the window off", async () => {
  const user = userEvent.setup();
  const wrote: (string | undefined)[] = [];
  render(<Header column={closed(undefined, wrote)} />);
  const trigger = screen.getByRole("button", { name: "Filter Closed" });
  for (const label of ["1 day", "7 days", "28 days", "90 days", "All"]) {
    await user.click(trigger);
    await user.click(screen.getByRole("button", { name: label }));
  }
  expect(wrote).toEqual(["1d", "7d", "28d", "90d", undefined]);
});

test("the panel opens on the window in force", async () => {
  const user = userEvent.setup();
  const view = render(<Header column={closed("2026-11-03..2026-11-10", [])} />);
  await user.click(screen.getByRole("button", { name: "Filter Closed" }));
  expect(screen.getByLabelText("Closed from")).toHaveValue("2026-11-03");
  expect(screen.getByLabelText("Closed to")).toHaveValue("2026-11-09");
  expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "false");
  view.unmount();

  render(<Header column={closed("7d", [])} />);
  await user.click(screen.getByRole("button", { name: "Filter Closed" }));
  expect(screen.getByRole("button", { name: "7 days" })).toHaveAttribute("aria-pressed", "true");
  expect(screen.getByRole("button", { name: "28 days" })).toHaveAttribute("aria-pressed", "false");
});

test("a window reads in the reader's words, a range by the days the panel shows", () => {
  expect(rangeWords("1d")).toBe("Last 1 day");
  expect(rangeWords("28d")).toBe("Last 28 days");
  expect(rangeWords("2026-11-03..2026-11-10")).toBe("2026-11-03 to 2026-11-09");
  expect(rangeWords("2026-11-03..")).toBe("From 2026-11-03");
  expect(rangeWords("..2026-11-10")).toBe("To 2026-11-09");
  expect(rangeWords("someday")).toBe("someday");
});
