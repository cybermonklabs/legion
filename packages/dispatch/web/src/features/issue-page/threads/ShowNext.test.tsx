import { expect, mock, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { disarm } from "../../../__tests__/armed-press";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { AUTHOR_TEXT_ATTRIBUTE } from "../page-structure";
import { DASHBOARD_WORDS } from "../page-words";
import { ShowNext } from "./ShowNext";

test("the control for the next rows marks the number left as a value, and while rows are read it says so, keeps the focus and takes no press", async () => {
  const user = userEvent.setup();
  const show = mock(() => {});
  const { rerender } = render(<ShowNext busy={false} left={7} onShow={show} />);
  const button = screen.getByRole("button", {
    name: `${DASHBOARD_WORDS.next_twenty} · 7 ${DASHBOARD_WORDS.left}`,
  });
  const values = [...button.querySelectorAll(`[${AUTHOR_TEXT_ATTRIBUTE}]`)];
  expect(values.map((value) => value.textContent)).toEqual(["7"]);
  expect(button.getAttribute("data-palette")).toBe("page");
  await user.click(button);
  expect(show).toHaveBeenCalledTimes(1);

  rerender(<ShowNext busy left={7} onShow={show} />);
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.getAttribute("aria-disabled")).toBe("true");
  await user.click(button);
  await user.keyboard("{Enter}");
  expect(show).toHaveBeenCalledTimes(1);
  expect(document.activeElement).toBe(button);
});

test("the control for the next rows is not drawn when none is left", () => {
  render(<ShowNext busy={false} left={0} onShow={() => {}} />);
  expect(screen.queryByRole("button")).toBeNull();
});

function LastRows({ read }: { readonly read: Promise<void> | undefined }): ReactNode {
  const [state, setState] = useState<"all" | "more" | "reading">("more");
  const rows = state === "all" ? ["One", "Two", "Three"] : ["One", "Two"];
  return (
    <main tabIndex={-1}>
      <ol>
        {rows.map((row) => (
          <li key={row}>
            <a href={`#${row}`}>{row}</a>
          </li>
        ))}
      </ol>
      <ShowNext
        busy={state === "reading"}
        left={state === "all" ? 0 : 1}
        onShow={() => {
          setState(read === undefined ? "all" : "reading");
          void read?.then(() => setState("all"));
        }}
      />
    </main>
  );
}

test.each([
  ["at once", false],
  ["after a read", true],
] as const)(
  "the control for the next rows, pressed by key for the last of them, gives its focus to the row above when they arrive %s",
  async (_when, reads) => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<void>();
    const view = render(<LastRows read={reads ? answer.promise : undefined} />);
    try {
      const button = screen.getByRole("button");
      act(() => button.focus());
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      if (reads) expect(button).toHaveFocus();
      await act(async () => answer.resolve());
      await afterFrameAndTasks();
      expect(button.isConnected).toBe(false);
      expect(screen.getByRole("link", { name: "Two" })).toHaveFocus();
    } finally {
      disarm();
      view.unmount();
    }
  }
);
