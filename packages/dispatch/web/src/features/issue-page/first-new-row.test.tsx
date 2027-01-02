import { expect, spyOn, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { expectSameElements } from "../../__tests__/same-elements";
import { stubWindowScroll } from "../../__tests__/window-scroll";
import { focusOnMount } from "../../components/focus-place";
import { controlOrRow, useFirstNewRow } from "./first-new-row";
import { FOOT_HEIGHT_PROPERTY, IDENTITY_HEIGHT_PROPERTY } from "./identity-block";
import { DASHBOARD_WORDS } from "./page-words";
import { ShowNext } from "./ShowNext";

function Pages({
  held = false,
  links = true,
  pages,
  read,
  takesFocus,
}: {
  readonly held?: boolean;
  readonly links?: boolean;
  readonly pages: readonly (readonly string[])[];
  readonly read?: Promise<void>;
  readonly takesFocus?: string;
}): ReactNode {
  const [shown, setShown] = useState(1);
  const [reading, setReading] = useState(false);
  const rows = pages.slice(0, shown).flat();
  const stays = useRef<HTMLButtonElement>(null);
  const next = () => {
    setReading(false);
    setShown((before) => before + 1);
  };
  const { control, list } = useFirstNewRow<HTMLOListElement>({
    busy: reading,
    onShow: () => {
      if (read === undefined) return next();
      setReading(true);
      if (held) setShown((before) => before + 1);
      void read.then(next);
    },
    rows,
    stays: () => stays.current,
    stopOf: controlOrRow,
  });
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
        {...control}
        label={DASHBOARD_WORDS.next_twenty}
        left={pages.slice(shown).flat().length}
        variant="secondary"
      />
      <button ref={stays} type="button">
        Stays
      </button>
    </>
  );
}

const PAGES = [["One", "Two"], ["Three", "Four"], ["Five"]] as const;
const BELOW_WINDOW = new DOMRect(0, 5000, 100, 28);
const IN_ROOM = new DOMRect(0, 300, 100, 28);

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

test("rows already held that a press draws while the last page is read count as new, so the focus goes to the first of them", async () => {
  const answer = Promise.withResolvers<void>();
  const page = (from: number, to: number) =>
    Array.from({ length: to - from + 1 }, (_, index) => `Row ${from + index}`);
  render(<Pages held pages={[page(1, 20), page(21, 35), page(36, 40)]} read={answer.promise} />);
  const more = await pressMore();
  expect(screen.getByTestId("Row 35")).toBeTruthy();
  expect(more).toHaveFocus();
  await act(async () => answer.resolve());
  await afterFrameAndTasks();
  expect(more.isConnected).toBe(false);
  expect(screen.getByRole("link", { name: "Row 21" })).toHaveFocus();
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
  ["turned the wheel and moved the page", "wheel", [300], "stays"],
  ["turned the wheel, moved the page and came back", "wheel", [300, 0], "stays"],
  ["turned the wheel and moved nothing", "wheel", [], "moves"],
  ["pressed a key that moved nothing, and then the page moved by itself", "key", [300], "stays"],
  ["did nothing while the page moved by itself", undefined, [300], "moves"],
] as const)(
  "the first of the last rows has the focus when a reader %s while they were read",
  async (_, reader, tops, page) => {
    const answer = Promise.withResolvers<void>();
    const scroll = stubWindowScroll();
    const scrollBy = spyOn(window, "scrollBy");
    const rows = spyOn(HTMLLIElement.prototype, "getBoundingClientRect");
    rows.mockReturnValue(BELOW_WINDOW);
    try {
      render(<Pages pages={PAGES.slice(0, 2)} read={answer.promise} />);
      const more = await pressMore();
      if (reader === "wheel") scroll.turnWheel();
      if (reader === "key") {
        document.body.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Shift" }));
      }
      for (const top of tops) scroll.moveTo(top);
      await act(async () => answer.resolve());
      await afterFrameAndTasks();
      expect(more.isConnected).toBe(false);
      expect(screen.getByRole("link", { name: "Three" })).toHaveFocus();
      expect(scrollBy).toHaveBeenCalledTimes(page === "moves" ? 1 : 0);
    } finally {
      rows.mockRestore();
      scrollBy.mockRestore();
      scroll.restore();
    }
  }
);

test.each([
  ["moves to that control when the reader came back to the button", "back", 1],
  ["stays where it is when the reader stays away from the button", "away", 0],
] as const)(
  "a scroll while a page was read ends with that page: when the rows left go away later, the control that stays has the focus, and the page %s",
  async (_, reader, moves) => {
    const answer = Promise.withResolvers<void>();
    const sight = installIntersectionObserver();
    const scroll = stubWindowScroll();
    const scrollBy = spyOn(window, "scrollBy");
    try {
      const { rerender } = render(<Pages pages={PAGES} read={answer.promise} />);
      const stays = screen.getByRole("button", { name: "Stays" });
      spyOn(stays, "getBoundingClientRect").mockReturnValue(BELOW_WINDOW);
      const more = await pressMore();
      const place = spyOn(more, "getBoundingClientRect").mockReturnValue(BELOW_WINDOW);
      scroll.turnWheel();
      scroll.moveTo(300);
      sight.hide(more);
      await act(async () => answer.resolve());
      await afterFrameAndTasks();
      expect(screen.getByRole("link", { name: "Four" })).toBeTruthy();
      expect(more).toHaveFocus();
      if (reader === "back") {
        place.mockReturnValue(IN_ROOM);
        sight.show(more);
      }
      rerender(<Pages pages={PAGES.slice(0, 2)} read={answer.promise} />);
      await afterFrameAndTasks();
      expect(more.isConnected).toBe(false);
      expect(stays).toHaveFocus();
      expect(scrollBy).toHaveBeenCalledTimes(moves);
    } finally {
      scrollBy.mockRestore();
      scroll.restore();
      sight.restore();
    }
  }
);

test("a press of the button that new rows pushed out of the window moves the page to the first of the last rows", async () => {
  const sight = installIntersectionObserver();
  const scrollBy = spyOn(window, "scrollBy");
  const rows = spyOn(HTMLLIElement.prototype, "getBoundingClientRect");
  rows.mockReturnValue(BELOW_WINDOW);
  try {
    render(<Pages pages={PAGES} />);
    sight.hide(await pressMore());
    expect(scrollBy).not.toHaveBeenCalled();
    await pressMore();
    expect(screen.getByRole("link", { name: "Five" })).toHaveFocus();
    expect(scrollBy).toHaveBeenCalledTimes(1);
  } finally {
    rows.mockRestore();
    scrollBy.mockRestore();
    sight.restore();
  }
});

const TITLE = 60;
const FOOT = 100;

test.each([
  [
    "moves to that control when a part of the button shows under the title",
    TITLE - 27,
    "silent",
    1,
  ],
  ["stays when the button went behind the title", TITLE - 28, "silent", 0],
  ["stays when the button came back only behind the title", TITLE - 28, "answers", 0],
  [
    "moves to that control when a part of the button shows over the box at the foot",
    window.innerHeight - FOOT - 1,
    "silent",
    1,
  ],
  ["stays when the button went behind the box at the foot", window.innerHeight - FOOT, "silent", 0],
] as const)(
  "when the rows left go away after a scroll, the control that stays has the focus, and the page %s",
  async (_, top, observer, moves) => {
    const sight = installIntersectionObserver();
    const scroll = stubWindowScroll();
    const scrollBy = spyOn(window, "scrollBy");
    const published = document.documentElement.style;
    published.setProperty(IDENTITY_HEIGHT_PROPERTY, `${TITLE}px`);
    published.setProperty(FOOT_HEIGHT_PROPERTY, `${FOOT}px`);
    try {
      const { rerender } = render(<Pages pages={PAGES} />);
      const stays = screen.getByRole("button", { name: "Stays" });
      spyOn(stays, "getBoundingClientRect").mockReturnValue(BELOW_WINDOW);
      const more = moreButton();
      const place = spyOn(more, "getBoundingClientRect").mockReturnValue(IN_ROOM);
      act(() => more.focus());
      sight.show(more);
      place.mockReturnValue(new DOMRect(0, top, 100, 28));
      scroll.moveTo(300);
      if (observer === "answers") sight.show(more);
      rerender(<Pages pages={PAGES.slice(0, 1)} />);
      await afterFrameAndTasks();
      expect(more.isConnected).toBe(false);
      expect(stays).toHaveFocus();
      expect(scrollBy).toHaveBeenCalledTimes(moves);
    } finally {
      published.removeProperty(IDENTITY_HEIGHT_PROPERTY);
      published.removeProperty(FOOT_HEIGHT_PROPERTY);
      scrollBy.mockRestore();
      scroll.restore();
      sight.restore();
    }
  }
);

test("the button for more rows is watched from the time it has the focus until it goes away", async () => {
  const sight = installIntersectionObserver();
  try {
    const { rerender } = render(<Pages pages={PAGES} />);
    const more = moreButton();
    expect(sight.observed().length).toBe(0);
    act(() => more.focus());
    expectSameElements(sight.observed(), [more]);
    rerender(<Pages pages={PAGES.slice(0, 1)} />);
    expect(more.isConnected).toBe(false);
    expect(sight.observed().length).toBe(0);
  } finally {
    sight.restore();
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
