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
import { pageComposer } from "../../theme/classes";
import * as readersPlace from "../doc/readers-place";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { type BlockSpans, mapSpans } from "./block-spans";
import { MentionField, type MentionFieldChange, type MentionFieldHandle } from "./MentionField";
import { COMMAND_ENGINES, standInExecCommand } from "./textarea-list-fixture";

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

/** A host that draws what the field hands it in a later commit: while `holding`, it keeps the
 *  latest write back, and draws it when the row calls `draw`. Its page has a second box, which a
 *  reader can press while the write is held. */
interface HeldWrites {
  draw?: () => void;
  holding: boolean;
}

function Host({
  draft,
  held,
  inline,
  keys,
  writing,
}: {
  draft: HostDraft;
  held?: HeldWrites;
  inline: boolean;
  keys: HostKeys;
  writing: DispatchWritingBoxRow;
}): ReactNode {
  const [body, setBody] = useState(draft.body ?? "");
  return (
    <>
      <MentionField
        body={body}
        inline={inline}
        issueKey="CORE-1"
        label="Comment"
        onChange={(change) => {
          draft.changes?.push(change);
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
  inline = false,
  draft: HostDraft = {},
  held?: HeldWrites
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
        <Host draft={draft} held={held} inline={inline} keys={keys} writing={writing} />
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

/** `spans`, the block spans of `before`, mapped through each change the host read (`mapSpans`). */
function spansThrough(
  spans: BlockSpans,
  before: string,
  changes: readonly MentionFieldChange[]
): BlockSpans {
  let mapped = spans;
  let value = before;
  for (const change of changes) {
    mapped = mapSpans(mapped, value, change.body, change.range, change.inputType);
    value = change.body;
  }
  return mapped;
}

/** The block spans of `before`, which holds Zed's block (`b1`), a blank line and then a list
 *  (`b2`), mapped through each change the host read (`spansThrough`). */
function spansAfter(before: string, changes: readonly MentionFieldChange[]): BlockSpans {
  const live = [
    { end: "Zed".length, id: "b1", start: 0 },
    { end: before.length, id: "b2", start: "Zed\n\n".length },
  ];
  return spansThrough({ held: [], live }, before, changes);
}

/** The prototype value setter, which bypasses React's tracker so it reads each native edit. */
function nativeValueSetter(): (this: HTMLTextAreaElement, value: string) => void {
  const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
  if (setValue === undefined) throw new Error("A textarea has no value setter to write with");
  return setValue;
}

/** Drops `data` at `at` of the box's text: the drop's `beforeinput`, which leaves the selection
 *  where it was, then, where no listener cancelled it, `data` written at `at` and selected, and
 *  the drop's `input`. */
function dropWords(field: HTMLTextAreaElement, data: string, at: number): void {
  const dropped = { bubbles: true, data, inputType: "insertFromDrop" };
  if (!field.dispatchEvent(new InputEvent("beforeinput", { ...dropped, cancelable: true }))) return;
  nativeValueSetter().call(field, field.value.slice(0, at) + data + field.value.slice(at));
  field.setSelectionRange(at, at + data.length);
  field.dispatchEvent(new InputEvent("input", dropped));
}

/** Moves `start`..`end` to `at` of the remaining text, with a drag deletion followed by a drop
 *  (`dropWords`), whose `beforeinput` leaves the selection at the source. */
function dragWords(field: HTMLTextAreaElement, start: number, end: number, at: number): void {
  const data = field.value.slice(start, end);
  const dragged = { bubbles: true, inputType: "deleteByDrag" };
  field.setSelectionRange(start, end);
  if (!field.dispatchEvent(new InputEvent("beforeinput", { ...dragged, cancelable: true }))) return;
  nativeValueSetter().call(field, field.value.slice(0, start) + field.value.slice(end));
  field.setSelectionRange(start, start);
  field.dispatchEvent(new InputEvent("input", dragged));
  dropWords(field, data, at);
}

// A block whose words were cut and are pasted before the inner marker of a line of two markers,
// where the list's own native edit writes them in place of the paste, still comes back: the
// paste's record names the change the edit makes, and a paste is what `mapSpans` puts a held
// block back for. Chromium's command fires no `beforeinput`, so the record stays the paste's own;
// WebKit's fires one, whose record keeps the paste's input type.
for (const engine of COMMAND_ENGINES) {
  test(`a block's words cut and pasted before the inner marker of a line of two markers keep the block in ${engine}`, async () => {
    const before = "Zed\n\n- Alpha\n- - Bravo";
    const changes: MentionFieldChange[] = [];
    const user = userEvent.setup();
    const { restore } = renderField(undefined, false, { body: before, changes });
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const { restore: restoreCommand } = standInExecCommand(field, engine);
    try {
      // The cut of Zed's block, and then the paste of Zed before the inner marker.
      await user.click(field);
      field.setSelectionRange(0, "Zed\n\n".length);
      await user.cut();
      expect(field.value).toBe("- Alpha\n- - Bravo");
      field.setSelectionRange("- Alpha\n- ".length, "- Alpha\n- ".length);
      await user.paste("Zed");
      expect(field.value).toBe("- Alpha\n- Zed\n  - Bravo");
      expect(changes.map((change) => change.inputType)).toEqual(["deleteByCut", "insertFromPaste"]);
      const spans = spansAfter(before, changes);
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
}

// The list command changes the dropped text before React reads the drop. The drop's input type
// must survive, and span mapping reads the change from the text diff. Where the command fires no
// `beforeinput`, as in Chromium, the record keeps the drop's own selection, which does not explain
// the change from the text before the drop. Where it fires one, as in WebKit, the command's range
// is one of the dropped text, which the host has not read, so the record carries no range.
for (const engine of COMMAND_ENGINES) {
  test(`a block's words dragged before the inner marker of a line of two markers keep the block in ${engine}`, async () => {
    const before = "Zed\n\n- Alpha\n- - Bravo";
    const changes: MentionFieldChange[] = [];
    const user = userEvent.setup();
    const { restore } = renderField(undefined, false, { body: before, changes });
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const { restore: restoreCommand } = standInExecCommand(field, engine);
    try {
      await user.click(field);
      act(() => dragWords(field, 0, "Zed".length, "\n\n- Alpha\n- ".length));
      expect(field.value).toBe("\n\n- Alpha\n- Zed\n  - Bravo");
      expect(changes.map((change) => change.inputType)).toEqual(["deleteByDrag", "insertFromDrop"]);
      expect(changes[1]?.range).toEqual(engine === "WebKit" ? undefined : { end: 0, start: 0 });
      const spans = spansAfter(before, changes);
      expect(spans.held).toEqual([]);
      expect(spans.live).toContainEqual({
        end: "\n\n- Alpha\n- Zed".length,
        id: "b1",
        start: "\n\n- Alpha\n- ".length,
      });
    } finally {
      restoreCommand();
      restore();
    }
  });
}

// A paste the browser makes no change for, as into a box at its maxLength, fires no `input` and
// leaves its record pending. The next edit of the app's own, an Undo's write-back here, reaches
// the host with the command's own input type in WebKit, which fires its `beforeinput`, and with
// none in Chromium, which fires none: never as the paste.
for (const engine of COMMAND_ENGINES) {
  test(`an Undo after a paste the browser made no change for reaches the host as no paste in ${engine}`, async () => {
    const changes: MentionFieldChange[] = [];
    const user = userEvent.setup();
    const { restore } = renderField(undefined, false, { body: "- One\n- Two", changes });
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const { restore: restoreCommand } = standInExecCommand(field, engine);
    try {
      await user.click(field);
      field.maxLength = "- One\n- Twoc".length;
      field.setSelectionRange(field.value.length, field.value.length);
      await user.keyboard("c");
      expect(field.value).toBe("- One\n- Twoc");
      const paste = { bubbles: true, cancelable: true, data: "x", inputType: "insertFromPaste" };
      act(() => {
        field.dispatchEvent(new InputEvent("beforeinput", paste));
      });
      await user.keyboard("{Control>}z{/Control}");
      expect(field.value).toBe("- One\n- Two");
      expect(changes.map((change) => change.inputType)).toEqual([
        "insertText",
        engine === "WebKit" ? "insertText" : undefined,
      ]);
    } finally {
      restoreCommand();
      restore();
    }
  });
}

// Words dropped at the start of a line of two markers, in a list a block follows, go on the outer
// item's line by the list's command, which changes the dropped text before React reads the drop.
// The drop's change names no range in either engine, so span mapping reads it from the text
// before the drop and the text after the command: the list's block grows over the dropped words
// and the inner marker's new line, and the block after the list moves with them.
for (const engine of COMMAND_ENGINES) {
  test(`words dropped at a line of two markers move the block after the list with them in ${engine}`, async () => {
    const before = "- One\n- - Bravo\n\nOk";
    const changes: MentionFieldChange[] = [];
    const user = userEvent.setup();
    const { restore } = renderField(undefined, false, { body: before, changes });
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const { restore: restoreCommand } = standInExecCommand(field, engine);
    try {
      await user.click(field);
      act(() => dropWords(field, "Hello world!", "- One\n".length));
      const after = "- One\n- Hello world!\n  - Bravo\n\nOk";
      expect(field.value).toBe(after);
      expect(changes.map((change) => change.inputType)).toEqual(["insertFromDrop"]);
      const live = [
        { end: "- One\n- - Bravo".length, id: "b1", start: 0 },
        { end: before.length, id: "b2", start: before.length - "Ok".length },
      ];
      expect(spansThrough({ held: [], live }, before, changes)).toEqual({
        held: [],
        live: [
          { end: "- One\n- Hello world!\n  - Bravo".length, id: "b1", start: 0 },
          { end: after.length, id: "b2", start: after.length - "Ok".length },
        ],
      });
    } finally {
      restoreCommand();
      restore();
    }
  });
}

// Blanks put alone before the inner marker of a line of two markers add nothing. List typing
// cancels a paste of them, so no input follows it, and takes a drop's out again once the browser
// has written them, so the box holds what React drew and React reports no change. The key after
// either carries its own input type, the command's in WebKit and none in Chromium, whose command
// fires no `beforeinput`, and never the paste's or the drop's, for which span mapping would put
// the cut block back into the list.
for (const engine of COMMAND_ENGINES) {
  for (const put of ["pasted", "dropped"] as const) {
    test(`blanks ${put} alone at a line of two markers leave the next key its own input type in ${engine}`, async () => {
      const before = "Zed\n\n- Alpha\n  - Zed\n  - Bravo\n- - Charlie";
      const changes: MentionFieldChange[] = [];
      const user = userEvent.setup();
      const { restore } = renderField(undefined, false, { body: before, changes });
      const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      const { restore: restoreCommand } = standInExecCommand(field, engine);
      try {
        await user.click(field);
        field.setSelectionRange(0, "Zed\n\n".length);
        await user.cut();
        const cut = "- Alpha\n  - Zed\n  - Bravo\n- - Charlie";
        const inner = cut.length - "- Charlie".length;
        if (put === "pasted") {
          field.setSelectionRange(inner, inner);
          await user.paste("  ");
        } else act(() => dropWords(field, "  ", inner));
        expect(field.value).toBe(cut);
        field.setSelectionRange("- Alpha\n".length, "- Alpha\n  - Zed\n  - Bravo".length);
        await user.keyboard("{Shift>}{Tab}{/Shift}");
        const after = "- Alpha\n- Zed\n- Bravo\n- - Charlie";
        expect(field.value).toBe(after);
        expect(changes.map((change) => change.inputType)).toEqual([
          "deleteByCut",
          engine === "WebKit" ? "insertText" : undefined,
        ]);
        expect(spansAfter(before, changes)).toEqual({
          held: [{ cut: "Zed\n\n", id: "b1", offset: 0, text: "Zed" }],
          live: [{ end: after.length, id: "b2", start: 0 }],
        });
      } finally {
        restoreCommand();
        restore();
      }
    });
  }
}

// Keys typed straight after a pick, with no wait between them, land right after the mention and
// in the order typed, though the host's write of the pick's text put the box's caret at the end.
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

// A reader who presses elsewhere before a host draws the pick's text in a later commit keeps the
// focus and the caret where the press put them once the host draws it.
test("a press elsewhere before the host draws the pick's text keeps the focus and the caret where the reader put them", async () => {
  const user = userEvent.setup();
  const held: HeldWrites = { holding: false };
  const { restore } = renderField(
    dispatchWritingBox("conversation-composer", "comment"),
    false,
    {},
    held
  );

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

// A reader who picks a mention in the middle of a draft and acts no more has the caret right after
// the mention, not at the end of the draft, where the host's write of the pick's text put it.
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

test("a growing inline field re-places an unchanged active option but same-height edits do not", async () => {
  const user = userEvent.setup();
  const placed = spyOn(readersPlace, "placeInView").mockImplementation(() => undefined);
  const host = renderField(dispatchWritingBox("margin-thread-reply", "comment"), true);
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    Object.defineProperty(field, "scrollHeight", {
      configurable: true,
      get: () => (field.value.length > 30 ? 78 : 26),
    });
    await user.click(field);
    await user.keyboard("@pl");
    await screen.findByRole("option", PLANNER_ROW);
    const active = screen.getByRole("option", { selected: true });
    expect(active).toHaveTextContent("Planner");
    expect(screen.getAllByRole("option").indexOf(active)).toBe(0);
    expect(field.style.height).toBe("26px");
    placed.mockClear();

    await user.keyboard("a");
    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(placed).not.toHaveBeenCalled();
    const content = screen.getAllByRole("option").map((row) => row.textContent);

    // Replace the draft in one input, leaving the open door's query and every row unchanged.
    field.setSelectionRange(0, field.value.length);
    await user.paste(`${"Already written words. ".repeat(4)}@pla`);
    expect(field.style.height).toBe("78px");
    expect(screen.getAllByRole("option").map((row) => row.textContent)).toEqual(content);
    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(screen.getAllByRole("option").indexOf(active)).toBe(0);
    expect(field).toHaveAttribute("aria-activedescendant", active.id);
    expect(placed).toHaveBeenCalledTimes(1);
    expect(placed).toHaveBeenLastCalledWith(active, { block: "nearest" });

    placed.mockClear();
    await user.keyboard("n");
    expect(field.style.height).toBe("78px");
    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(placed).not.toHaveBeenCalled();
  } finally {
    host.restore();
    placed.mockRestore();
  }
});

test("a same-height paste that adds or removes a party link re-places the active option once", async () => {
  const user = userEvent.setup();
  const placed = spyOn(readersPlace, "placeInView").mockImplementation(() => undefined);
  const host = renderField(dispatchWritingBox("margin-thread-reply", "comment"), true);
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    Object.defineProperty(field, "scrollHeight", { configurable: true, get: () => 26 });
    await user.click(field);
    await user.keyboard("@pla");
    await screen.findByRole("option", PLANNER_ROW);
    const active = screen.getByRole("option", { selected: true });
    const content = screen.getAllByRole("option").map((row) => row.textContent);
    expect(screen.queryByRole("list", { name: "Mention targets" })).toBeNull();
    expect(field.style.height).toBe("26px");
    placed.mockClear();

    // The chip row appears between the field and the list; the query, rows and height stay.
    field.setSelectionRange(0, field.value.length);
    await user.paste("[@Planner](dispatch://agent/planner-session) @pla");
    expect(screen.getByRole("list", { name: "Mention targets" })).toBeInTheDocument();
    expect(field.style.height).toBe("26px");
    expect(screen.getAllByRole("option").map((row) => row.textContent)).toEqual(content);
    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(placed).toHaveBeenCalledTimes(1);
    expect(placed).toHaveBeenLastCalledWith(active, { block: "nearest" });

    placed.mockClear();
    await user.keyboard("n");
    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(placed).not.toHaveBeenCalled();

    // Removing the only link takes the chip row away, which moves the list back up.
    field.setSelectionRange(0, field.value.length);
    await user.paste("@plan");
    expect(screen.queryByRole("list", { name: "Mention targets" })).toBeNull();
    expect(field.style.height).toBe("26px");
    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(placed).toHaveBeenCalledTimes(1);
    expect(placed).toHaveBeenLastCalledWith(active, { block: "nearest" });
  } finally {
    host.restore();
    placed.mockRestore();
  }
});

/** A look line's geometry: 26px lines, one character per 10px, and `scrollHeight` floored by the
 *  current box height, as in a browser. Each scroll-height read records the height it saw, so a
 *  row can distinguish a fit at the held height from one after a destructive reset to `auto`. */
function renderLookLine(body = "") {
  let width = 300;
  const readAtHeights: string[] = [];
  const size = (handle: MentionFieldHandle | null) => {
    const node = handle?.textarea();
    if (node === undefined || node === null) return;
    Object.defineProperties(node, {
      clientHeight: {
        configurable: true,
        get: () => Math.max(26, Number.parseFloat(node.style.height) || 0),
      },
      clientWidth: { configurable: true, get: () => width },
      scrollHeight: {
        configurable: true,
        get: () => {
          readAtHeights.push(node.style.height);
          const columns = Math.max(1, Math.floor(width / 10));
          const lines = node.value
            .split("\n")
            .reduce((count, line) => count + Math.max(1, Math.ceil(line.length / columns)), 0);
          return Math.max(26 * lines, node.clientHeight);
        },
      },
    });
  };
  const line = (text: string) => (
    <MemoryRouter>
      <MentionField
        body={text}
        fieldRef={size}
        label="Comment"
        look={pageComposer.field}
        onChange={() => undefined}
        writing={dispatchWritingBox("conversation-composer", "comment")}
      />
    </MemoryRouter>
  );
  const view = renderWithQueries(line(body));
  return {
    field: screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }),
    readAtHeights,
    rerender: (text: string) => view.rerender(line(text)),
    setWidth: (next: number) => {
      width = next;
    },
    unmount: view.unmount,
  };
}

test("a look line that still fits its minimum height is not reset while typing", () => {
  const line = renderLookLine();
  try {
    expect(line.field.style.height).toBe("26px");
    line.readAtHeights.length = 0;
    line.rerender("a");
    line.rerender("ab");
    line.rerender("a");
    expect(line.field.style.height).toBe("26px");
    expect(line.readAtHeights).toEqual(["26px", "26px", "26px"]);
  } finally {
    line.unmount();
  }
});

test("a look line grows up to 150px and shrinks after deletions and host writes", () => {
  const line = renderLookLine("x".repeat(120));
  try {
    expect(line.field.style.height).toBe("104px");
    line.rerender("x".repeat(300));
    expect(line.field.style.height).toBe("150px");
    line.rerender("x".repeat(60));
    expect(line.field.style.height).toBe("52px");

    // Equal-length replacement can remove line breaks, so length alone cannot decide a shrink.
    line.rerender("x\n".repeat(15));
    expect(line.field.style.height).toBe("150px");
    line.rerender("x".repeat(30));
    expect(line.field.style.height).toBe("26px");
    line.rerender("");
    expect(line.field.style.height).toBe("26px");
  } finally {
    line.unmount();
  }
});

test("a look line refits after width changes but ignores height-only observations", () => {
  const sizes = installResizeObserver();
  const line = renderLookLine("x".repeat(60));
  try {
    expect(line.field.style.height).toBe("52px");
    line.setWidth(100);
    sizes.resize(line.field);
    expect(line.field.style.height).toBe("150px");

    line.setWidth(600);
    sizes.resize(line.field);
    expect(line.field.style.height).toBe("26px");
    line.readAtHeights.length = 0;
    sizes.resize(line.field);
    expect(line.readAtHeights).toEqual([]);

    line.rerender("x".repeat(61));
    expect(line.field.style.height).toBe("52px");
  } finally {
    line.unmount();
    sizes.restore();
  }
});
