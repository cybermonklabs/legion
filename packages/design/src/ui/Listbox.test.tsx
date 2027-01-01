import { expect, spyOn, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { type KeyboardEvent, useState } from "react";
import {
  Button,
  Listbox,
  ListboxFoot,
  ListboxGroup,
  ListboxHead,
  ListboxNote,
  ListboxOption,
  ListboxRow,
  ListboxSearch,
} from "./index";

const ROWS = ["api", "docs", "web"];

const checked = (option: Element | null) => option?.querySelector('svg[data-icon="check"]') != null;

function Picker({ multiple }: { multiple: boolean }) {
  const [active, setActive] = useState(0);
  const [picked, setPicked] = useState<string[]>(["docs"]);
  const toggle = (row: string) =>
    setPicked((was) =>
      was.includes(row) ? was.filter((other) => other !== row) : multiple ? [...was, row] : [row]
    );
  const keys = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.key === "ArrowDown") setActive((at) => (at + 1) % ROWS.length);
    if (event.key === "ArrowUp") setActive((at) => (at - 1 + ROWS.length) % ROWS.length);
    if (event.key === "Enter") toggle(ROWS[active] ?? "");
  };
  return (
    <>
      <ListboxSearch
        aria-activedescendant={`row-${active}`}
        aria-controls="rows"
        aria-label="Search labels"
        onKeyDown={keys}
      />
      <Listbox aria-label="Labels options" id="rows" multiple={multiple}>
        {ROWS.map((row, at) => (
          <ListboxOption
            active={at === active}
            {...(row === "api" ? { detail: "3" } : {})}
            id={`row-${at}`}
            key={row}
            mark={multiple ? "box" : "check"}
            onClick={() => toggle(row)}
            selected={picked.includes(row)}
          >
            {row}
          </ListboxOption>
        ))}
        <ListboxOption active={false} mark="plus" selected={false}>
          Create "dev"
        </ListboxOption>
      </Listbox>
    </>
  );
}

test("the listbox, its search box and its options carry their roles and the list's state", () => {
  const view = render(<Picker multiple />);
  try {
    const list = screen.getByRole("listbox", { name: "Labels options" });
    expect(list.getAttribute("aria-multiselectable")).toBe("true");
    const search = screen.getByRole("combobox", { name: "Search labels" });
    expect(search.getAttribute("type")).toBe("search");
    expect(search.getAttribute("aria-autocomplete")).toBe("list");
    expect(search.getAttribute("aria-expanded")).toBe("true");
    expect(search.getAttribute("aria-controls")).toBe(list.id);
    const options = screen.getAllByRole("option");
    expect(options.map((option) => option.tagName)).toEqual([
      "BUTTON",
      "BUTTON",
      "BUTTON",
      "BUTTON",
    ]);
    expect(options.map((option) => option.getAttribute("type"))).toEqual([
      "button",
      "button",
      "button",
      "button",
    ]);
    expect(options.map((option) => option.textContent)).toEqual([
      "api3",
      "docs",
      "web",
      '+Create "dev"',
    ]);
    expect(options.map(checked)).toEqual([false, true, false, false]);
    expect(options.map((option) => option.getAttribute("aria-selected"))).toEqual([
      "false",
      "true",
      "false",
      "false",
    ]);
    expect(options.map((option) => option.hasAttribute("data-active"))).toEqual([
      true,
      false,
      false,
      false,
    ]);
  } finally {
    view.unmount();
  }
});

test("a single list is not multiselectable", () => {
  const view = render(<Picker multiple={false} />);
  try {
    expect(screen.getByRole("listbox").hasAttribute("aria-multiselectable")).toBe(false);
  } finally {
    view.unmount();
  }
});

test("the caller's keys move the active option the search box names, pick it, and nothing scrolls", () => {
  const scrolls = spyOn(Element.prototype, "scrollIntoView");
  const view = render(<Picker multiple />);
  try {
    const search = screen.getByRole("combobox", { name: "Search labels" });
    const active = () =>
      document.getElementById(search.getAttribute("aria-activedescendant") ?? "");
    expect(active()?.textContent).toBe("api3");
    fireEvent.keyDown(search, { key: "ArrowDown" });
    fireEvent.keyDown(search, { key: "ArrowDown" });
    expect(active()?.textContent).toBe("web");
    expect(active()?.hasAttribute("data-active")).toBe(true);
    fireEvent.keyDown(search, { key: "Enter" });
    expect(active()?.getAttribute("aria-selected")).toBe("true");
    expect(active()?.textContent).toBe("web");
    expect(checked(active())).toBe(true);
    fireEvent.keyDown(search, { key: "ArrowUp" });
    expect(active()?.textContent).toBe("docs");
    expect(checked(active())).toBe(true);
    const docs = screen.getByRole("option", { name: "docs" });
    expect(docs.getAttribute("aria-selected")).toBe("true");
    fireEvent.click(docs);
    expect(docs.getAttribute("aria-selected")).toBe("false");
    expect(scrolls).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    scrolls.mockRestore();
  }
});

test("a held option says so and its mark and words stay", () => {
  const view = render(
    <Listbox aria-label="Owners options">
      <ListboxOption active={false} aria-disabled="true" mark="check" selected>
        Nobody
      </ListboxOption>
    </Listbox>
  );
  try {
    const held = screen.getByRole("option");
    expect(held.getAttribute("aria-disabled")).toBe("true");
    expect(held.textContent).toBe("Nobody");
    expect(checked(held)).toBe(true);
  } finally {
    view.unmount();
  }
});

test("an option's shortcut stands at its end, is announced as its key and stays out of its name", () => {
  const view = render(
    <Listbox aria-label="Priority options">
      <ListboxOption active={false} mark="check" selected={false}>
        Unset
      </ListboxOption>
      <ListboxOption active={false} mark="check" selected={false} shortcut="0">
        P0
      </ListboxOption>
      <ListboxOption active={false} detail="3" mark="check" selected={false} shortcut="1">
        P1
      </ListboxOption>
      <ListboxOption active={false} aria-keyshortcuts="Alt+2" mark="check" selected={false}>
        P2
      </ListboxOption>
    </Listbox>
  );
  try {
    const keyed = screen.getByRole("option", { name: "P0" });
    expect(keyed.getAttribute("aria-keyshortcuts")).toBe("0");
    expect(keyed.lastElementChild?.textContent).toBe("0");
    expect(screen.getByRole("option", { name: "Unset" }).hasAttribute("aria-keyshortcuts")).toBe(
      false
    );
    expect(screen.getByRole("option", { name: "P1 3" }).lastElementChild?.textContent).toBe("31");
    expect(screen.getByRole("option", { name: "P2" }).getAttribute("aria-keyshortcuts")).toBe(
      "Alt+2"
    );
  } finally {
    view.unmount();
  }
});

test("a row that holds a button of its own is an option, and says which one is active", () => {
  render(
    <Listbox aria-label="References">
      <ListboxRow active>
        CORE-1 <Button variant="ghost">Blocks</Button>
      </ListboxRow>
      <ListboxRow active={false} aria-disabled>
        CORE-2
      </ListboxRow>
    </Listbox>
  );
  const [first, second] = screen.getAllByRole("option");
  expect(first?.getAttribute("aria-selected")).toBe("true");
  expect(first?.hasAttribute("data-active")).toBe(true);
  expect(first?.contains(screen.getByRole("button", { name: "Blocks" }))).toBe(true);
  expect(second?.getAttribute("aria-selected")).toBe("false");
  expect(second?.hasAttribute("data-active")).toBe(false);
  expect(second?.getAttribute("aria-disabled")).toBe("true");
});

test("a grouped list names its groups, and a heading between them is no row", () => {
  const view = render(
    <Listbox aria-label="Search results" grouped>
      <div aria-hidden="true" id="actions">
        Actions
      </div>
      <ListboxGroup aria-labelledby="actions">
        <ListboxRow active>Open issue</ListboxRow>
      </ListboxGroup>
      <ListboxGroup aria-label="Projects">
        <ListboxRow active={false}>Core</ListboxRow>
      </ListboxGroup>
    </Listbox>
  );
  try {
    const groups = screen.getAllByRole("group");
    expect(groups).toHaveLength(2);
    expect(screen.getByRole("group", { name: "Actions" })).toBe(groups[0] as HTMLElement);
    expect(screen.getByRole("group", { name: "Projects" }).textContent).toBe("Core");
    expect(screen.getAllByRole("option").map((row) => row.textContent)).toEqual([
      "Open issue",
      "Core",
    ]);
  } finally {
    view.unmount();
  }
});

test("a multi-pick's mark is a box filled when it is ticked; a single pick's is a check", () => {
  const view = render(
    <Listbox aria-label="Labels options">
      <ListboxOption active={false} mark="box" selected>
        ticked
      </ListboxOption>
      <ListboxOption active={false} mark="box" selected={false}>
        unticked
      </ListboxOption>
      <ListboxOption active={false} mark="check" selected>
        chosen
      </ListboxOption>
      <ListboxOption active={false} mark="check" selected={false}>
        other
      </ListboxOption>
    </Listbox>
  );
  try {
    const mark = (name: string) => screen.getByRole("option", { name }).firstElementChild;
    const drawn = (name: string) => ({
      box: mark(name)?.classList.contains("border") === true,
      filled: mark(name)?.classList.contains("bg-primary") === true,
      check: checked(mark(name) ?? null),
      words: mark(name)?.textContent,
    });
    expect(drawn("ticked")).toEqual({ box: true, check: true, filled: true, words: "" });
    expect(drawn("unticked")).toEqual({ box: true, check: false, filled: false, words: "" });
    expect(drawn("chosen")).toEqual({ box: false, check: true, filled: false, words: "" });
    expect(drawn("other")).toEqual({ box: false, check: false, filled: false, words: "" });
  } finally {
    view.unmount();
  }
});

test("the option the keys are on has a ring that a hovered one has not", () => {
  const view = render(<Picker multiple={false} />);
  try {
    const classes = [...screen.getByRole("option", { name: "web" }).classList];
    const look = (state: string) =>
      classes.filter((name) => name.startsWith(state)).map((name) => name.slice(state.length));
    expect(look("hover:")).toEqual(["bg-surface-hover"]);
    expect(look("data-[active]:")).toContain("ring-1");
  } finally {
    view.unmount();
  }
});

test("a picker's head names no second box, its notes are no rows and its foot is a button", () => {
  const pressed: string[] = [];
  const view = render(
    <>
      <ListboxHead htmlFor="search">
        <ListboxSearch aria-controls="rows" aria-label="Search labels" id="search" />
      </ListboxHead>
      <Listbox aria-label="Labels options" id="rows">
        <ListboxNote>No labels</ListboxNote>
      </Listbox>
      <ListboxNote failed id="why">
        Labels did not load
      </ListboxNote>
      <ListboxFoot onClick={() => pressed.push("clear")}>Clear labels</ListboxFoot>
    </>
  );
  try {
    expect(screen.getAllByRole("combobox", { name: "Search labels" })).toHaveLength(1);
    expect(screen.queryAllByRole("option").map(({ textContent }) => textContent)).toEqual([]);
    expect(screen.getByRole("listbox").textContent).toBe("No labels");
    expect(screen.getAllByRole("alert").map(({ id, textContent }) => [id, textContent])).toEqual([
      ["why", "Labels did not load"],
    ]);
    fireEvent.click(screen.getByRole("button", { name: "Clear labels" }));
    expect(pressed).toEqual(["clear"]);
  } finally {
    view.unmount();
  }
});
