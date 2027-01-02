import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { installResizeObserver } from "../__tests__/scroll-box";
import { FieldChoices } from "./FieldChoices";
import { PeopleReads } from "./people-read";

afterEach(cleanup);

function Projects({
  options = ["ALPHA", "BRAVO", "CHARLIE"],
  searchable = true,
}: {
  readonly options?: readonly string[];
  readonly searchable?: boolean;
}): ReactNode {
  const [client] = useState(() => new QueryClient());
  const [selected, setSelected] = useState<readonly string[]>([]);
  const [open, setOpen] = useState(true);
  return (
    <QueryClientProvider client={client}>
      <output aria-label="Picked">{selected.join()}</output>
      {open ? (
        <FieldChoices
          close={() => setOpen(false)}
          field={{
            emptyMessage: "No matching project.",
            id: "project",
            kind: "many",
            label: "Project",
            onChange: setSelected,
            options,
            searchLabel: searchable ? "Search project" : undefined,
            selected,
          }}
          listId="projects"
        />
      ) : null}
    </QueryClientProvider>
  );
}

const marked = () =>
  screen
    .queryAllByRole("option")
    .filter((option) => option.hasAttribute("data-active"))
    .map((option) => option.textContent);
const picked = () => screen.getByRole("status", { name: "Picked" }).textContent;

async function takes(user: UserEvent, keys: string, key: string): Promise<boolean> {
  let taken: boolean | undefined;
  const hear = (event: KeyboardEvent) => {
    if (event.key === key) taken = event.defaultPrevented;
  };
  window.addEventListener("keydown", hear);
  try {
    await user.keyboard(keys);
  } finally {
    window.removeEventListener("keydown", hear);
  }
  if (taken === undefined) throw new Error(`${keys} pressed no ${key}`);
  return taken;
}

test.each(["Alt", "Control", "Meta"])(
  "a key with %s neither moves the mark nor picks",
  async (modifier) => {
    const user = userEvent.setup();
    render(<Projects />);
    for (const key of ["ArrowDown", "ArrowUp", "Enter", "ArrowLeft"]) {
      const keys = `{${modifier}>}{${key}}{/${modifier}}`;
      expect(await takes(user, keys, key), key).toBe(false);
    }
    expect(marked()).toEqual(["ALPHA"]);
    expect(picked()).toBe("");
    await user.keyboard("{ArrowDown}{Enter}");
    expect(picked()).toBe("BRAVO");
  }
);

test("with no choice left, the arrows and Enter stay out of the text field and pick nothing", async () => {
  const user = userEvent.setup();
  render(<Projects />);
  await user.keyboard("zebra");
  expect(screen.queryAllByRole("option")).toEqual([]);
  for (const key of ["ArrowDown", "ArrowUp", "Enter"]) {
    expect(await takes(user, `{${key}}`, key), key).toBe(true);
  }
  expect(picked()).toBe("");
});

test("Home, End and Space belong to the text field where there is one, and to the rows where there is none", async () => {
  const user = userEvent.setup();
  const view = render(<Projects />);
  for (const key of ["End", "Home"]) expect(await takes(user, `{${key}}`, key), key).toBe(false);
  expect(await takes(user, " ", " ")).toBe(false);
  expect(marked()).toEqual(["ALPHA"]);
  view.unmount();
  render(<Projects searchable={false} />);
  await user.keyboard("{End}");
  expect(marked()).toEqual(["CHARLIE"]);
  expect(await takes(user, " ", " ")).toBe(true);
  expect(picked()).toBe("CHARLIE");
  await user.keyboard("{Home}");
  expect(marked()).toEqual(["ALPHA"]);
});

test("ArrowLeft closes the choices, except in a text field that holds words", async () => {
  const user = userEvent.setup();
  render(<Projects />);
  await user.keyboard("a{ArrowLeft}");
  expect(screen.getByRole("listbox")).toBeInTheDocument();
  await user.keyboard("{Delete}{ArrowLeft}");
  expect(screen.queryByRole("listbox")).toBeNull();
});

test("the mark stays on its row when another comes in above it", () => {
  const view = render(<Projects options={["BRAVO", "CHARLIE"]} />);
  view.rerender(<Projects />);
  expect(marked()).toEqual(["BRAVO"]);
});

test("a choice called as a part of the list is called shares no id with that part", async () => {
  const user = userEvent.setup();
  render(<Projects options={["search", "options", "error"]} />);
  const ids = [...document.querySelectorAll("[id]")].map(({ id }) => id);
  expect(new Set(ids).size).toBe(ids.length);
  for (const words of ["search", "options", "error"]) {
    const named = screen.getByRole("combobox").getAttribute("aria-activedescendant") ?? "";
    expect(document.getElementById(named)).toBe(screen.getByRole("option", { name: words }));
    await user.keyboard("{ArrowDown}");
  }
});

function Machines({ searchable }: { readonly searchable: boolean }): ReactNode {
  const [client] = useState(() => new QueryClient());
  const [selected, setSelected] = useState<readonly string[]>(["ghost-box"]);
  return (
    <QueryClientProvider client={client}>
      <FieldChoices
        close={() => undefined}
        field={{
          emptyMessage: "No matching machine.",
          id: "machine",
          kind: "many",
          label: "Machine",
          onChange: setSelected,
          options: ["alpha", "bravo", "charlie"],
          searchLabel: searchable ? "Search machines" : undefined,
          selected,
        }}
        listId="machines"
      />
    </QueryClientProvider>
  );
}

type Read = "failed" | "loading" | "read";

function Labels({ read }: { readonly read: Read }): ReactNode {
  const [client] = useState(() => new QueryClient());
  const [selected, setSelected] = useState<readonly string[]>(["archived", "Docs"]);
  return (
    <QueryClientProvider client={client}>
      <output aria-label="Picked">{selected.join()}</output>
      <FieldChoices
        close={() => undefined}
        field={{
          emptyMessage: "No labels yet.",
          error: read === "failed" ? "Could not load the labels." : null,
          id: "labels",
          kind: "many",
          label: "Labels",
          loadingMessage: read === "loading" ? "Loading labels…" : undefined,
          onChange: setSelected,
          options: read === "read" ? ["bug", "docs"] : [],
          searchLabel: "Search labels",
          selected,
        }}
        listId="labels"
      />
    </QueryClientProvider>
  );
}

const drawn = () =>
  screen.queryAllByRole("option").map((row) => ({
    name: row.textContent,
    ticked: row.getAttribute("aria-selected") === "true",
  }));

test.each([
  [
    "read",
    [
      { name: "bug", ticked: false },
      { name: "docs", ticked: true },
      { name: "archived", ticked: true },
    ],
  ],
  [
    "loading",
    [
      { name: "archived", ticked: true },
      { name: "Docs", ticked: true },
    ],
  ],
  [
    "failed",
    [
      { name: "archived", ticked: true },
      { name: "Docs", ticked: true },
    ],
  ],
] as const)(
  "with the options %s, each picked value they lack is a ticked row after them, drawn once by the field's own fold, and a press takes it off at once with the focus kept",
  async (read, rows) => {
    const user = userEvent.setup();
    render(<Labels read={read} />);
    const before = drawn();
    const archived = screen.queryByRole("option", { name: "archived" });
    if (archived !== null) await user.click(archived);
    expect({
      before,
      focus: document.activeElement === screen.getByRole("combobox", { name: "Search labels" }),
      left: drawn().map(({ name }) => name),
      picked: picked(),
    }).toEqual({
      before: [...rows],
      focus: true,
      left: rows.map(({ name }) => name).filter((name) => name !== "archived"),
      picked: "Docs",
    });
  }
);

test.each([
  ["failed", { failed: true, logins: undefined }],
  ["loading", { failed: false, logins: undefined }],
  ["read", { failed: false, logins: ["ANA@example.com", "bo@example.com"] }],
] as const)(
  "with the people list %s, Everyone stays the first row and the only picked person it lacks is drawn once after it",
  (_read, people) => {
    const client = new QueryClient();
    render(
      <QueryClientProvider client={client}>
        <PeopleReads.Provider value={() => ({ ...people, retry: () => undefined })}>
          <FieldChoices
            close={() => undefined}
            field={{
              emptyMessage: "No matching person.",
              id: "assignee",
              kind: "many",
              label: "Assignee",
              onChange: () => undefined,
              optionLabel: (value) => (value === "everyone" ? "Everyone" : value),
              options: [],
              people: (logins) => ["everyone", ...logins],
              searchLabel: "Search people",
              selected: ["ana@example.com"],
            }}
            listId="assignee"
          />
        </PeopleReads.Provider>
      </QueryClientProvider>
    );
    const listed = people.logins ?? [];
    expect(drawn()).toEqual([
      { name: "Everyone", ticked: false },
      ...(listed.length === 0
        ? [{ name: "ana@example.com", ticked: true }]
        : [
            { name: "ANA@example.com", ticked: true },
            { name: "bo@example.com", ticked: false },
          ]),
    ]);
  }
);

test.each([
  [true, "the search box"],
  [false, "the list"],
])(
  "Enter on the focused row of a picked value that no row reports takes the row away and leaves the focus where the list opens it, whose mark the next Enter picks, with a search box %p in %s",
  async (searchable, holder) => {
    const user = userEvent.setup();
    render(<Machines searchable={searchable} />);
    const rows = () => screen.getAllByRole("option");
    act(() => screen.getByRole("option", { name: "ghost-box" }).focus());
    await user.keyboard("{Enter}");
    const focused = document.activeElement;
    const keyed = focused?.getAttribute("aria-activedescendant");
    const left = {
      focus:
        focused === screen.queryByRole("combobox", { name: "Search machines" })
          ? "the search box"
          : focused === screen.getByRole("listbox", { name: "Machine options" })
            ? "the list"
            : `${focused?.getAttribute("role") ?? focused?.tagName.toLowerCase()} ${focused?.textContent ?? ""}`,
      keyed: keyed == null ? null : document.getElementById(keyed)?.textContent,
      marked: rows()
        .filter((row) => row.hasAttribute("data-active"))
        .map((row) => row.textContent),
      rows: rows().map((row) => row.textContent),
    };
    await user.keyboard("{Enter}");
    expect({
      ...left,
      picked: rows()
        .filter((row) => row.getAttribute("aria-selected") === "true")
        .map((row) => row.textContent),
    }).toEqual({
      focus: holder,
      keyed: "alpha",
      marked: ["alpha"],
      picked: ["alpha"],
      rows: ["alpha", "bravo", "charlie"],
    });
  }
);

test("the choices show the active one again when the list itself changes size with the box that scrolls them the same, and once the reader types a later change leaves the list alone", async () => {
  const user = userEvent.setup();
  const resizes = installResizeObserver();
  const own = Element.prototype.scrollIntoView;
  const shown: string[] = [];
  Element.prototype.scrollIntoView = function (this: Element) {
    shown.push(this.textContent ?? "");
  };
  try {
    render(<Grouping onClose={() => undefined} />);
    const list = screen.getByRole("listbox", { name: "Group by options" });
    shown.length = 0;
    resizes.resize(list);
    const placed = [...shown];
    await user.keyboard("{ArrowUp}");
    shown.length = 0;
    resizes.resize(list);
    expect({ placed, placedAgain: shown }).toEqual({ placed: ["updated"], placedAgain: [] });
  } finally {
    Element.prototype.scrollIntoView = own;
    resizes.restore();
  }
});

function Grouping({ onClose }: { readonly onClose: () => void }): ReactNode {
  return (
    <div aria-label="Filter" role="dialog" style={{ maxHeight: 120, overflowY: "auto" }}>
      <FieldChoices
        close={onClose}
        field={{
          id: "group",
          kind: "one",
          label: "Group by",
          onChange: () => undefined,
          options: ["none", "status", "owner", "project", "label", "created", "updated"].map(
            (value) => ({
              label: value,
              value,
            })
          ),
          value: "updated",
        }}
        listId="group"
      />
    </div>
  );
}

const readerMoves: readonly (readonly [
  string,
  (user: UserEvent, list: HTMLElement, box: HTMLElement) => Promise<void>,
])[] = [
  [
    "turns the wheel",
    async (_user, list) => {
      act(() => {
        list.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 120 }));
      });
    },
  ],
  ["touches the list", (user, list) => user.pointer({ keys: "[TouchA]", target: list })],
  [
    "takes the scroll bar",
    (user, _list, box) => user.pointer({ keys: "[MouseLeft>]", target: box }),
  ],
  ["types", (user) => user.keyboard("{ArrowUp}")],
];

test.each(readerMoves)(
  "the choices show the active one again when the box that scrolls them changes size, and once the reader %s a later change leaves the list alone",
  async (_name, move) => {
    const user = userEvent.setup();
    const resizes = installResizeObserver();
    const own = Element.prototype.scrollIntoView;
    const shown: string[] = [];
    Element.prototype.scrollIntoView = function (this: Element) {
      shown.push(this.textContent ?? "");
    };
    try {
      render(<Grouping onClose={() => undefined} />);
      const list = screen.getByRole("listbox", { name: "Group by options" });
      const box = screen.getByRole("dialog", { name: "Filter" });
      shown.length = 0;
      resizes.resize(box);
      const placed = [...shown];
      await move(user, list, box);
      shown.length = 0;
      resizes.resize(box);
      expect({ placed, placedAgain: shown }).toEqual({ placed: ["updated"], placedAgain: [] });
    } finally {
      Element.prototype.scrollIntoView = own;
      resizes.restore();
    }
  }
);

function Author(): ReactNode {
  const [client] = useState(() => new QueryClient());
  const [selected, setSelected] = useState<readonly string[]>([]);
  const [open, setOpen] = useState(true);
  return (
    <QueryClientProvider client={client}>
      <output aria-label="Picked">{selected.join()}</output>
      <button onClick={() => setOpen(true)} type="button">
        Open
      </button>
      {open ? (
        <FieldChoices
          close={() => setOpen(false)}
          field={{
            emptyMessage: "Nobody matches that.",
            id: "author",
            kind: "many",
            label: "Author",
            onChange: setSelected,
            options: ["alice", "bob"],
            searchLabel: "Search people",
            selected,
            single: true,
            typed: (words) => `Use ${words}`,
          }}
          listId="author"
        />
      ) : null}
    </QueryClientProvider>
  );
}

test("a list that holds one value ticks its pick alone, replaces it with the next, takes it off on a second press, and closes on each", async () => {
  const user = userEvent.setup();
  render(<Author />);
  const reopen = () => user.click(screen.getByRole("button", { name: "Open" }));
  expect(screen.getByRole("listbox", { name: "Author options" })).not.toHaveAttribute(
    "aria-multiselectable"
  );
  await user.keyboard("{Enter}");
  expect(picked()).toBe("alice");
  expect(screen.queryByRole("listbox")).toBeNull();
  await reopen();
  expect(marked()).toEqual(["alice"]);
  expect(screen.getByRole("option", { name: "alice" })).toHaveAttribute("aria-selected", "true");
  await user.keyboard("{ArrowDown}{Enter}");
  expect(picked()).toBe("bob");
  await reopen();
  expect(marked()).toEqual(["bob"]);
  await user.keyboard("{Enter}");
  expect(picked()).toBe("");
  expect(screen.queryByRole("listbox")).toBeNull();
});

test("words that name no option are a row of their own, which picks the words as they were typed", async () => {
  const user = userEvent.setup();
  render(<Author />);
  await user.keyboard("alice");
  expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["alice"]);
  await user.clear(screen.getByRole("combobox", { name: "Search people" }));
  await user.keyboard("Session-01A");
  expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual([
    "Use Session-01A",
  ]);
  await user.keyboard("{Enter}");
  expect(picked()).toBe("Session-01A");
  await user.click(screen.getByRole("button", { name: "Open" }));
  expect(screen.getByRole("option", { name: "Session-01A" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  expect(screen.queryByRole("option", { name: "Use Session-01A" })).toBeNull();
});
