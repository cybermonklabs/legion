import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { linkOrRow, useFirstNewRow } from "./first-new-row";
import { ShowNext } from "./threads/ShowNext";

function Pages({
  links = true,
  pages,
  read,
}: {
  readonly links?: boolean;
  readonly pages: readonly (readonly string[])[];
  readonly read?: Promise<void>;
}): ReactNode {
  const [shown, setShown] = useState(1);
  const [reading, setReading] = useState(false);
  const rows = pages.slice(0, shown).flat();
  const { list, moreLeft } = useFirstNewRow<HTMLOListElement>(rows.length, linkOrRow);
  const next = () => {
    setReading(false);
    setShown((before) => before + 1);
  };
  return (
    <>
      <ol ref={list}>
        {rows.map((row) => (
          <li data-testid={row} key={row}>
            {links ? <a href={`#${row}`}>{row}</a> : row}
          </li>
        ))}
      </ol>
      <ShowNext
        busy={reading}
        left={pages.slice(shown).flat().length}
        onShow={() => {
          if (read === undefined) return next();
          setReading(true);
          void read.then(next);
        }}
        ref={moreLeft}
      />
    </>
  );
}

const PAGES = [["One", "Two"], ["Three", "Four"], ["Five"]] as const;

async function pressMore(): Promise<HTMLElement> {
  const more = screen.getByRole("button");
  act(() => more.focus());
  await userEvent.setup().keyboard("{Enter}");
  await afterFrameAndTasks();
  return more;
}

test("the button for more rows keeps the focus while rows are left, and gives it to the first of the last rows", async () => {
  render(<Pages pages={PAGES} />);
  const more = await pressMore();
  expect(more).toHaveFocus();
  await pressMore();
  expect(more.isConnected).toBe(false);
  expect(screen.getByRole("link", { name: "Five" })).toHaveFocus();
});

test("the button keeps the focus while the last rows are read, and gives it to the first of them when they arrive", async () => {
  const answer = Promise.withResolvers<void>();
  render(<Pages pages={PAGES.slice(0, 2)} read={answer.promise} />);
  const more = await pressMore();
  expect(more).toHaveFocus();
  await act(async () => answer.resolve());
  await afterFrameAndTasks();
  expect(more.isConnected).toBe(false);
  expect(screen.getByRole("link", { name: "Three" })).toHaveFocus();
});

test("a first new row that holds no link takes the focus itself", async () => {
  render(<Pages links={false} pages={PAGES.slice(0, 2)} />);
  await pressMore();
  expect(screen.getByTestId("Three")).toHaveFocus();
});

test("when the rows left go away and none comes, the last row has the focus", async () => {
  const { rerender } = render(<Pages pages={PAGES} />);
  act(() => screen.getByRole("button").focus());
  rerender(<Pages pages={PAGES.slice(0, 1)} />);
  await afterFrameAndTasks();
  expect(screen.getByRole("link", { name: "Two" })).toHaveFocus();
});

test("a reader who left the button keeps the focus where it is when the last rows arrive", async () => {
  const answer = Promise.withResolvers<void>();
  render(<Pages pages={PAGES.slice(0, 2)} read={answer.promise} />);
  const more = await pressMore();
  act(() => screen.getByRole("link", { name: "One" }).focus());
  await act(async () => answer.resolve());
  await afterFrameAndTasks();
  expect(more.isConnected).toBe(false);
  expect(screen.getByRole("link", { name: "One" })).toHaveFocus();
});
