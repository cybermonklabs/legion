import { expect, mock, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { BlockReferenceRail } from "./BlockReferenceRail";

const one = { id: "first", count: 1, top: 27 };
const three = { id: "second", count: 3, top: 149 };
const none = { id: "third", count: 0, top: 201 };

test("N11: the rail puts one button at each referenced block and disappears without references", () => {
  const onFilterBlock = mock();
  const onFocusBlock = mock();
  const { rerender } = render(
    <BlockReferenceRail
      items={[one, none, three]}
      onFilterBlock={onFilterBlock}
      onFocusBlock={onFocusBlock}
    />
  );

  const rail = within(screen.getByRole("complementary", { name: "Block references" }));
  expect(rail.getAllByRole("button")).toHaveLength(2);
  expect(rail.getByRole("button", { name: "1 references on block" })).toHaveStyle({ top: "27px" });
  expect(rail.getByRole("button", { name: "3 references on block" })).toHaveStyle({ top: "149px" });

  rerender(
    <BlockReferenceRail items={[none]} onFilterBlock={onFilterBlock} onFocusBlock={onFocusBlock} />
  );
  expect(screen.queryByRole("complementary", { name: "Block references" })).not.toBeInTheDocument();
});

test("N12: selecting a reference count filters to its block before focusing it", async () => {
  const user = userEvent.setup();
  const calls: string[] = [];
  render(
    <BlockReferenceRail
      items={[one, three]}
      onFilterBlock={(id) => calls.push(`filter ${id}`)}
      onFocusBlock={(id) => calls.push(`focus ${id}`)}
    />
  );

  await user.click(screen.getByRole("button", { name: "3 references on block" }));
  expect(calls).toEqual(["filter second", "focus second"]);
});
