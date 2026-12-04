import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { settle } from "../../__tests__/fake-clock";
import { failTransport, received, serve } from "../../__tests__/fake-server";
import { emptyPage } from "../../__tests__/network";
import type { DispatchUser } from "../../api/types";
import { AssigneeFilter } from "./AssigneeFilter";
import { UNASSIGNED_FILTER_VALUE } from "./sections";

const viewer = "alice@example.com";
const bob = "bob@example.com";
/** Someone the people list never carries, as a value read from `?assignee=` can be. */
const carol = "carol@example.com";
const people: DispatchUser[] = [{ login: viewer }, { login: bob }];

/** How many rows each value holds, as the Inbox's bar counts them for this field. */
const counts = new Map([
  [viewer, 3],
  [bob, 1],
  [carol, 0],
  ["unassigned", 2],
]);

/** The host the Inbox is: it owns the popover's open state, the filter only reports it. */
function Host({
  onChange,
  selected,
}: {
  onChange: (selected: readonly string[]) => void;
  selected: readonly string[];
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <AssigneeFilter
      counts={counts}
      onChange={onChange}
      onOpenChange={setOpen}
      open={open}
      selected={selected}
      viewer={viewer}
    />
  );
}

function renderFilter({
  onChange = () => {},
  selected = [viewer],
  /** An Error rejects `GET /users`, as an unreachable server does. */
  users = people,
}: {
  onChange?: (selected: readonly string[]) => void;
  selected?: readonly string[];
  users?: DispatchUser[] | Error;
} = {}) {
  if (users instanceof Error) {
    failTransport("get", "/api/v2/users", "failed fetch");
  } else {
    serve("get", "/api/v2/users", { ...emptyPage, items: users, total: users.length });
  }
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Host onChange={onChange} selected={selected} />
    </QueryClientProvider>
  );
  return {
    unmount: () => {
      view.unmount();
    },
  };
}

function trigger(): HTMLElement {
  return screen.getByRole("button", { name: "Filter by assignee" });
}

/** Each row's whole text: its label, then the muted detail the reader's own row carries. */
function optionTexts(): string[] {
  return screen.getAllByRole("option").map((option) => option.textContent ?? "");
}

test("the trigger names the selection in the reader's own words", () => {
  const cases: readonly (readonly [readonly string[], string])[] = [
    [[viewer], "Assignee · you"],
    [[], "Assignee · everyone"],
    [[UNASSIGNED_FILTER_VALUE], "Assignee · Unassigned"],
    [[bob], `Assignee · ${bob}`],
    [[viewer, bob], "Assignee · 2"],
  ];
  for (const [selected, text] of cases) {
    const { unmount } = renderFilter({ selected });
    try {
      expect(trigger().textContent).toBe(text);
    } finally {
      unmount();
    }
  }
});

test("the people are read on the first open and then kept, never on a render", async () => {
  const user = userEvent.setup();
  const { unmount } = renderFilter();
  try {
    // An Inbox nobody filters costs no read of who has signed in.
    await act(settle);
    expect(received({ method: "get", route: "/api/v2/users" })).toHaveLength(0);

    await user.click(trigger());
    await screen.findByRole("option", { name: new RegExp(bob) });
    expect(optionTexts()).toEqual(["Unassigned2", `✓${viewer}you · 3`, `${bob}1`]);

    await user.click(trigger());
    await user.click(trigger());
    await screen.findByRole("option", { name: new RegExp(bob) });
    expect(optionTexts()).toEqual(["Unassigned2", `✓${viewer}you · 3`, `${bob}1`]);
    expect(received({ method: "get", route: "/api/v2/users" })).toHaveLength(1);
  } finally {
    unmount();
  }
});

test("the options list Unassigned first, then the logins, and detail the reader's own row", async () => {
  const user = userEvent.setup();
  const { unmount } = renderFilter({ selected: [] });
  try {
    await user.click(trigger());
    await screen.findByRole("option", { name: new RegExp(bob) });
    // The detail runs into the label in `textContent`: each row ends with how many rows that
    // value holds, and the reader's own says so first.
    expect(optionTexts()).toEqual(["Unassigned2", `${viewer}you · 3`, `${bob}1`]);
  } finally {
    unmount();
  }
});

test("the search narrows the people and says so when it matches nobody", async () => {
  const user = userEvent.setup();
  const { unmount } = renderFilter({ selected: [] });
  try {
    await user.click(trigger());
    await screen.findByRole("option", { name: new RegExp(bob) });
    const search = screen.getByRole("combobox", { name: "Search people" });

    await user.clear(search);
    await user.click(search);
    await user.paste("bob");
    expect(optionTexts()).toEqual([`${bob}1`]);

    await user.clear(search);
    await user.click(search);
    await user.paste("unas");
    expect(optionTexts()).toEqual(["Unassigned2"]);

    await user.clear(search);
    await user.click(search);
    await user.paste("nobody");
    expect(screen.queryAllByRole("option").length).toBe(0);
    expect(screen.getByText("No matching person.")).toBeDefined();
  } finally {
    unmount();
  }
});

test("a failed read says so and leaves the filter working from the address", async () => {
  const user = userEvent.setup();
  const changes: (readonly string[])[] = [];
  const { unmount } = renderFilter({
    onChange: (selected) => changes.push(selected),
    selected: [carol],
    users: new Error("users unreachable"),
  });
  try {
    await user.click(trigger());
    await screen.findByText("Could not load the people list.");
    // What the address filters by is still there to see and to switch off.
    expect(optionTexts()).toEqual(["Unassigned2", `✓${carol}0`]);

    await user.click(screen.getByRole("option", { name: new RegExp(carol) }));
    await user.click(screen.getByRole("option", { name: /Unassigned/ }));
    expect(changes).toEqual([[], [carol, UNASSIGNED_FILTER_VALUE]]);
  } finally {
    unmount();
  }
});

test("a selected person the people list does not hold is still a row", async () => {
  const user = userEvent.setup();
  const { unmount } = renderFilter({ selected: [carol] });
  try {
    await user.click(trigger());
    await screen.findByRole("option", { name: new RegExp(bob) });
    expect(optionTexts()).toEqual(["Unassigned2", `${viewer}you · 3`, `${bob}1`, `✓${carol}0`]);
  } finally {
    unmount();
  }
});
