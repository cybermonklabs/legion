import { expect, test } from "bun:test";
import { CONTROL_TARGET } from "@legion/design/ui";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { afterFrameAndTasks } from "../__tests__/frames";
import { lastRowOf, useFirstNewRow } from "../features/issue-page/first-new-row";
import { ListMoreControl } from "./ShowMore";
import { SHOW_MORE_WORDS } from "./show-more-words";

const PAGES = [["One", "Two"], ["Three", "Four"], ["Five"]] as const;

function Pages(): ReactNode {
  const [shown, setShown] = useState(1);
  const rows = PAGES.slice(0, shown).flat();
  const left = PAGES.slice(shown).flat().length;
  const { control, list } = useFirstNewRow<HTMLUListElement>({
    onShow: () => setShown((before) => before + 1),
    rows,
    stays: lastRowOf,
    stopOf: (row) => row,
  });
  return (
    <ul ref={list}>
      {rows.map((row) => (
        <li data-testid={row} key={row} tabIndex={-1}>
          {row}
        </li>
      ))}
      {left === 0 ? null : (
        <li>
          <ListMoreControl
            marks={{ "data-list-more": "" }}
            more={{ held: control.busy, left, onMore: control.onShow, words: SHOW_MORE_WORDS }}
            ref={control.ref}
          />
        </li>
      )}
    </ul>
  );
}

async function pressMore(): Promise<HTMLElement> {
  const more = screen.getByRole("button", { name: /^Show more/ });
  act(() => more.focus());
  await userEvent.setup().keyboard("{Enter}");
  await afterFrameAndTasks();
  return more;
}

test("the shared Show more carries the marks it is given and names the rows left", () => {
  render(<Pages />);
  const more = screen.getByRole("button", { name: /^Show more/ });
  expect(more.textContent).toBe("Show more (3 left)");
  expect(more.hasAttribute("data-list-more")).toBe(true);
  expect(more.dataset.designInline).toBe("show-more");
});

test("by touch the shared Show more takes a press over the design's square, in a line as high as that square where the design sets no floor", () => {
  render(<Pages />);
  const more = screen.getByRole("button", { name: /^Show more/ });
  for (const part of CONTROL_TARGET.split(" ")) expect(more.classList.contains(part)).toBe(true);
  for (const part of [
    "xl:any-pointer-coarse:flex",
    "xl:any-pointer-coarse:min-h-11",
    "xl:any-pointer-coarse:items-center",
  ]) {
    expect(more.parentElement?.classList.contains(part)).toBe(true);
  }
});

test("the shared Show more keeps the focus while rows are left and hands it to the first of the last rows", async () => {
  render(<Pages />);
  const more = await pressMore();
  expect(more).toHaveFocus();
  await pressMore();
  expect(more.isConnected).toBe(false);
  expect(screen.getByTestId("Five")).toHaveFocus();
});
