import { expect, spyOn, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusOnMount } from "../../components/focus-place";
import { controlOrRow, useFirstNewRow } from "./first-new-row";
import { DASHBOARD_WORDS } from "./page-words";
import { ShowNext } from "./ShowNext";

function Pages({
  links = true,
  pages,
  read,
  takesFocus,
}: {
  readonly links?: boolean;
  readonly pages: readonly (readonly string[])[];
  readonly read?: Promise<void>;
  readonly takesFocus?: string;
}): ReactNode {
  const [shown, setShown] = useState(1);
  const [reading, setReading] = useState(false);
  const rows = pages.slice(0, shown).flat();
  const stays = useRef<HTMLButtonElement>(null);
  const { list, moreLeft, pressed } = useFirstNewRow<HTMLOListElement>(
    rows,
    controlOrRow,
    () => stays.current,
    reading
  );
  const next = () => {
    setReading(false);
    setShown((before) => before + 1);
  };
  return (
    <>
      <ol ref={list}>
        {rows.map((row) => (
          <li data-testid={row} key={row}>
            {row === takesFocus ? (
              <input aria-label={row} ref={focusOnMount} />
            ) : links ? (
              <a href={`#${row}`}>{row}</a>
            ) : (
              row
            )}
          </li>
        ))}
      </ol>
      <ShowNext
        busy={reading}
        label={DASHBOARD_WORDS.next_twenty}
        left={pages.slice(shown).flat().length}
        onShow={() => {
          pressed();
          if (read === undefined) return next();
          setReading(true);
          void read.then(next);
        }}
        ref={moreLeft}
        variant="secondary"
      />
      <button ref={stays} type="button">
        Stays
      </button>
    </>
  );
}

const PAGES = [["One", "Two"], ["Three", "Four"], ["Five"]] as const;

const moreButton = () => screen.getByRole("button", { name: /left$/ });

async function pressMore(): Promise<HTMLElement> {
  const more = moreButton();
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

test("when the rows left go away and none comes, the control that stays has the focus, not an old row", async () => {
  const { rerender } = render(<Pages pages={PAGES} />);
  act(() => moreButton().focus());
  rerender(<Pages pages={PAGES.slice(0, 1)} />);
  await afterFrameAndTasks();
  expect(screen.getByRole("button", { name: "Stays" })).toHaveFocus();
});

test("the control that stays comes into the window when it stands above it", async () => {
  const scrollBy = spyOn(window, "scrollBy");
  try {
    const { rerender } = render(<Pages pages={PAGES} />);
    const stays = screen.getByRole("button", { name: "Stays" });
    spyOn(stays, "getBoundingClientRect").mockReturnValue(new DOMRect(0, -200, 100, 28));
    act(() => moreButton().focus());
    rerender(<Pages pages={PAGES.slice(0, 1)} />);
    await afterFrameAndTasks();
    expect(stays).toHaveFocus();
    expect(scrollBy).toHaveBeenCalledTimes(1);
  } finally {
    scrollBy.mockRestore();
  }
});

test.each([
  ["an old row left as they came", ["Two", "Three", "Four"]],
  ["they were put before the old rows", ["Three", "Four", "One", "Two"]],
])("the first of the last rows has the focus when %s", async (_, changed) => {
  const { rerender } = render(<Pages pages={PAGES} />);
  act(() => moreButton().focus());
  rerender(<Pages pages={[changed]} />);
  await afterFrameAndTasks();
  expect(screen.getByRole("link", { name: "Three" })).toHaveFocus();
});

test.each([
  ["", false],
  [", and the busy button was pressed again", true],
])(
  "the first row never drawn has the focus when a new row came first and pushed an old one out while the last rows were read%s",
  async (_, again) => {
    const answer = Promise.withResolvers<void>();
    const drawn = (pages: readonly (readonly string[])[]) => (
      <Pages pages={pages} read={answer.promise} />
    );
    const { rerender } = render(drawn([["One", "Two"], ["Three"]]));
    await pressMore();
    rerender(
      drawn([
        ["New", "One"],
        ["Two", "Three"],
      ])
    );
    expect(screen.queryByTestId("Two")).toBeNull();
    if (again) await pressMore();
    await act(async () => answer.resolve());
    await afterFrameAndTasks();
    expect(screen.getByRole("link", { name: "Three" })).toHaveFocus();
  }
);

test("a control that takes the focus as the last rows come keeps it", async () => {
  render(<Pages pages={PAGES.slice(0, 2)} takesFocus="Four" />);
  await pressMore();
  expect(screen.getByRole("textbox", { name: "Four" })).toHaveFocus();
});

test.each([
  ["turned the wheel and moved the page", true, [300], "body"],
  ["turned the wheel, moved the page and came back", true, [300, 0], "body"],
  ["turned the wheel and moved nothing", true, [], "Three"],
  ["did nothing while the page moved by itself", false, [300], "Three"],
] as const)("a reader who %s while the last rows were read", async (_, wheel, tops, lands) => {
  const answer = Promise.withResolvers<void>();
  const scrolled = Object.getOwnPropertyDescriptor(window, "scrollY");
  const scrollBy = spyOn(window, "scrollBy");
  try {
    render(<Pages pages={PAGES.slice(0, 2)} read={answer.promise} />);
    const more = await pressMore();
    if (wheel) window.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 300 }));
    for (const top of tops) {
      Object.defineProperty(window, "scrollY", { configurable: true, value: top });
      window.dispatchEvent(new Event("scroll"));
    }
    await act(async () => answer.resolve());
    await afterFrameAndTasks();
    expect(more.isConnected).toBe(false);
    if (lands === "body") {
      expect(document.activeElement).toBe(document.body);
      expect(scrollBy).not.toHaveBeenCalled();
    } else expect(screen.getByRole("link", { name: lands })).toHaveFocus();
  } finally {
    scrollBy.mockRestore();
    if (scrolled === undefined) Reflect.deleteProperty(window, "scrollY");
    else Object.defineProperty(window, "scrollY", scrolled);
  }
});

test("a scroll while a page was read does not count once the page is drawn and the button stays: when the rows left go away later, the control that stays has the focus", async () => {
  const answer = Promise.withResolvers<void>();
  const scrolled = Object.getOwnPropertyDescriptor(window, "scrollY");
  try {
    const { rerender } = render(<Pages pages={PAGES} read={answer.promise} />);
    const more = await pressMore();
    window.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 300 }));
    Object.defineProperty(window, "scrollY", { configurable: true, value: 300 });
    window.dispatchEvent(new Event("scroll"));
    await act(async () => answer.resolve());
    await afterFrameAndTasks();
    expect(screen.getByRole("link", { name: "Four" })).toBeTruthy();
    act(() => screen.getByRole("link", { name: "Four" }).focus());
    await userEvent.setup().tab();
    expect(more).toHaveFocus();
    rerender(<Pages pages={PAGES.slice(0, 2)} read={answer.promise} />);
    await afterFrameAndTasks();
    expect(more.isConnected).toBe(false);
    expect(screen.getByRole("button", { name: "Stays" })).toHaveFocus();
  } finally {
    if (scrolled === undefined) Reflect.deleteProperty(window, "scrollY");
    else Object.defineProperty(window, "scrollY", scrolled);
  }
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
