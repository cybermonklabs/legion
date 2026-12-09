import { beforeAll, expect, spyOn, test } from "bun:test";
import { type DispatchWritingBoxRow, dispatchWritingBox } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import {
  architectureTree,
  issueCollaborators,
  plannerAgent,
  searchResponse,
} from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { type BlockSpans, mapSpans } from "./block-spans";
import { MentionField, type MentionFieldChange } from "./MentionField";
import { standInExecCommand } from "./textarea-list-tab-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every key the field's own listener may take, and what the host saw of it. */
interface HostKeys {
  readonly fromField: string[];
  readonly fromWindow: string[];
}

/** What the field starts with, and where its edits go as the field names them. */
interface HostDraft {
  readonly body?: string;
  readonly changes?: MentionFieldChange[];
}

function Host({
  draft,
  keys,
  writing,
}: {
  draft: HostDraft;
  keys: HostKeys;
  writing: DispatchWritingBoxRow;
}): ReactNode {
  const [body, setBody] = useState(draft.body ?? "");
  return (
    <MentionField
      body={body}
      issueKey="CORE-1"
      label="Comment"
      onChange={(change) => {
        draft.changes?.push(change);
        setBody(change.body);
      }}
      onKeyDown={(event) => keys.fromField.push(event.key)}
      writing={writing}
    />
  );
}

function renderField(
  writing = dispatchWritingBox("conversation-composer", "comment"),
  draft: HostDraft = {}
) {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([plannerAgent()]);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([]);
  const getIssueCollaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue(
    // The issue has a person on it, whom the picker's People rows are read from.
    issueCollaborators({
      people: [{ kind: "user", last_at: null, login: "alice@example.com", reasons: ["assignee"] }],
    })
  );
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(architectureTree());
  const search = spyOn(api, "search").mockResolvedValue(searchResponse([]));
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
        <Host draft={draft} keys={keys} writing={writing} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    keys,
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

/** The planner session's row: the session's name is drawn in its role's row too, as the role's
 *  holder, so the row is found by its accessible name, which leads with the session's. */
const PLANNER_ROW = { name: /^Planner\b/ } as const;

// The keys an open picker owns never reach the host, whatever the host binds them to: the
// Inbox's hotkeys are on the window, an ask option's Enter is on the box itself.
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

// A key of an input method's composition is the input method's, open picker or not: the Enter
// that confirms a word takes no row, and the Escape that cancels it closes no list. Safari ends
// the composition before the Enter that confirms it, which carries the IME's key code 229 alone.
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

// Enter takes the row the arrows are on, and the pick replaces the trigger alone: the text
// around the caret is the reader's and stays.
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

// A box in the middle of a sentence: the pick lands where the trigger was and leaves the rest.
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

// A door never opens in a written link's words: a pick there would write a link inside a link.
// The caret moved back into a mention's words opens no list, and Enter keeps its ordinary
// meaning: the host is handed it, and the box types its line break.
test("the caret inside a written mention opens no list, and Enter is the host's", async () => {
  const user = userEvent.setup();
  const { keys, restore } = renderField();
  const mention = "[@Planner](dispatch://agent/planner-session)";

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(mention);
    // Back through the address and into the words: `[@Plan|ner](…)`.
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

// Enter is this box's newline key, so it alone continues a list. Shift+Enter at the end of a
// list item keeps its plain new line, with no marker.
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

// A door opens in a link's address on a trigger typed there, and its pick writes the address
// alone: the link around it already has its words, so a party is no mention there.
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

// A block whose words were cut and are pasted before the inner marker of a line of two markers,
// where the list's own command writes them in place of the paste, still comes back: the field
// records that command's edit as the paste it stands in for, which is what `mapSpans` puts a held
// block back for.
test("a block's words cut and pasted before the inner marker of a line of two markers keep the block", () => {
  const before = "Zed\n\n- Alpha\n- - Bravo";
  const changes: MentionFieldChange[] = [];
  const { restore } = renderField(undefined, { body: before, changes });
  const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
  const { restore: restoreCommand } = standInExecCommand(field);
  const beforeInput = (inputType: string, data?: string) =>
    field.dispatchEvent(
      new InputEvent("beforeinput", { bubbles: true, cancelable: true, data, inputType })
    );
  try {
    // The browser's cut of Zed's block, and then its paste of Zed before the inner marker.
    field.setSelectionRange(0, "Zed\n\n".length);
    beforeInput("deleteByCut");
    fireEvent.change(field, { target: { value: "- Alpha\n- - Bravo" } });
    field.setSelectionRange("- Alpha\n- ".length, "- Alpha\n- ".length);
    act(() => {
      beforeInput("insertFromPaste", "Zed");
    });
    expect(field.value).toBe("- Alpha\n- Zed\n  - Bravo");
    expect(changes.map((change) => change.inputType)).toEqual(["deleteByCut", "insertFromPaste"]);
    let spans: BlockSpans = {
      held: [],
      live: [
        { end: "Zed".length, id: "b1", start: 0 },
        { end: before.length, id: "b2", start: "Zed\n\n".length },
      ],
    };
    let value = before;
    for (const change of changes) {
      spans = mapSpans(spans, value, change.body, change.range, change.inputType);
      value = change.body;
    }
    expect(spans.held).toEqual([]);
    expect(spans.live).toContainEqual({
      end: "- Alpha\n- Zed".length,
      id: "b1",
      start: "- Alpha\n- ".length,
    });
  } finally {
    restoreCommand();
    restore();
  }
});
