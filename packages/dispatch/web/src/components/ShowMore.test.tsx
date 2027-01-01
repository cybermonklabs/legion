import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { afterFrameAndTasks } from "../__tests__/frames";
import { LIST_MORE_WORDS } from "../features/issue-page/details-leaves";
import { lastRowOf, useFirstNewRow } from "../features/issue-page/first-new-row";
import { ListMoreControl } from "./ShowMore";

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
            more={{ held: control.busy, left, onMore: control.onShow, words: LIST_MORE_WORDS }}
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

test("the shared Show more keeps the focus while rows are left and hands it to the first of the last rows", async () => {
  render(<Pages />);
  const more = await pressMore();
  expect(more).toHaveFocus();
  await pressMore();
  expect(more.isConnected).toBe(false);
  expect(screen.getByTestId("Five")).toHaveFocus();
});
