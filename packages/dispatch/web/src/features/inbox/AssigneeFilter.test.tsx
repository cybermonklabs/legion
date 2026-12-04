import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { api } from "../../api/client";
import type { DispatchUser, InboxRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AssigneeFilter } from "./AssigneeFilter";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import { address, renderInbox, rowIds } from "./inbox-page-fixture";
import { UNASSIGNED_FILTER_VALUE } from "./sections";

// The rows that render the whole Inbox draw their questions through the shared renderer, whose
// Markdown engine loads lazily, and read the signed-in reader and the reads every Inbox makes.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const viewer = "alice@example.com";
const bob = "bob@example.com";
/** Someone the people list never carries, as a value read from `?assignee=` can be. */
const carol = "carol@example.com";
const people: DispatchUser[] = [{ login: viewer }, { login: bob }];

/** How many rows each value holds, as the Inbox's bar counts them for this field. The rows a
 *  fallback reached (`fallback`) count under that value and under their person both. */
const counts = new Map([
  [viewer, 3],
  [bob, 1],
  [carol, 0],
  ["unassigned", 2],
  ["fallback", 4],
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
  const listUsers = spyOn(api, "listUsers");
  if (users instanceof Error) {
    listUsers.mockRejectedValue(users);
  } else {
    listUsers.mockResolvedValue(users);
  }
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Host onChange={onChange} selected={selected} />
    </QueryClientProvider>
  );
  return {
    listUsers,
    unmount: () => {
      view.unmount();
      listUsers.mockRestore();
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
  const { listUsers, unmount } = renderFilter();
  try {
    // An Inbox nobody filters costs no read of who has signed in.
    expect(listUsers).not.toHaveBeenCalled();

    await user.click(trigger());
    await screen.findByRole("option", { name: new RegExp(bob) });
    expect(listUsers).toHaveBeenCalledTimes(1);

    await user.click(trigger());
    await user.click(trigger());
    await screen.findByRole("option", { name: new RegExp(bob) });
    expect(listUsers).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
  }
});

test("the options list Unassigned and Reached by a fallback first, then the logins, and detail the reader's own row", async () => {
  const user = userEvent.setup();
  const { unmount } = renderFilter({ selected: [] });
  try {
    await user.click(trigger());
    await screen.findByRole("option", { name: new RegExp(bob) });
    // The detail runs into the label in `textContent`: each row ends with how many rows that
    // value holds, and the reader's own says so first.
    expect(optionTexts()).toEqual([
      "Unassigned2",
      "Reached by a fallback4",
      `${viewer}you · 3`,
      `${bob}1`,
    ]);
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
    expect(optionTexts()).toEqual(["Unassigned2", "Reached by a fallback4", `✓${carol}0`]);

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
    expect(optionTexts()).toEqual([
      "Unassigned2",
      "Reached by a fallback4",
      `${viewer}you · 3`,
      `${bob}1`,
      `✓${carol}0`,
    ]);
  } finally {
    unmount();
  }
});

// dispatch://INFRA-7682/spec#b-ask-source: the filter offers the asks whose person a fallback
// gave, the asks whose `asked_of` is empty now, under one value of its own (`fallback` in the
// address), beside Unassigned and before the people.
test("the filter offers Reached by a fallback and picks it", async () => {
  const user = userEvent.setup();
  const changes: (readonly string[])[] = [];
  const { unmount } = renderFilter({
    onChange: (selected) => changes.push(selected),
    selected: [],
  });
  try {
    await user.click(trigger());
    await user.click(await screen.findByRole("option", { name: /^Reached by a fallback/ }));
    expect(changes).toEqual([["fallback"]]);
  } finally {
    unmount();
  }
  const picked = renderFilter({ selected: ["fallback"] });
  try {
    expect(trigger().textContent).toBe("Assignee · Reached by a fallback");
  } finally {
    picked.unmount();
  }
});

const HANDED_AT = "2026-12-01T09:30:00Z";

/** An open question `id` on issue `key`, which alice holds unless `overrides` says otherwise. */
function ask(id: string, key: string, overrides: Partial<InboxRow> = {}): InboxRow {
  return issueAsk({
    id,
    issue: { assignee: "alice", key, title: `${key} title` },
    issue_key: key,
    question: `The ${id} question?`,
    ...overrides,
  });
}

test("picking Reached by a fallback leaves exactly the asks with no asked_of, the handed-back ask among them", async () => {
  const user = userEvent.setup();
  // One ask of each way a person is reached, each as the Inbox lists it.
  const rows = [
    ask("named", "CORE-1", { asked_of: "bob", waiting_on_source: "asked_of" }),
    ask("handed-on", "CORE-2", {
      asked_of: "bob",
      asked_of_at: HANDED_AT,
      asked_of_by: "alice",
      waiting_on_source: "asked_of",
    }),
    ask("handed-back", "CORE-3", {
      asked_of_at: HANDED_AT,
      asked_of_by: "bob",
      waiting_on_source: "assignee",
    }),
    ask("assignee", "CORE-4", { waiting_on_source: "assignee" }),
    ask("default", "CORE-5", {
      issue: { assignee: null, key: "CORE-5", title: "CORE-5 title" },
      waiting_on_source: "default_assignee",
    }),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const { unmount } = renderInbox("/?assignee=everyone");
  try {
    await screen.findByText("The default question?");
    expect([...rowIds()].sort()).toEqual([
      "assignee",
      "default",
      "handed-back",
      "handed-on",
      "named",
    ]);
    await user.click(screen.getByRole("button", { name: "Filter" }));
    await user.click(screen.getByRole("button", { name: "Filter by assignee" }));
    // The popover's own list: every open ask's card carries a people picker of its own.
    const listbox = await screen.findByRole("listbox", { name: "Assignee options" });
    await user.click(await within(listbox).findByRole("option", { name: /^Reached by a fallback/ }));
    expect(address()).toBe("/?assignee=fallback");
    expect([...rowIds()].sort()).toEqual(["assignee", "default", "handed-back"]);
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});
