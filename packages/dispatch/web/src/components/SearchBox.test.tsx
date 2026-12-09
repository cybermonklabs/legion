import { expect, test } from "bun:test";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type KeyboardEvent, type Ref, useRef, useState } from "react";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import { pageField } from "../theme/classes";
import { inputClasses } from "../theme/shell-classes";
import { SearchBox } from "./SearchBox";

function Host({
  changes,
  onKeyDown,
  ref,
}: {
  changes?: string[];
  onKeyDown?: (event: KeyboardEvent<HTMLInputElement>) => void;
  ref?: Ref<HTMLInputElement>;
}) {
  const [value, setValue] = useState("");
  return (
    <SearchBox
      label="Search issues"
      onChange={(next) => {
        changes?.push(next);
        setValue(next);
      }}
      onKeyDown={onKeyDown}
      placeholder="Key, title or label"
      ref={ref}
      value={value}
    />
  );
}

test("typing reaches onChange as the box's text, under the label's own accessible name", async () => {
  const user = userEvent.setup();
  const changes: string[] = [];
  const view = render(<Host changes={changes} />);
  try {
    const box = screen.getByRole("searchbox", { name: "Search issues" });
    expect(box).toHaveAttribute("data-control", "search-box");
    await user.type(box, "api");
    expect(changes).toEqual(["a", "ap", "api"]);
    expect(box).toHaveValue("api");
  } finally {
    view.unmount();
  }
});

test("the empty box tells and enforces the server's character cap", () => {
  const view = render(<Host />);
  try {
    const box = screen.getByRole("searchbox", { name: "Search issues" });
    expect(box).toHaveAttribute("maxlength", String(SEARCH_QUERY_MAX));
    expect(box).toHaveAttribute("title", `At most ${SEARCH_QUERY_MAX} characters`);
  } finally {
    view.unmount();
  }
});

test("a host's maxLength replaces that default", () => {
  const view = render(
    <SearchBox label="Search labels" maxLength={8} onChange={() => undefined} value="" />
  );
  try {
    const box = screen.getByRole("searchbox", { name: "Search labels" });
    expect(box).toHaveAttribute("maxlength", "8");
    expect(box).toHaveAttribute("title", "At most 8 characters");
  } finally {
    view.unmount();
  }
});

// An ellipsis can cut a long query short in the box, so the title holds the whole query, and the
// cap under it.
test("a box that holds words still tells its cap in its title, under the whole query", () => {
  const capped = render(
    <SearchBox label="Search labels" maxLength={8} onChange={() => undefined} value="drift" />
  );
  try {
    expect(screen.getByRole("searchbox", { name: "Search labels" })).toHaveAttribute(
      "title",
      "drift\nAt most 8 characters"
    );
  } finally {
    capped.unmount();
  }
  const uncapped = render(
    <SearchBox label="Search" maxLength={null} onChange={() => undefined} value="drift" />
  );
  try {
    expect(screen.getByRole("searchbox", { name: "Search" })).toHaveAttribute("title", "drift");
  } finally {
    uncapped.unmount();
  }
});

// The command bar leaves its query uncapped. It reports an overlong query below the list
// instead of cutting the text the reader typed.
test("a null maxLength caps the box at nothing", () => {
  const view = render(
    <SearchBox label="Search" maxLength={null} onChange={() => undefined} value="" />
  );
  try {
    const box = screen.getByRole("searchbox", { name: "Search" });
    expect(box).not.toHaveAttribute("maxlength");
    expect(box).not.toHaveAttribute("title");
  } finally {
    view.unmount();
  }
});

// The command bar and New thread's agent filter both drive lists. This case models the
// command bar, which names the highlighted row while focus stays in the box.
test("a box given a list is that list's combobox, and says which row is highlighted", () => {
  const view = render(
    <SearchBox
      combobox={{ activeId: "search-option-2", controls: "search-results", expanded: true }}
      label="Search"
      onChange={() => undefined}
      value=""
    />
  );
  try {
    const box = screen.getByRole("combobox", { name: "Search" });
    expect(box).toHaveAttribute("aria-controls", "search-results");
    expect(box).toHaveAttribute("aria-expanded", "true");
    expect(box).toHaveAttribute("aria-activedescendant", "search-option-2");
  } finally {
    view.unmount();
  }
});

// Unlike the command bar and New thread's agent filter, a plain search field claims no list.
test("a box with no list is a plain search box, claiming no rows", () => {
  const view = render(<Host />);
  try {
    const box = screen.getByRole("searchbox", { name: "Search issues" });
    expect(box).not.toHaveAttribute("aria-controls");
    expect(box).not.toHaveAttribute("aria-expanded");
  } finally {
    view.unmount();
  }
});

test("the ref is the input, so a page's shortcut puts the reader in the box", async () => {
  const user = userEvent.setup();
  function ShortcutHost() {
    const box = useRef<HTMLInputElement>(null);
    return (
      <>
        <Host ref={box} />
        <button onClick={() => box.current?.focus()} type="button">
          Focus search
        </button>
      </>
    );
  }
  const view = render(<ShortcutHost />);
  try {
    await user.click(screen.getByRole("button", { name: "Focus search" }));
    expect(screen.getByRole("searchbox", { name: "Search issues" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("onKeyDown sees Enter, which is how a picker takes the first hit", async () => {
  const user = userEvent.setup();
  const keys: string[] = [];
  const view = render(<Host onKeyDown={(event) => keys.push(event.key)} />);
  try {
    await user.click(screen.getByRole("searchbox", { name: "Search issues" }));
    await user.keyboard("{Enter}");
    expect(keys).toEqual(["Enter"]);
  } finally {
    view.unmount();
  }
});

// The command bar's author filter takes what was typed when the reader walks off the box, so
// a login they finished but never pressed Enter on is still the one they chose.
test("onBlur fires when the reader leaves the box", async () => {
  const user = userEvent.setup();
  let left = 0;
  const view = render(
    <>
      <SearchBox label="Author" onBlur={() => (left += 1)} onChange={() => undefined} value="" />
      <button type="button">Elsewhere</button>
    </>
  );
  try {
    await user.click(screen.getByRole("searchbox", { name: "Author" }));
    expect(left).toBe(0);
    await user.click(screen.getByRole("button", { name: "Elsewhere" }));
    expect(left).toBe(1);
  } finally {
    view.unmount();
  }
});

test("a host's test id rides along, so a check that names one keeps it", () => {
  const view = render(
    <SearchBox
      data-testid="agents-filter-search"
      label="Search agents"
      onChange={() => undefined}
      value=""
    />
  );
  try {
    expect(screen.getByTestId("agents-filter-search")).toHaveAttribute(
      "data-control",
      "search-box"
    );
  } finally {
    view.unmount();
  }
});

// Inside `NoTooltips`, the new issue page's surface, the box is the page's field, as every box of
// that page is: every colour the page draws is a page colour (part N's R13). Outside it the box
// keeps `main`'s field.
test("inside NoTooltips the box draws the page's field", () => {
  const page = pageField.split(" ");
  const mains = inputClasses(true).split(" ");
  const drawn = () => [...screen.getByRole("searchbox", { name: "Search" }).classList];
  const box = <SearchBox label="Search" onChange={() => undefined} value="" />;
  const inside = render(<NoTooltips>{box}</NoTooltips>);
  try {
    expect(drawn()).toEqual(expect.arrayContaining(page));
    expect(drawn().filter((token) => mains.includes(token))).toEqual([]);
  } finally {
    inside.unmount();
  }
  const outside = render(box);
  try {
    expect(drawn()).toEqual(expect.arrayContaining(mains));
    expect(drawn().filter((token) => page.includes(token))).toEqual([]);
  } finally {
    outside.unmount();
  }
});

test("a search box given a hint draws it inside its box and keeps data-control on the input", () => {
  const view = render(
    <SearchBox
      className="w-full"
      hint="f"
      label="Search asks"
      onChange={() => undefined}
      placeholder="Issue, title, question or author"
      value=""
    />
  );
  try {
    const box = screen.getByRole("searchbox", { name: "Search asks" });
    expect(box).toHaveAttribute("data-control", "search-box");
    // The key is told to a screen reader as the box's own shortcut, and drawn beside the text.
    expect(box).toHaveAttribute("aria-keyshortcuts", "f");
    const wrapper = box.parentElement;
    if (wrapper === null) throw new Error("the box with a hint is drawn in no wrapper");
    const hint = wrapper.querySelector("kbd");
    expect(hint).toHaveTextContent("f");
    expect(hint?.closest('[aria-hidden="true"]')).not.toBeNull();
    // The caller's layout is the wrapper's, and the box fills it with room for the hint.
    expect(wrapper).toHaveClass("w-full");
    expect(box).toHaveClass("w-full");
    expect(box).toHaveClass("pr-8");
    expect(wrapper.querySelectorAll("[data-control]")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test.each([false, true])("only a bar search paints a separate field (inBar=%s)", (inBar) => {
  const view = render(
    <SearchBox inBar={inBar} label="Search" onChange={() => undefined} value="" />
  );
  try {
    const input = screen.getByRole("searchbox", { name: "Search" });
    expect(input.classList.contains("bar-search-input")).toBe(inBar);
    expect(input.parentElement?.classList.contains("bar-control")).toBe(inBar);
    expect(input.classList.contains("min-h-11")).toBe(!inBar);
  } finally {
    view.unmount();
  }
});
