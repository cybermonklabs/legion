import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event has no form for a turn of the wheel
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { installResizeObserver } from "../__tests__/scroll-box";
import { FieldChoices } from "./FieldChoices";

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

function Machines({ searchable }: { readonly searchable: boolean }): ReactNode {
  const [client] = useState(() => new QueryClient());
  const [selected, setSelected] = useState<readonly string[]>(["ghost-box"]);
  const reported = ["alpha", "bravo", "charlie"];
  const ghosts = selected.filter((value) => !reported.includes(value));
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
          options: ["alpha", ...ghosts, "bravo", "charlie"],
          searchLabel: searchable ? "Search machines" : undefined,
          selected,
        }}
        listId="machines"
      />
    </QueryClientProvider>
  );
}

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

function Grouping({ onClose }: { readonly onClose: () => void }): ReactNode {
  return (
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
  );
}

const readerMoves: readonly (readonly [
  string,
  (user: UserEvent, list: HTMLElement) => Promise<void>,
])[] = [
  [
    "turns the wheel",
    async (_user, list) => {
      fireEvent.wheel(list, { deltaY: 120 });
    },
  ],
  ["touches the list", (user, list) => user.pointer({ keys: "[TouchA]", target: list })],
  ["takes the scroll bar", (user, list) => user.pointer({ keys: "[MouseLeft>]", target: list })],
  ["types", (user) => user.keyboard("{ArrowUp}")],
];

test.each(readerMoves)(
  "the choices show the active one again when the list is placed, and once the reader %s a second placing leaves the list alone",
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
      shown.length = 0;
      resizes.resize(list);
      const placed = [...shown];
      await move(user, list);
      shown.length = 0;
      resizes.resize(list);
      expect({ placed, placedAgain: shown }).toEqual({ placed: ["updated"], placedAgain: [] });
    } finally {
      Element.prototype.scrollIntoView = own;
      resizes.restore();
    }
  }
);
