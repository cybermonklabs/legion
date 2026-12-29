import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";

import { rows } from "../__tests__/list-picks";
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

test("a list whose people cannot be read says so", async () => {
  const user = userEvent.setup();
  const listUsers = spyOn(api, "listUsers").mockRejectedValue(new Error("unreachable"));
  const view = renderPicker(<One />);
  try {
    await user.click(screen.getByRole("button", { name: "Owner" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the people list.");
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

test("a long address may break after its at sign and is never cut", async () => {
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
  const view = renderPicker(<Placed />);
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
