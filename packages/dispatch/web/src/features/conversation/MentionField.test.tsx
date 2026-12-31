import { beforeAll, expect, spyOn, test } from "bun:test";
import { type DispatchWritingBoxRow, dispatchWritingBox } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { renderWithQueries } from "../../__tests__/query-provider";
import { installResizeObserver } from "../../__tests__/scroll-box";
import {
  architectureTree,
  issueCollaborators,
  plannerAgent,
  searchResponse,
} from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import type { SearchResult } from "../../api/types";
import * as readersPlace from "../doc/readers-place";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { RefPickerDoor } from "../refs/ref-picker";
import { MentionField } from "./MentionField";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

interface HostKeys {
  readonly fromField: string[];
  readonly fromWindow: string[];
}

interface HeldWrites {
  draw?: () => void;
  holding: boolean;
}

function Host({
  doors,
  held,
  initialBody = "",
  keys,
  look,
  writing,
}: {
  doors?: readonly RefPickerDoor[];
  held?: HeldWrites;
  initialBody?: string;
  keys: HostKeys;
  look?: string;
  writing: DispatchWritingBoxRow;
}): ReactNode {
  const [body, setBody] = useState(initialBody);
  return (
    <>
      <MentionField
        body={body}
        doors={doors}
        issueKey="CORE-1"
        label="Comment"
        look={look}
        onChange={(change) => {
          if (held?.holding) {
            held.draw = () => setBody(change.body);
            return;
          }
          setBody(change.body);
        }}
        onKeyDown={(event) => keys.fromField.push(event.key)}
        writing={writing}
      />
      {held === undefined ? null : <input aria-label="Elsewhere" defaultValue="elsewhere" />}
    </>
  );
}

function renderField(
  writing = dispatchWritingBox("conversation-composer", "comment"),
  held?: HeldWrites,
  initialBody = "",
  {
    doors,
    hits = [],
    look,
  }: {
    readonly doors?: readonly RefPickerDoor[];
    readonly hits?: readonly SearchResult[];
    readonly look?: string;
  } = {}
) {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([plannerAgent()]);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([]);
  const getIssueCollaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue(
    issueCollaborators({
      people: [{ kind: "user", last_at: null, login: "alice@example.com", reasons: ["assignee"] }],
    })
  );
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(architectureTree());
  const search = spyOn(api, "search").mockResolvedValue(searchResponse(hits));
  const keys: HostKeys = { fromField: [], fromWindow: [] };
  const windowKeys = (event: KeyboardEvent) => keys.fromWindow.push(event.key);
  window.addEventListener("keydown", windowKeys);
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider
        client={
          new QueryClient({
            defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
          })
        }
      >
        <Host
          doors={doors}
          held={held}
          initialBody={initialBody}
          keys={keys}
          look={look}
          writing={writing}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    keys,
    search,
    restore: () => {
      window.removeEventListener("keydown", windowKeys);
      search.mockRestore();
      getArchitecture.mockRestore();
      getIssueCollaborators.mockRestore();
      listAgents.mockRestore();
      listUsers.mockRestore();
      view.unmount();
    },
  };
}

const PLANNER_ROW = { name: /^Planner\b/ } as const;

test("an open picker takes the arrows, Enter, Tab and Escape ahead of the host", async () => {
  const user = userEvent.setup();
  const { keys, restore } = renderField();

  try {
    const field = screen.getByRole("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("@");
    await screen.findByRole("option", PLANNER_ROW);
    keys.fromField.length = 0;
    keys.fromWindow.length = 0;
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{ArrowUp}");
    await user.keyboard("{Escape}");
    expect(keys.fromField).toEqual([]);
    expect(keys.fromWindow).toEqual([]);
  } finally {
    restore();
  }
});

test("an open picker leaves a composition's Enter and Escape to the host", async () => {
  const user = userEvent.setup();
  const { keys, restore } = renderField();

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("@");
    await screen.findByRole("option", PLANNER_ROW);
    keys.fromField.length = 0;
    keys.fromWindow.length = 0;
    pressInputMethodKey(field, "Enter", COMPOSING);
    pressInputMethodKey(field, "Escape", COMPOSING);
    pressInputMethodKey(field, "Enter", KEY_CODE_229);
    expect(field.value).toBe("@");
    expect(screen.getByRole("option", PLANNER_ROW)).toBeInTheDocument();
    expect(keys.fromField).toEqual(["Enter", "Escape", "Enter"]);
    expect(keys.fromWindow).toEqual(["Enter", "Escape", "Enter"]);
  } finally {
    restore();
  }
});

test("a closed picker leaves every key to the host", async () => {
  const user = userEvent.setup();
  const { keys, restore } = renderField();

  try {
    const field = screen.getByRole("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("hello");
    keys.fromField.length = 0;
    keys.fromWindow.length = 0;
    await user.keyboard("{ArrowDown}{ArrowUp}{Enter}{Escape}");
    expect(keys.fromField).toEqual(["ArrowDown", "ArrowUp", "Enter", "Escape"]);
    expect(keys.fromWindow).toEqual(["ArrowDown", "ArrowUp", "Enter", "Escape"]);
  } finally {
    restore();
  }
});

test("a field whose doors leave out issues opens nothing at #, and its [[ still finds an issue", async () => {
  const user = userEvent.setup();
  const relay: SearchResult = {
    href: "/issues/CORE-2",
    id: "CORE-2",
    kind: "issue",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.1,
    snippet: "The relay drops a reply",
  };
  const { keys, restore, search } = renderField(undefined, undefined, "", {
    doors: ["all", "parties"],
    hits: [relay],
  });

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("#CORE");
    expect(screen.queryByTestId("ref-picker")).not.toBeInTheDocument();
    keys.fromField.length = 0;
    await user.keyboard("{Enter}");
    expect(keys.fromField).toEqual(["Enter"]);
    await waitFor(() => expect(field.value).toBe("#CORE\n"));

    await user.paste("[[Relay");
    await screen.findByRole("option", { name: /Relay drops a reply/ });
    expect(search.mock.calls.map((call) => call[0])).not.toContain("CORE");
    expect(search.mock.calls.some((call) => call[1]?.kind?.includes("issue"))).toBe(true);
  } finally {
    restore();
  }
});

test("Enter takes the highlighted row into the draft at the caret", async () => {
  const user = userEvent.setup();
  const { restore } = renderField();

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("ask @");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{ArrowDown}{ArrowUp}{Enter}");
    await waitFor(() =>
      expect(field.value).toBe("ask [@Planner](dispatch://agent/planner-session)")
    );
  } finally {
    restore();
  }
});

test("a pick replaces the trigger and leaves the text after the caret", async () => {
  const user = userEvent.setup();
  const { restore } = renderField(dispatchWritingBox("decisions-change", "comment"));

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("tail");
    field.setSelectionRange(0, 0);
    await user.paste("@");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{ArrowDown}{ArrowUp}{Enter}");
    await waitFor(() =>
      expect(field.value).toBe("[@Planner](dispatch://agent/planner-session)tail")
    );
  } finally {
    restore();
  }
});

test("the caret inside a written mention opens no list, and Enter is the host's", async () => {
  const user = userEvent.setup();
  const { keys, restore } = renderField();
  const mention = "[@Planner](dispatch://agent/planner-session)";

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(mention);
    await user.keyboard("{ArrowLeft}".repeat(mention.length - "[@Plan".length));
    expect(field.selectionStart).toBe("[@Plan".length);
    expect(screen.queryByTestId("ref-picker")).not.toBeInTheDocument();

    keys.fromField.length = 0;
    await user.keyboard("{Enter}");
    expect(keys.fromField).toEqual(["Enter"]);
    await waitFor(() => expect(field.value).toBe("[@Plan\nner](dispatch://agent/planner-session)"));
  } finally {
    restore();
  }
});

test("Shift+Enter at the end of a list item adds a plain line where Enter is the newline key", async () => {
  const user = userEvent.setup();
  const { restore } = renderField();

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("- One");
    await user.keyboard("{Shift>}{Enter}{/Shift}");
    await waitFor(() => expect(field.value).toBe("- One\n"));
    expect(field.selectionStart).toBe("- One\n".length);
  } finally {
    restore();
  }
});

test("a door opens in a link's address, and a party picked there is its bare address", async () => {
  const user = userEvent.setup();
  const { restore } = renderField();

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("[the plan](@");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(field.value).toBe("[the plan](dispatch://agent/planner-session"));
  } finally {
    restore();
  }
});

test("a key typed straight after a pick in the middle of a draft lands right after the mention, and the keys after it follow in the order typed", async () => {
  const user = userEvent.setup({ delay: null });
  const { restore } = renderField();
  const typed = "Hello [@Planner](dispatch://agent/planner-session) my";

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(" world");
    field.setSelectionRange(0, 0);
    await user.paste("Hello @");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{Enter} my");
    expect(field.value).toBe(`${typed} world`);
    expect(field.selectionStart).toBe(typed.length);
    expect(field.selectionEnd).toBe(typed.length);
  } finally {
    restore();
  }
});

test("a press elsewhere before the host draws the pick's text keeps the focus and the caret where the reader put them", async () => {
  const user = userEvent.setup();
  const held: HeldWrites = { holding: false };
  const { restore } = renderField(dispatchWritingBox("conversation-composer", "comment"), held);

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const elsewhere = screen.getByRole<HTMLInputElement>("textbox", { name: "Elsewhere" });
    await user.click(field);
    await user.paste(" world");
    field.setSelectionRange(0, 0);
    await user.paste("Hello @");
    await screen.findByRole("option", PLANNER_ROW);
    held.holding = true;
    await user.keyboard("{Enter}");
    expect(field.value).toBe("Hello @ world");
    await user.pointer({ keys: "[MouseLeft]", offset: 2, target: elsewhere });
    act(() => held.draw?.());
    expect(field.value).toBe("Hello [@Planner](dispatch://agent/planner-session) world");
    expect(elsewhere).toHaveFocus();
    expect(elsewhere.selectionStart).toBe(2);
    expect(elsewhere.selectionEnd).toBe(2);
  } finally {
    restore();
  }
});

test("with no reader act, a pick places the caret right after the mention", async () => {
  const user = userEvent.setup();
  const { restore } = renderField();
  const afterMention = "Hello [@Planner](dispatch://agent/planner-session)".length;

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(" world");
    field.setSelectionRange(0, 0);
    await user.paste("Hello @");
    await screen.findByRole("option", PLANNER_ROW);
    await user.keyboard("{Enter}");
    expect(field.value).toBe("Hello [@Planner](dispatch://agent/planner-session) world");
    expect(field).toHaveFocus();
    expect(field.selectionStart).toBe(afterMention);
    expect(field.selectionEnd).toBe(afterMention);
  } finally {
    restore();
  }
});

function partsOfTheList(placed: { mock: { calls: [HTMLElement, ...unknown[]][] } }): string[] {
  return placed.mock.calls.map(([element]) => element.getAttribute("role") ?? element.tagName);
}

test("with the list open, a field that a new width makes taller brings the list and then its highlighted row back into view", async () => {
  const sizes = installResizeObserver();
  const placed = spyOn(readersPlace, "placeInView").mockImplementation(() => {});
  const { restore } = renderField();
  try {
    const user = userEvent.setup();
    const field = screen.getByRole("textbox", { name: "Comment" });
    await user.type(field, "@Plan");
    const row = await screen.findByRole("option", PLANNER_ROW);
    expect(placed.mock.lastCall?.[0]).toBe(row);
    placed.mockClear();

    Object.defineProperty(field, "offsetHeight", { configurable: true, value: 140 });
    sizes.resize(field);
    expect(partsOfTheList(placed)).toEqual(["listbox", "option"]);
    expect(placed.mock.lastCall?.[0] === row).toBe(true);

    sizes.resize(field);
    expect(placed).toHaveBeenCalledTimes(2);
  } finally {
    restore();
    placed.mockRestore();
    sizes.restore();
  }
});

async function placeOnResize(
  look: string | undefined,
  size: "offsetHeight" | "offsetWidth",
  to: number
) {
  const sizes = installResizeObserver();
  const placed = spyOn(readersPlace, "placeInView").mockImplementation(() => {});
  const { restore } = renderField(undefined, undefined, "", { look });
  try {
    const user = userEvent.setup();
    const field = screen.getByRole("textbox", { name: "Comment" });
    await user.type(field, "@Plan");
    const row = await screen.findByRole("option", PLANNER_ROW);
    expect(placed.mock.lastCall?.[0] === row).toBe(true);
    placed.mockClear();

    Object.defineProperty(field, size, { configurable: true, value: to });
    sizes.resize(field);
    expect(placed.mock.lastCall?.[0] === row).toBe(true);
    return partsOfTheList(placed);
  } finally {
    restore();
    placed.mockRestore();
    sizes.restore();
  }
}

test("with the list open, a field that a new width makes narrower brings the list and then its highlighted row back into view", async () => {
  expect(await placeOnResize(undefined, "offsetWidth", 240)).toEqual(["listbox", "option"]);
});

test("with the list open under a field of its own look, a new width brings the list and then its highlighted row back into view", async () => {
  expect(await placeOnResize("flex min-w-0 flex-wrap", "offsetWidth", 240)).toEqual([
    "listbox",
    "option",
  ]);
});

test("a field is named by its visible label, and by the same words where the label is hidden", () => {
  const field = (labelHidden: boolean) => (
    <MemoryRouter>
      <MentionField
        body=""
        label="Reason"
        labelHidden={labelHidden}
        onChange={() => undefined}
        writing={dispatchWritingBox("approval-reason", "approval-reason")}
      />
    </MemoryRouter>
  );
  const view = renderWithQueries(field(false));
  expect(screen.getByRole("textbox", { name: "Reason" })).toBe(screen.getByLabelText("Reason"));
  expect(screen.getByText("Reason").tagName).toBe("LABEL");
  view.rerender(field(true));
  expect(screen.getByRole("textbox", { name: "Reason" })).toBeInTheDocument();
  expect(screen.queryByText("Reason")).not.toBeInTheDocument();
});
