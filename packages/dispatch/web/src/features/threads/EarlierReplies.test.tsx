import { expect, test } from "bun:test";
import { render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { EarlierReplies } from "./EarlierReplies";

function Fold({ repliesBeforeControl }: { readonly repliesBeforeControl?: boolean }) {
  const [open, setOpen] = useState(false);
  return (
    <EarlierReplies
      count={2}
      onToggle={() => setOpen((value) => !value)}
      open={open}
      replies={(id) => (
        <ol aria-label="Earlier replies" id={id}>
          <li>The parent.</li>
          <li>The child.</li>
        </ol>
      )}
      repliesBeforeControl={repliesBeforeControl}
      unread={1}
    />
  );
}

for (const before of [undefined, true]) {
  test(`${before ? "the opted-in tree precedes" : "the default replies follow"} the fold control, with the same fold labels and target`, async () => {
    const view = render(<Fold repliesBeforeControl={before} />);
    try {
      expect(view.queryByRole("list")).toBeNull();
      const button = view.getByRole("button", { name: "Show 2 earlier replies (1 new)" });
      await userEvent.setup().click(button);
      const list = view.getByRole("list", { name: "Earlier replies" });
      expect(button).toHaveAttribute("aria-controls", list.id);
      expect(button).toHaveAttribute("aria-expanded", "true");
      expect(button).toHaveAccessibleName("Show fewer replies");
      expect(button.compareDocumentPosition(list)).toBe(before ? 2 : 4);
      expect(
        within(list)
          .getAllByRole("listitem")
          .map((item) => item.textContent)
      ).toEqual(["The parent.", "The child."]);
      await userEvent.setup().click(button);
      expect(view.queryByRole("list")).toBeNull();
      expect(button).toHaveAccessibleName("Show 2 earlier replies (1 new)");
    } finally {
      view.unmount();
    }
  });
}

test("a thread without folded replies draws no control or reply slot", () => {
  const view = render(
    <EarlierReplies
      count={0}
      onToggle={() => {
        throw new Error("No fold exists.");
      }}
      open
      replies={() => <p>A reply slot.</p>}
    />
  );
  try {
    expect(view.container.textContent).toBe("");
  } finally {
    view.unmount();
  }
});
