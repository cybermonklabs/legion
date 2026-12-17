import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { useRef, useState } from "react";

import { usePendingLanding } from "./reading-view-landing";

/** A list of one row and a view that draws the open row's target only once `drawn` is set, as a
 *  decision block draws a skeleton first. */
function Host({ drawn }: { drawn: boolean }) {
  const rootRef = useRef<HTMLDivElement>(null);
  const [openId, setOpenId] = useState<string | undefined>(undefined);
  const hold = usePendingLanding<string>({
    find: (root, want) => {
      const target = root.querySelector<HTMLElement>(`[data-target="${want.target}"]`);
      return target === null ? null : () => target.focus();
    },
    openId,
    rootRef,
  });
  return (
    <>
      <div data-inbox-row="a">
        <button
          onClick={() => {
            hold("a", "answer");
            setOpenId("a");
          }}
          type="button"
        >
          Open A
        </button>
      </div>
      <button type="button">Elsewhere</button>
      <div ref={rootRef}>
        {openId === "a" && drawn ? (
          <button data-target="answer" type="button">
            Answer box
          </button>
        ) : null}
      </div>
    </>
  );
}

test("a held landing waits for the open row to draw its target, then focuses it once", () => {
  const view = render(<Host drawn={false} />);
  try {
    const open = screen.getByRole("button", { name: "Open A" });
    act(() => open.focus());
    act(() => open.click());
    expect(screen.queryByRole("button", { name: "Answer box" })).toBeNull();
    view.rerender(<Host drawn />);
    expect(screen.getByRole("button", { name: "Answer box" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a reader who moves the focus out of the rows before the target draws keeps it there", () => {
  const view = render(<Host drawn={false} />);
  try {
    const open = screen.getByRole("button", { name: "Open A" });
    act(() => open.focus());
    act(() => open.click());
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    view.rerender(<Host drawn />);
    expect(elsewhere).toHaveFocus();
  } finally {
    view.unmount();
  }
});
