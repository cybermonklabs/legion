import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, StrictMode, useRef, useState } from "react";

import { rows } from "../__tests__/list-picks";
import { answerRequests } from "../__tests__/network";
import { api } from "../api/client";
import { PeoplePicker, type TypedPerson } from "./PeoplePicker";

const LONG = "elizabeth.featherstonehaugh-cavendish.research@example.com";

function people(...logins: string[]) {
  return spyOn(api, "listUsers").mockResolvedValue(logins.map((login) => ({ login })));
}

function renderPicker(picker: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}>{picker}</QueryClientProvider>);
}

const named = (address: string) => `Add ${address}`;

function Several({ typed, without }: { typed?: TypedPerson; without?: string }): ReactNode {
  const [open, setOpen] = useState(false);
  const [selected, setSelected] = useState<string[]>([]);
  return (
    <>
      <PeoplePicker
        clearable={false}
        label="Members"
        onChange={setSelected}
        onOpenChange={setOpen}
        open={open}
        selected={selected}
        typed={typed}
        without={without}
      />
      <output data-testid="selected">{selected.join(",")}</output>
    </>
  );
}

function One({ typed }: { typed?: TypedPerson }): ReactNode {
  const [open, setOpen] = useState(false);
  const [picked, setPicked] = useState<string[]>([]);
  return (
    <>
      <PeoplePicker
        label="Owner"
        mode="single"
        onOpenChange={setOpen}
        onPick={(login) => setPicked([...picked, login])}
        open={open}
        typed={typed}
      />
      <output data-testid="picked">{picked.join(",")}</output>
    </>
  );
}

test("the people are read once the list opens, and it says so until they come", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ login: string }[]>();
  const listUsers = spyOn(api, "listUsers").mockReturnValue(answer.promise);
  const view = renderPicker(<One />);
  try {
    expect(listUsers).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Owner" }));
    expect(screen.getByRole("combobox", { name: "Search people" })).toHaveFocus();
    expect(screen.getByText("Loading people…")).toBeInTheDocument();
    answer.resolve([{ login: "ann@example.com" }]);
    await user.click(await screen.findByRole("option", { name: "ann@example.com" }));
    expect(screen.getByTestId("picked").textContent).toBe("ann@example.com");
    expect(screen.getByRole("button", { name: "Owner" })).toHaveFocus();
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
});

test("a person past the server's longest page of people is offered and can be picked", async () => {
  const user = userEvent.setup();
  const everybody = Array.from({ length: 201 }, (_, index) => ({
    email: `person-${String(index).padStart(3, "0")}@example.com`,
    name: null,
  }));
  answerRequests(
    http.get("/api/v2/people", ({ request }) => {
      const query = new URL(request.url).searchParams;
      const limit = Math.min(Number(query.get("limit") ?? 50), 200);
      const start = Number(query.get("page_token") ?? 0);
      const end = start + limit;
      return Response.json({
        items: everybody.slice(start, end),
        left_out: ["member_kind"],
        next: end < everybody.length ? `/api/v2/people?limit=${limit}&page_token=${end}` : null,
        total: everybody.length,
      });
    })
  );
  const view = renderPicker(<One />);
  try {
    await user.click(screen.getByRole("button", { name: "Owner" }));
    await user.type(screen.getByRole("combobox", { name: "Search people" }), "person-200");
    await user.click(await screen.findByRole("option", { name: "person-200@example.com" }));
    expect(screen.getByTestId("picked").textContent).toBe("person-200@example.com");
  } finally {
    view.unmount();
  }
});

test("while the people are read, the list says so beside the row that takes a typed address", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ login: string }[]>();
  const listUsers = spyOn(api, "listUsers").mockReturnValue(answer.promise);
  const view = renderPicker(<Several typed={{ accepts: "address", label: named }} />);
  try {
    await user.click(screen.getByRole("button", { name: "Members" }));
    const list = screen.getByRole("listbox", { name: "Members options" });
    const search = screen.getByRole("combobox", { name: "Search people" });
    await user.type(search, "bea@example.com");
    expect(rows(list)).toEqual(["+Add bea@example.com"]);
    expect(within(list).getByText("Loading people…")).toBeInTheDocument();
    answer.resolve([{ login: "ann@example.com" }]);
    await waitFor(() => expect(within(list).queryByText("Loading people…")).toBeNull());
    expect(rows(list)).toEqual(["+Add bea@example.com"]);
    expect(within(list).queryByText("Nobody matches that.")).toBeNull();
  } finally {
    answer.resolve([]);
    view.unmount();
    listUsers.mockRestore();
  }
});

test.each([
  ["address", "ann@example.com", "joann@example.com", false],
  ["address", "ann@example.com", "ann@example.com", false],
  ["text", "Session-01A", "Other-Session-01A", true],
] as const)(
  "a typed %s row keeps the active choice when the people answer with %s among %s",
  async (accepts, typed, returned, single) => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<{ login: string }[]>();
    const listUsers = spyOn(api, "listUsers").mockReturnValue(answer.promise);
    const choice = { accepts, label: named };
    const view = renderPicker(single ? <One typed={choice} /> : <Several typed={choice} />);
    try {
      await user.click(screen.getByRole("button", { name: single ? "Owner" : "Members" }));
      const search = screen.getByRole("combobox", { name: "Search people" });
      await user.type(search, typed);
      expect(search).toHaveAttribute(
        "aria-activedescendant",
        screen.getByRole("option", { name: named(typed) }).id
      );
      await act(async () => answer.resolve([{ login: returned }]));
      await waitFor(() => expect(screen.queryByText("Loading people…")).toBeNull());
      const active = document.getElementById(search.getAttribute("aria-activedescendant") ?? "");
      expect(active).toHaveAccessibleName(returned === typed ? typed : named(typed));
      await user.keyboard("{Enter}");
      expect(screen.getByTestId(single ? "picked" : "selected").textContent).toBe(typed);
    } finally {
      answer.resolve([]);
      view.unmount();
      listUsers.mockRestore();
    }
  }
);

test("opening the people list again reads people who signed in after its first answer", async () => {
  const user = userEvent.setup();
  const listUsers = people("ann@example.com");
  const view = renderPicker(<One />);
  try {
    const opener = screen.getByRole("button", { name: "Owner" });
    await user.click(opener);
    await screen.findByRole("option", { name: "ann@example.com" });
    await user.keyboard("{Escape}");
    listUsers.mockResolvedValue([{ login: "ann@example.com" }, { login: "bea@example.com" }]);
    await user.click(opener);
    await user.click(await screen.findByRole("option", { name: "bea@example.com" }));
    expect(screen.getByTestId("picked").textContent).toBe("bea@example.com");
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
});

test("a list whose people cannot be read says so", async () => {
  const user = userEvent.setup();
  const listUsers = spyOn(api, "listUsers").mockRejectedValue(new Error("unreachable"));
  const view = renderPicker(<One />);
  try {
    await user.click(screen.getByRole("button", { name: "Owner" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the people list.");
    expect(screen.queryByText("Nobody matches that.")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
});

test("several people are ticked in one list, which offers no row that clears them all", async () => {
  const user = userEvent.setup();
  const listUsers = people("ann@example.com", "bob@example.com");
  const view = renderPicker(<Several />);
  try {
    await user.click(screen.getByRole("button", { name: "Members" }));
    await user.click(await screen.findByRole("option", { name: "ann@example.com" }));
    await user.click(screen.getByRole("option", { name: "bob@example.com" }));
    expect(screen.getByTestId("selected").textContent).toBe("ann@example.com,bob@example.com");
    expect(screen.queryByRole("button", { name: /^(Clear|No) members/ })).toBeNull();
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
});

test("only a whole address that is not in the list gives the row that takes it, compared without case", async () => {
  const user = userEvent.setup();
  const listUsers = people("joann@example.com", "owner@example.com");
  const view = renderPicker(
    <Several typed={{ accepts: "address", label: named }} without="owner@example.com" />
  );
  try {
    await user.click(screen.getByRole("button", { name: "Members" }));
    const list = screen.getByRole("listbox", { name: "Members options" });
    const search = screen.getByRole("combobox", { name: "Search people" });
    await within(list).findByRole("option", { name: "joann@example.com" });
    expect(rows(list)).toEqual(["joann@example.com"]);
    for (const none of [
      "ann",
      "ann@",
      "ann@example",
      "ann@example.",
      "ann bee@example.com",
      "ann,bee@example.com",
      "a@b@example.com",
      "JoAnn@Example.com",
      "Owner@Example.com",
    ]) {
      await user.clear(search);
      await user.type(search, none);
      expect(within(list).queryByRole("option", { name: /^Add / }), none).toBeNull();
    }
    await user.clear(search);
    await user.type(search, "Ann@Example.com");
    expect(rows(list)).toEqual(["joann@example.com", "+Add Ann@Example.com"]);
    await user.click(within(list).getByRole("option", { name: "Add Ann@Example.com" }));
    expect(screen.getByTestId("selected").textContent).toBe("ann@example.com");
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
});

test("a Unicode spelling stays distinct from the ASCII login in exclusions, typed rows and ticks", async () => {
  const user = userEvent.setup();
  const listUsers = people("kate@example.com");
  const view = renderPicker(
    <Several typed={{ accepts: "address", label: named }} without="Kate@Example.com" />
  );
  try {
    await user.click(screen.getByRole("button", { name: "Members" }));
    const search = screen.getByRole("combobox", { name: "Search people" });
    await screen.findByRole("option", { name: "kate@example.com" });
    await user.type(search, "kate@example.com");
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("kate@example.com");
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
  const another = people("kate@example.com");
  const typed = renderPicker(<Several typed={{ accepts: "address", label: named }} />);
  try {
    await user.click(screen.getByRole("button", { name: "Members" }));
    const search = screen.getByRole("combobox", { name: "Search people" });
    await screen.findByRole("option", { name: "kate@example.com" });
    await user.type(search, "Kate@Example.com");
    expect(screen.queryByRole("option", { name: "kate@example.com" })).toBeNull();
    expect(screen.getByRole("option", { name: "Add Kate@Example.com" })).toBeInTheDocument();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("selected").textContent).toBe("Kate@example.com");
    const kate = screen.getByRole("option", { name: "kate@example.com" });
    expect(kate).toHaveAttribute("aria-selected", "false");
    await user.click(kate);
    expect(screen.getByTestId("selected").textContent).toBe("Kate@example.com,kate@example.com");
    await user.click(kate);
    expect(screen.getByTestId("selected").textContent).toBe("Kate@example.com");
  } finally {
    typed.unmount();
    another.mockRestore();
  }
});

test("a list with no row for a typed person offers none", async () => {
  const user = userEvent.setup();
  const listUsers = people("ann@example.com");
  const view = renderPicker(<One />);
  try {
    await user.click(screen.getByRole("button", { name: "Owner" }));
    await screen.findByRole("option", { name: "ann@example.com" });
    await user.keyboard("nobody@example.com{Enter}");
    expect(screen.queryByRole("option")).toBeNull();
    expect(screen.getByText("Nobody matches that.")).toBeInTheDocument();
    expect(screen.getByTestId("picked").textContent).toBe("");
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
});

test("a list that takes any text gives it as it was typed", async () => {
  const user = userEvent.setup();
  const listUsers = people("ann@example.com");
  const view = renderPicker(<One typed={{ accepts: "text", label: (text) => `Use ${text}` }} />);
  try {
    await user.click(screen.getByRole("button", { name: "Owner" }));
    await user.keyboard("Session-01A");
    expect(screen.getByRole("option", { name: "Use Session-01A" })).toBeInTheDocument();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("picked").textContent).toBe("Session-01A");
    expect(screen.queryByRole("listbox")).toBeNull();
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
});

test("a long address row has a break opportunity after its at sign and no truncation class", async () => {
  const user = userEvent.setup();
  const listUsers = people(LONG);
  const view = renderPicker(<One />);
  try {
    await user.click(screen.getByRole("button", { name: "Owner" }));
    const row = await screen.findByRole("option", { name: LONG });
    expect(row.querySelector("wbr")?.previousSibling?.textContent).toBe(
      "elizabeth.featherstonehaugh-cavendish.research@"
    );
    expect(row.querySelector(".truncate")).toBeNull();
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
});

function Placed(): ReactNode {
  const place = useRef<HTMLSpanElement>(null);
  const [open, setOpen] = useState(false);
  const [picked, setPicked] = useState("");
  return (
    <>
      <span ref={place}>Card</span>
      <button onClick={() => setOpen(true)} type="button">
        Hand on
      </button>
      {open ? (
        <PeoplePicker
          anchorRef={place}
          label="Hand to"
          mode="single"
          onOpenChange={setOpen}
          onPick={setPicked}
          open
          value="bob@example.com"
        />
      ) : null}
      <output data-testid="picked">{picked}</output>
    </>
  );
}

test("a list with no button of its own opens at the place it is given and gives the focus back", async () => {
  const user = userEvent.setup();
  const listUsers = people("ann@example.com", "bob@example.com");
  const view = renderPicker(
    <StrictMode>
      <Placed />
    </StrictMode>
  );
  try {
    const opener = screen.getByRole("button", { name: "Hand on" });
    for (const leave of ["{Escape}", "{Tab}"]) {
      await user.click(opener);
      const list = screen.getByRole("dialog", { name: "Hand to" });
      expect(within(list).getByRole("combobox", { name: "Search people" })).toHaveFocus();
      expect(screen.getAllByRole("button")).toEqual([opener]);
      await user.keyboard(leave);
      expect(screen.queryByRole("dialog"), leave).toBeNull();
      expect(opener, leave).toHaveFocus();
    }
    await user.click(opener);
    expect(await screen.findByRole("option", { name: "bob@example.com" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await user.keyboard("ann{Enter}");
    expect(screen.getByTestId("picked").textContent).toBe("ann@example.com");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }
});
