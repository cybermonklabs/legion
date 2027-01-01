import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";

import { useReadAgainFocus } from "./read-again-focus";

function Rows({ again, drawn }: { again: boolean; drawn: number }): ReactNode {
  const holder = useRef<HTMLHeadingElement>(null);
  const rows = useRef<HTMLUListElement>(null);
  const focus = useReadAgainFocus(again, holder, rows, "data-row");
  return (
    <div>
      <h2 ref={holder} tabIndex={-1}>
        Rows
      </h2>
      <ul {...focus} ref={rows}>
        {again
          ? null
          : ["a", "b"].map((row) => (
              <li data-row={row} key={row}>
                <button type="button">Open {row}</button>
              </li>
            ))}
      </ul>
      <button type="button">Elsewhere</button>
      <output>{drawn}</output>
    </div>
  );
}

async function focusOpenB(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  await user.tab();
  await user.tab();
  expect(screen.getByRole("button", { name: "Open b" })).toHaveFocus();
}

test("a reader who moves the focus elsewhere while the rows are read again keeps it there once they are back", async () => {
  const user = userEvent.setup();
  const view = render(<Rows again={false} drawn={0} />);
  try {
    await focusOpenB(user);
    view.rerender(<Rows again drawn={0} />);
    expect(screen.getByRole("heading", { name: "Rows" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "Elsewhere" }));
    view.rerender(<Rows again={false} drawn={0} />);
    expect(screen.getByRole("button", { name: "Elsewhere" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a reader who puts the focus down on the page while the rows are read again does not get it pulled to the heading", async () => {
  const user = userEvent.setup();
  const view = render(<Rows again={false} drawn={0} />);
  try {
    await focusOpenB(user);
    view.rerender(<Rows again drawn={0} />);
    expect(screen.getByRole("heading", { name: "Rows" })).toHaveFocus();

    await user.click(document.body);
    expect(document.activeElement).toBe(document.body);
    view.rerender(<Rows again drawn={1} />);
    expect(document.activeElement).toBe(document.body);
    view.rerender(<Rows again={false} drawn={1} />);
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});

test("a reader who left the rows for the page before they are read again does not get the focus pulled to the heading", async () => {
  const user = userEvent.setup();
  const view = render(<Rows again={false} drawn={0} />);
  try {
    await focusOpenB(user);
    await user.click(document.body);
    await act(async () => {});
    expect(document.activeElement).toBe(document.body);

    view.rerender(<Rows again drawn={0} />);
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});
