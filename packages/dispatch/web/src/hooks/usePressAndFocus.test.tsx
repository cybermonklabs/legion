import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, useState } from "react";

import { usePressAndFocus } from "./usePressAndFocus";

/** A list whose Show more waits on `read`, then draws one row more and moves the focus to it. The
 *  control takes every press, held or not, so a second press reaches the hook. */
function List({ read }: { read: () => Promise<unknown> }): ReactNode {
  const [rows, setRows] = useState(0);
  const { busy, press } = usePressAndFocus();
  return (
    <>
      {Array.from({ length: rows }, (_, index) => (
        <button key={`row-${index}`} type="button">
          Row {index}
        </button>
      ))}
      <button
        aria-disabled={busy || undefined}
        onClick={() =>
          void press({
            draw: () => setRows(rows + 1),
            focusTarget: () => screen.queryByRole("button", { name: `Row ${rows}` }),
            read,
          })
        }
        type="button"
      >
        Show more
      </button>
    </>
  );
}

// A second press made before React draws the first finds the render's `busy` still false; the
// hold the press takes as it lands turns it away.
test("two presses of Show more before a render send one read, and its row is drawn with the focus on it", async () => {
  const next = Promise.withResolvers<void>();
  let reads = 0;
  const view = render(
    <List
      read={() => {
        reads += 1;
        return next.promise;
      }}
    />
  );
  try {
    const more = screen.getByRole("button", { name: "Show more" });
    act(() => {
      more.click();
      more.click();
    });
    expect(reads, "the second press sent a read of its own").toBe(1);
    expect(more).toHaveAttribute("aria-disabled", "true");

    await act(async () => next.resolve());
    expect(screen.getAllByRole("button", { name: /^Row / })).toHaveLength(1);
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Row 0" }));
    expect(more).not.toHaveAttribute("aria-disabled");
  } finally {
    view.unmount();
  }
});

test("a press whose read fails lets go of Show more, and draws and moves the focus as one whose read answered", async () => {
  const view = render(<List read={() => Promise.reject(new Error("the next page is down"))} />);
  try {
    const more = screen.getByRole("button", { name: "Show more" });
    await act(async () => more.click());
    expect(more).not.toHaveAttribute("aria-disabled");
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Row 0" }));
  } finally {
    view.unmount();
  }
});
