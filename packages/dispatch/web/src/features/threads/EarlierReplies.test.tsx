import { expect, test } from "bun:test";
import { render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { dsGhostControlStart } from "../../components/design-controls";
import { textPrimaryOnSurface } from "../../theme/classes";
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

test("the control draws the ghost control that starts its line unless its host hands another box", () => {
  const replies = () => <p>A reply.</p>;
  const drawn = render(
    <>
      <EarlierReplies count={2} onToggle={() => undefined} open={false} replies={replies} />
      <EarlierReplies
        controlClassName="ds-control h-7 pointer-coarse:h-9"
        count={3}
        onToggle={() => undefined}
        open={false}
        replies={replies}
      />
    </>
  );
  try {
    // Every surface of today draws the box it drew; Threads hands its box at the pointer's
    // height (dispatch://INFRA-6935, content U8).
    expect(drawn.getByRole("button", { name: "Show 2 earlier replies" }).className).toBe(
      `${dsGhostControlStart} ${textPrimaryOnSurface}`
    );
    expect(drawn.getByRole("button", { name: "Show 3 earlier replies" }).className).toBe(
      `ds-control h-7 pointer-coarse:h-9 ${textPrimaryOnSurface}`
    );
  } finally {
    drawn.unmount();
  }
});

/** A fold over `count` replies read, with `notRead` earlier replies its host has not read, which
 *  each press of the second control reads 200 of, as Threads' opened record pages them (S10). */
function PagedFold({
  count,
  notRead,
  repliesBeforeControl,
}: {
  readonly count: number;
  readonly notRead: number;
  readonly repliesBeforeControl?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [left, setLeft] = useState(notRead);
  return (
    <EarlierReplies
      count={count}
      earlier={{
        count: left,
        onRead: () => setLeft((value) => Math.max(0, value - 200)),
        reading: false,
      }}
      onToggle={() => setOpen((value) => !value)}
      open={open}
      replies={(id) => (
        <ol aria-label="Earlier replies" id={id}>
          <li>A reply read.</li>
        </ol>
      )}
      repliesBeforeControl={repliesBeforeControl}
    />
  );
}

for (const before of [undefined, true]) {
  test(`a host that reads its thread a page at a time names every earlier reply folded, and the replies not read on a second control at the ${before ? "foot" : "head"} of the replies once open`, async () => {
    const user = userEvent.setup();
    const view = render(<PagedFold count={198} notRead={657} repliesBeforeControl={before} />);
    try {
      const fold = view.getByRole("button", { name: "Show 855 earlier replies" });
      expect(view.getAllByRole("button")).toHaveLength(1);
      await user.click(fold);
      expect(fold).toHaveAccessibleName("Show fewer replies");
      const list = view.getByRole("list", { name: "Earlier replies" });
      for (const left of [657, 457, 257, 57]) {
        const more = view.getByRole("button", { name: `Show ${left} earlier replies` });
        expect(more).toHaveAttribute("aria-controls", list.id);
        // Over the replies in Oldest first, under them where the tree is drawn first.
        expect(more.compareDocumentPosition(list)).toBe(before ? 2 : 4);
        await user.click(more);
      }
      expect(view.getAllByRole("button")).toEqual([fold]);
      await user.click(fold);
      expect(fold).toHaveAccessibleName("Show 198 earlier replies");
      expect(view.queryByRole("list")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

test("a fold whose replies are all unread pages still draws its control, and a read out holds the second control", async () => {
  const view = render(
    <EarlierReplies
      count={0}
      earlier={{ count: 3, onRead: () => {}, reading: true }}
      onToggle={() => {}}
      open
      replies={() => <p>A reply.</p>}
    />
  );
  try {
    expect(view.getByRole("button", { name: "Show fewer replies" })).toBeTruthy();
    expect(view.getByRole("button", { name: "Show 3 earlier replies" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
  } finally {
    view.unmount();
  }
});
