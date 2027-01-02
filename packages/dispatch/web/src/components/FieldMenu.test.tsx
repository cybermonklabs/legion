import { afterEach, expect, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { FieldMenu } from "./FieldMenu";

afterEach(cleanup);

function Since(): ReactNode {
  const [day, setDay] = useState("");
  return (
    <>
      <output aria-label="Since">{day}</output>
      <FieldMenu
        groups={[
          {
            fields: [
              {
                day,
                id: "since",
                kind: "day",
                label: "Updated since",
                name: "Filter by updated since",
                onChange: setDay,
                value: day === "" ? undefined : `the day ${day}`,
              },
            ],
            id: "filter",
          },
        ]}
      />
    </>
  );
}

const since = () => screen.getByRole("status", { name: "Since" }).textContent;

test("a day row opens on its date box, takes a whole date, reads it back, and clears it", async () => {
  const user = userEvent.setup();
  render(<Since />);
  const row = screen.getByRole("button", { name: "Filter by updated since" });
  expect(row).toHaveTextContent("Updated sinceAny");
  act(() => row.focus());
  await user.keyboard("{ArrowRight}");
  expect(row).toHaveAttribute("aria-expanded", "true");
  const box = screen.getByLabelText("Updated since");
  expect(box).toHaveFocus();
  expect(screen.queryByRole("button", { name: "No updated since picked" })).toBeNull();

  await user.type(box, "0002-11-22");
  expect(since()).toBe("");
  await user.clear(box);
  await user.type(box, "2026-11-22");
  expect(since()).toBe("2026-11-22");
  expect(row).toHaveTextContent("Updated sincethe day 2026-11-22");
  expect(box).toHaveFocus();

  await user.click(screen.getByRole("button", { name: "Clear updated since" }));
  expect(since()).toBe("");
  expect(box).toHaveValue("");
  expect(row).toHaveTextContent("Updated sinceAny");
});

test("Enter and Escape in the date box close it and give the focus back to its row", async () => {
  const user = userEvent.setup();
  render(<Since />);
  const row = screen.getByRole("button", { name: "Filter by updated since" });
  for (const key of ["{Enter}", "{Escape}"]) {
    await user.click(row);
    expect(screen.getByLabelText("Updated since")).toHaveFocus();
    await user.keyboard(key);
    expect(screen.queryByLabelText("Updated since")).toBeNull();
    expect(row).toHaveFocus();
  }
});

test("Shift+Tab from the date box closes it and gives the focus back to its row", async () => {
  const user = userEvent.setup();
  render(<Since />);
  const row = screen.getByRole("button", { name: "Filter by updated since" });
  await user.click(row);
  expect(screen.getByLabelText("Updated since")).toHaveFocus();
  await user.tab({ shift: true });
  expect(screen.queryByLabelText("Updated since")).toBeNull();
  expect(row).toHaveAttribute("aria-expanded", "false");
  expect(row).toHaveFocus();
});
