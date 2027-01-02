import { afterEach, expect, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { groupItems } from "./InboxGroups";

afterEach(cleanup);

function drawGroup({
  folded = false,
  held,
  label,
}: {
  folded?: boolean;
  held: number;
  label: string | undefined;
}): string[] {
  const shown: string[] = [];
  render(
    <ul>
      {groupItems({
        folded,
        group: { key: "band-1", label, rows: [] },
        held,
        onShowMore: (key) => shown.push(key),
        onToggleFold: () => undefined,
        rows: [],
      })}
    </ul>
  );
  return shown;
}

test.each([
  ["more than one page of a named group", 57, "P1", "Show 50 more in P1"],
  [
    "less than one page of a named group",
    7,
    "No priority level",
    "Show 7 more in No priority level",
  ],
  ["a list in one group", 7, undefined, "Show 7 more"],
] as const)(
  "Show more says how many rows it adds and asks for its group: %s",
  async (_case, held, label, words) => {
    const user = userEvent.setup();
    const shown = drawGroup({ held, label });
    const more = screen.getByRole("button", { name: words });
    expect(more.textContent).toBe(words);
    expect(more).toHaveAttribute("data-inbox-show-more", "band-1");
    await user.click(more);
    expect(shown).toEqual(["band-1"]);
  }
);

test.each([
  ["holds no row back", { held: 0, label: "P1" }],
  ["is folded", { folded: true, held: 57, label: "P1" }],
])("a group that %s offers no Show more", (_case, drawn) => {
  drawGroup(drawn);
  expect(screen.queryByRole("button", { name: /^Show/ })).toBeNull();
});
