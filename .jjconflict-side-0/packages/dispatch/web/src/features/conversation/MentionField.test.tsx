import { beforeAll, expect, spyOn, test } from "bun:test";
import { type DispatchWritingBoxRow, dispatchWritingBox } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import {
  BELOW_VIEW_AT,
  COLUMN_PLACES,
  landingFrom,
  layOutColumn,
  watchMoves,
} from "../../__tests__/laid-out-rows";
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
import { MentionField, type MentionFieldHandle } from "./MentionField";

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

/** A host that draws what the field hands it in a later commit: while `holding`, it keeps the
 *  latest write back, and draws it when the row calls `draw`. Its page has a second box, which a
 *  reader can press while the write is held. */
interface HeldWrites {
  draw?: () => void;
  holding: boolean;
}

function Host({
  held,
  initialBody = "",
  inline,
  keys,
  writing,
}: {
  held?: HeldWrites;
  initialBody?: string;
  inline: boolean;
  keys: HostKeys;
  writing: DispatchWritingBoxRow;
}): ReactNode {
  const [body, setBody] = useState(initialBody);
  return (
    <>
      <MentionField
        body={body}
        inline={inline}
        issueKey="CORE-1"
        label="Comment"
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
  inline = false,
  held?: HeldWrites,
  initialBody = ""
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
        <Host held={held} initialBody={initialBody} inline={inline} keys={keys} writing={writing} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    container: view.container,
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

// In the Inbox's reading column the caret a pick owes the box takes the focus through the page's
// own record of its scrolls (`landWhole`): it brings the box into view where the reader scrolled it
// away and scrolls nothing where it stands in view, so the composer moves the column by no scroll
// of the engine's own.
test.each(COLUMN_PLACES)(
  "the caret a pick owes the box drawn %s takes the focus and stands in view, scrolling only where it was out of it",
  async (_place, at) => {
    const user = userEvent.setup({ delay: null });
    const { container, restore } = renderField();
    container.setAttribute("data-inbox-pane-scroller", "");
    const moves = watchMoves();
    try {
      const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      await user.click(field);
      await user.paste("Hello @");
      await screen.findByRole("option", PLANNER_ROW);
      const column = layOutColumn(container, at);
      try {
        await user.keyboard("{Enter}");
        expect(field.value).toBe("Hello [@Planner](dispatch://agent/planner-session)");
        expect(field).toHaveFocus();
        expect(column.landing(field)).toEqual(landingFrom(at));
        expect(moves.focused.filter(({ target }) => target === field).at(-1)?.options).toEqual({
          preventScroll: true,
        });
      } finally {
        column.restore();
      }
    } finally {
      moves.restore();
      restore();
    }
  }
);

// Outside the Inbox's reading column nothing reads the page's record of its scrolls, so the caret a
// pick owes the box takes the focus by the engine's own focus, asked with no options and with no
// scroll the page writes, and then stands right after the mention. happy-dom's focus scrolls
// nothing, so the box stays below the view.
test("outside the reading column the caret a pick owes the box takes the focus by the engine's own focus, writing no scroll", async () => {
  const user = userEvent.setup({ delay: null });
  const { container, restore } = renderField();
  const moves = watchMoves();
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("Hello @");
    await screen.findByRole("option", PLANNER_ROW);
    const column = layOutColumn(container, BELOW_VIEW_AT);
    try {
      const from = moves.focused.length;
      await user.keyboard("{Enter}");
      const drawn = "Hello [@Planner](dispatch://agent/planner-session)";
      expect(field.value).toBe(drawn);
      expect(field).toHaveFocus();
      expect([field.selectionStart, field.selectionEnd]).toEqual([drawn.length, drawn.length]);
      expect(
        moves.focused
          .slice(from)
          .filter(({ target }) => target === field)
          .map(({ options }) => options)
      ).toEqual([undefined]);
      expect(column.landing(field).scrolled).toBe(false);
    } finally {
      column.restore();
    }
  } finally {
    moves.restore();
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

// An inline box is fitted on each input. A fit that resets the box to `auto` before it reads
// `scrollHeight` lays the page out twice for the keystroke, once at that read and once after the
// box's height is put back, so a box back at its one line's height that the text still fits is
// read where it stands and written nothing. It still grows when the text wraps and shrinks when the
// text is taken back.
test("an inline field that still fits its one line is not reset while typing, and still grows and shrinks", async () => {
  const user = userEvent.setup();
  const host = renderField(dispatchWritingBox("margin-thread-reply", "comment"), true);
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    // A browser's geometry: 26px lines of 30 characters, and `scrollHeight` floored by the box's
    // own height. Each read records the height it saw.
    const readAtHeights: string[] = [];
    Object.defineProperties(field, {
      clientHeight: {
        configurable: true,
        get: () => Math.max(26, Number.parseFloat(field.style.height) || 0),
      },
      scrollHeight: {
        configurable: true,
        get: () => {
          readAtHeights.push(field.style.height);
          return Math.max(26 * Math.max(1, Math.ceil(field.value.length / 30)), field.clientHeight);
        },
      },
    });
    await user.click(field);
    await user.keyboard("a");
    expect(field.style.height).toBe("26px");
    readAtHeights.length = 0;
    await user.keyboard("bcd");
    expect(field.style.height).toBe("26px");
    expect(readAtHeights).toEqual(["26px", "26px", "26px"]);

    await user.keyboard("x".repeat(30));
    expect(field.style.height).toBe("52px");
    await user.keyboard("{Backspace}".repeat(30));
    expect(field.value).toBe("abcd");
    expect(field.style.height).toBe("26px");
  } finally {
    host.restore();
  }
});

// Typed text with nothing selected only lengthens what the box holds, and a box the text has
// grown past reads its whole height in `scrollHeight` where it stands. So a box of two or more
// lines grows on a keystroke without a reset to `auto`, which would lay the page out twice; a
// deletion or a replacement of selected text, which can shorten the text, still fits it from
// `auto`, so the box shrinks.
test("an inline field of two or more lines grows as typed without a reset, and shrinks on a deletion or a replacement", async () => {
  const user = userEvent.setup();
  const host = renderField(dispatchWritingBox("margin-thread-reply", "comment"), true);
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    // As in the row above: 26px lines of 30 characters, `scrollHeight` floored by the box's own
    // height, each read recording the height it saw.
    const readAtHeights: string[] = [];
    Object.defineProperties(field, {
      clientHeight: {
        configurable: true,
        get: () => Math.max(26, Number.parseFloat(field.style.height) || 0),
      },
      scrollHeight: {
        configurable: true,
        get: () => {
          readAtHeights.push(field.style.height);
          return Math.max(26 * Math.max(1, Math.ceil(field.value.length / 30)), field.clientHeight);
        },
      },
    });
    await user.click(field);
    await user.keyboard("x".repeat(35));
    expect(field.style.height).toBe("52px");
    readAtHeights.length = 0;
    await user.keyboard("efg");
    expect(field.style.height).toBe("52px");
    expect(readAtHeights).toEqual(["52px", "52px", "52px"]);
    await user.keyboard("y".repeat(25));
    expect(field.style.height).toBe("78px");
    expect(readAtHeights).not.toContain("auto");

    await user.keyboard("{Backspace}".repeat(33));
    expect(field.value).toHaveLength(30);
    expect(field.style.height).toBe("26px");
    await user.keyboard("z".repeat(40));
    expect(field.style.height).toBe("78px");
    field.setSelectionRange(0, field.value.length);
    await user.keyboard("q");
    expect(field.value).toBe("q");
    expect(field.style.height).toBe("26px");
  } finally {
    host.restore();
  }
});

/** Waits for the next animation frame, after the frame callbacks asked for before it. */
async function nextFrame(): Promise<void> {
  await act(async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => resolve());
    await promise;
  });
}

// A fit holds for the width it was measured at. A classic scrollbar takes width from the inside of
// the box while its text overflows it, before the fit grows it, and leaves the box's own width as
// it is: that key still grows the box from where it stands. A change of the box's own width fits
// it again from `auto`: met by the next key; reported by the size observer with no key, in the
// next frame, since a fit inside the observer's delivery would have the browser report an
// observer loop on the window; and on a window resize, in the frame it runs in.
test("an inline field refits when its own width changes, and grows where it stands when a scrollbar narrows it", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const host = renderField(dispatchWritingBox("margin-thread-reply", "comment"), true);
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    let width = 300;
    const readAtHeights: string[] = [];
    // 26px lines of one character per 10px of the box's width.
    const lines = () => Math.max(1, Math.ceil(field.value.length / Math.floor(width / 10)));
    const inner = () => Math.max(26, Number.parseFloat(field.style.height) || 0);
    Object.defineProperties(field, {
      clientHeight: { configurable: true, get: inner },
      clientWidth: { configurable: true, get: () => width - (26 * lines() > inner() ? 15 : 0) },
      offsetWidth: { configurable: true, get: () => width },
      scrollHeight: {
        configurable: true,
        get: () => {
          readAtHeights.push(field.style.height);
          return Math.max(26 * lines(), inner());
        },
      },
    });
    await user.click(field);
    await user.keyboard("x".repeat(30));
    expect(field.style.height).toBe("26px");
    readAtHeights.length = 0;
    await user.keyboard("x".repeat(5));
    expect(field.style.height).toBe("52px");
    expect(readAtHeights).not.toContain("auto");

    // Twice as wide, met by the next key: 36 characters take one line.
    width = 600;
    await user.keyboard("y");
    expect(field.style.height).toBe("26px");
    // Back to 300, reported by the observer with no key: two lines again, from the next frame.
    width = 300;
    sizes.resize(field);
    expect(field.style.height).toBe("26px");
    await nextFrame();
    expect(field.style.height).toBe("52px");
    // Twice as wide again on a window resize: one line, as the resize runs.
    width = 600;
    act(() => {
      window.dispatchEvent(new Event("resize"));
    });
    expect(field.style.height).toBe("26px");
  } finally {
    host.restore();
    sizes.restore();
  }
});

/** Gives every textarea, from its first layout, 26px lines of 30 characters with each line break
 *  starting a line, and `scrollHeight` floored by the box's height, as in a browser. Each
 *  scroll-height read records the height it saw. `restore` takes the geometry away. */
function lineGeometry(): { readAtHeights: string[]; restore: () => void } {
  const prototype = HTMLTextAreaElement.prototype;
  const before = {
    clientHeight: Object.getOwnPropertyDescriptor(prototype, "clientHeight"),
    scrollHeight: Object.getOwnPropertyDescriptor(prototype, "scrollHeight"),
  };
  const readAtHeights: string[] = [];
  Object.defineProperties(prototype, {
    clientHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26, Number.parseFloat(this.style.height) || 0);
      },
    },
    scrollHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        readAtHeights.push(this.style.height);
        const lines = this.value
          .split("\n")
          .reduce((count, line) => count + Math.max(1, Math.ceil(line.length / 30)), 0);
        return Math.max(26 * lines, this.clientHeight);
      },
    },
  });
  return {
    readAtHeights,
    restore: () => {
      for (const name of ["clientHeight", "scrollHeight"] as const) {
        const descriptor = before[name];
        if (descriptor === undefined) Reflect.deleteProperty(prototype, name);
        else Object.defineProperty(prototype, name, descriptor);
      }
    },
  };
}

test("the first key in an empty inline reply fits without resetting its height", async () => {
  const user = userEvent.setup();
  const geometry = lineGeometry();
  const host = renderField(dispatchWritingBox("margin-thread-reply", "comment"), true);
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    geometry.readAtHeights.length = 0;

    await user.keyboard("a");

    expect(field.value).toBe("a");
    expect(geometry.readAtHeights).toEqual(["26px"]);
  } finally {
    host.restore();
    geometry.restore();
  }
});

// Text only added can take more lines but never fewer. A replacement can take fewer though it
// makes the text longer - here line breaks under a selection, replaced by more characters - so it
// fits the box from `auto`, and the box shrinks.
test("an inline field shrinks when a paste over a selection lengthens its text but takes away its line breaks", async () => {
  const user = userEvent.setup();
  const geometry = lineGeometry();
  const host = renderField(
    dispatchWritingBox("margin-thread-reply", "comment"),
    true,
    undefined,
    "a\nb\nc\nd"
  );
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(field.style.height).toBe("104px");
    await user.click(field);
    field.setSelectionRange(1, 6);
    await user.paste("bbbbbb");
    expect(field.value).toBe("abbbbbbd");
    expect(field.style.height).toBe("26px");
  } finally {
    host.restore();
    geometry.restore();
  }
});

// A mention's pick replaces what was typed with the mention's link, which is longer: a
// replacement, not text only added, so the box is fitted from `auto`.
test("an inline field refits from auto when a mention's pick replaces what was typed", async () => {
  const user = userEvent.setup();
  const geometry = lineGeometry();
  const host = renderField(dispatchWritingBox("margin-thread-reply", "comment"), true);
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("Ask @");
    await screen.findByRole("option", PLANNER_ROW);
    geometry.readAtHeights.length = 0;
    await user.keyboard("{Enter}");
    await waitFor(() => expect(field.value).toContain("[@Planner](dispatch://agent/"));
    expect(geometry.readAtHeights).toContain("auto");
  } finally {
    host.restore();
    geometry.restore();
  }
});

// Below its cap a fitted box holds its whole text, so it hides its vertical overflow: a classic
// scrollbar, shown while new text overflows before the fit, would narrow the text and make the
// reading count lines the box does not need. At its cap the box scrolls.
test("a fitted box hides its vertical overflow below its cap and scrolls at it", async () => {
  const user = userEvent.setup();
  const line = renderLookLine("x".repeat(45));
  try {
    expect([line.field.style.height, line.field.style.overflowY]).toEqual(["52px", "hidden"]);
    line.rerender("x".repeat(300));
    expect([line.field.style.height, line.field.style.overflowY]).toEqual(["150px", ""]);
    line.rerender("x".repeat(45));
    expect([line.field.style.height, line.field.style.overflowY]).toEqual(["52px", "hidden"]);
  } finally {
    line.unmount();
  }
  const geometry = lineGeometry();
  const host = renderField(dispatchWritingBox("margin-thread-reply", "comment"), true);
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.keyboard("x".repeat(35));
    expect([field.style.height, field.style.overflowY]).toEqual(["52px", "hidden"]);
  } finally {
    host.restore();
    geometry.restore();
  }
});

// A draft the box is drawn with - one kept from before a reload, which the host hands it as it
// mounts - is fitted as the box mounts, so its second line is not cut off until the next key. The
// geometry is on the prototype, as a browser's is, so it holds from the box's first layout.
test("an inline field is fitted to a draft it mounts with, and grows and shrinks from there as typed", async () => {
  const user = userEvent.setup();
  const prototype = HTMLTextAreaElement.prototype;
  const before = {
    clientHeight: Object.getOwnPropertyDescriptor(prototype, "clientHeight"),
    scrollHeight: Object.getOwnPropertyDescriptor(prototype, "scrollHeight"),
  };
  Object.defineProperties(prototype, {
    clientHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26, Number.parseFloat(this.style.height) || 0);
      },
    },
    scrollHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26 * Math.max(1, Math.ceil(this.value.length / 30)), this.clientHeight);
      },
    },
  });
  const draft = "x".repeat(45);
  const host = renderField(
    dispatchWritingBox("margin-thread-reply", "comment"),
    true,
    undefined,
    draft
  );
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(field.value).toBe(draft);
    expect(field.style.height).toBe("52px");
    await user.click(field);
    field.setSelectionRange(draft.length, draft.length);
    await user.keyboard("{Backspace}".repeat(20));
    expect(field.value).toBe("x".repeat(25));
    expect(field.style.height).toBe("26px");
    await user.keyboard("y".repeat(40));
    expect(field.style.height).toBe("78px");
  } finally {
    host.restore();
    for (const name of ["clientHeight", "scrollHeight"] as const) {
      const descriptor = before[name];
      if (descriptor === undefined) Reflect.deleteProperty(prototype, name);
      else Object.defineProperty(prototype, name, descriptor);
    }
  }
});

/** Gives every textarea a 1px top and bottom border in a border-box, as the app's stylesheet
 *  does, until the returned function takes it away. */
function borderTextareas(): () => void {
  const sheet = document.createElement("style");
  sheet.textContent =
    "textarea { box-sizing: border-box; border-top: 1px solid black; border-bottom: 1px solid black; }";
  document.head.append(sheet);
  return () => sheet.remove();
}

// `scrollHeight` and `clientHeight` measure the box's padding box, and a border-box box's height
// holds its borders too. So a fitted box is given its text's height and its borders: its inner
// height is then its text's, and it never scrolls, whether the text was typed, pasted or restored.
test("a fitted inline field holds its borders, so it never scrolls, as restored, typed, pasted and deleted", async () => {
  const user = userEvent.setup();
  const unborder = borderTextareas();
  const prototype = HTMLTextAreaElement.prototype;
  const before = {
    clientHeight: Object.getOwnPropertyDescriptor(prototype, "clientHeight"),
    scrollHeight: Object.getOwnPropertyDescriptor(prototype, "scrollHeight"),
  };
  // 26px lines of 30 characters inside a 1px top and bottom border; `scrollHeight` floored by the
  // inner height, as in a browser.
  Object.defineProperties(prototype, {
    clientHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26, (Number.parseFloat(this.style.height) || 0) - 2);
      },
    },
    scrollHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26 * Math.max(1, Math.ceil(this.value.length / 30)), this.clientHeight);
      },
    },
  });
  const host = renderField(
    dispatchWritingBox("margin-thread-reply", "comment"),
    true,
    undefined,
    "x".repeat(45)
  );
  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    const fits = () => [field.style.height, field.scrollHeight - field.clientHeight];
    expect(fits()).toEqual(["54px", 0]);
    await user.click(field);
    field.setSelectionRange(field.value.length, field.value.length);
    await user.keyboard("y".repeat(30));
    expect(fits()).toEqual(["80px", 0]);
    await user.paste("z".repeat(30));
    expect(fits()).toEqual(["106px", 0]);
    await user.keyboard("{Backspace}".repeat(80));
    expect(field.value).toBe("x".repeat(25));
    expect(fits()).toEqual(["28px", 0]);
  } finally {
    host.restore();
    unborder();
    for (const name of ["clientHeight", "scrollHeight"] as const) {
      const descriptor = before[name];
      if (descriptor === undefined) Reflect.deleteProperty(prototype, name);
      else Object.defineProperty(prototype, name, descriptor);
    }
  }
});

/** A look line's geometry: 26px lines, one character per 10px (per `10 * face` px once
 *  `setFace` draws the text wider), `border` px of border above and below inside its height, and
 *  `scrollHeight` floored by the inner height, as in a browser. Each scroll-height read records
 *  the height it saw, so a row can distinguish a fit at the held height from one after a
 *  destructive reset to `auto`. */
function renderLookLine(body = "", border = 0) {
  let width = 300;
  let face = 1;
  const readAtHeights: string[] = [];
  const size = (handle: MentionFieldHandle | null) => {
    const node = handle?.textarea();
    if (node === undefined || node === null) return;
    Object.defineProperties(node, {
      clientHeight: {
        configurable: true,
        get: () => Math.max(26, (Number.parseFloat(node.style.height) || 0) - 2 * border),
      },
      clientWidth: { configurable: true, get: () => width },
      offsetWidth: { configurable: true, get: () => width },
      scrollHeight: {
        configurable: true,
        get: () => {
          readAtHeights.push(node.style.height);
          const columns = Math.max(1, Math.floor(width / (10 * face)));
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
    field: within(view.container).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }),
    readAtHeights,
    rerender: (text: string) => view.rerender(line(text)),
    setFace: (next: number) => {
      face = next;
    },
    setWidth: (next: number) => {
      width = next;
    },
    unmount: view.unmount,
  };
}

/** A stand-in for `document.fonts`, whose `loadingdone` a row fires by hand. */
function stubFonts(): { fonts: EventTarget; restore: () => void } {
  const fonts = new EventTarget();
  Object.defineProperty(document, "fonts", { configurable: true, value: fonts });
  return { fonts, restore: () => Reflect.deleteProperty(document, "fonts") };
}

// The page's typeface arrives after the first frame and draws the same text wider, with no change
// of the box's width for the width observer to see: a box fitted in the fallback face can then
// need one more line, which its hidden overflow would cut off. So each fitted box is fitted again
// on the document's `loadingdone`, the inline box and the box in a host's look alike.
test("a fitted box is fitted again when the page's typeface arrives, inline and in a host's look", () => {
  const { fonts, restore } = stubFonts();
  const prototype = HTMLTextAreaElement.prototype;
  const before = {
    clientHeight: Object.getOwnPropertyDescriptor(prototype, "clientHeight"),
    scrollHeight: Object.getOwnPropertyDescriptor(prototype, "scrollHeight"),
  };
  // 26px lines of `perLine` characters: 30 in the fallback face, 25 once the typeface arrives.
  let perLine = 30;
  Object.defineProperties(prototype, {
    clientHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        return Math.max(26, Number.parseFloat(this.style.height) || 0);
      },
    },
    scrollHeight: {
      configurable: true,
      get(this: HTMLTextAreaElement) {
        const lines = Math.max(1, Math.ceil(this.value.length / perLine));
        return Math.max(26 * lines, this.clientHeight);
      },
    },
  });
  try {
    const host = renderField(
      dispatchWritingBox("margin-thread-reply", "comment"),
      true,
      undefined,
      "x".repeat(55)
    );
    try {
      const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      expect(field.style.height).toBe("52px");
      perLine = 25;
      act(() => {
        fonts.dispatchEvent(new Event("loadingdone"));
      });
      expect([field.style.height, field.scrollHeight - field.clientHeight]).toEqual(["78px", 0]);
    } finally {
      host.restore();
    }

    const line = renderLookLine("x".repeat(55));
    try {
      expect(line.field.style.height).toBe("52px");
      line.setFace(1.2);
      act(() => {
        fonts.dispatchEvent(new Event("loadingdone"));
      });
      expect(line.field.style.height).toBe("78px");
    } finally {
      line.unmount();
    }
  } finally {
    restore();
    for (const name of ["clientHeight", "scrollHeight"] as const) {
      const descriptor = before[name];
      if (descriptor === undefined) Reflect.deleteProperty(prototype, name);
      else Object.defineProperty(prototype, name, descriptor);
    }
  }
});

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

// As the inline box: a look line given its text's height and its borders never scrolls, up to its
// cap.
test("a fitted look line holds its borders, so it never scrolls under its cap", () => {
  const unborder = borderTextareas();
  const line = renderLookLine("x".repeat(45), 1);
  try {
    const fits = () => [line.field.style.height, line.field.scrollHeight - line.field.clientHeight];
    expect(fits()).toEqual(["54px", 0]);
    line.rerender("x".repeat(61));
    expect(fits()).toEqual(["80px", 0]);
    line.rerender("x".repeat(20));
    expect(fits()).toEqual(["28px", 0]);
  } finally {
    line.unmount();
    unborder();
  }
});

// As the inline box: text only added to a look line of two or more lines grows it from where it
// stands, and a deletion still fits it from `auto`, so it shrinks.
test("a look line of two or more lines grows as typed without a reset, and still shrinks on a deletion", () => {
  const line = renderLookLine("x".repeat(45));
  try {
    expect(line.field.style.height).toBe("52px");
    line.readAtHeights.length = 0;
    line.rerender("x".repeat(46));
    line.rerender("x".repeat(61));
    expect(line.field.style.height).toBe("78px");
    expect(line.readAtHeights).toEqual(["52px", "52px"]);
    line.rerender("x".repeat(40));
    expect(line.field.style.height).toBe("52px");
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

test("a look line refits in the next frame after width changes but ignores height-only observations", async () => {
  const sizes = installResizeObserver();
  const line = renderLookLine("x".repeat(60));
  try {
    expect(line.field.style.height).toBe("52px");
    line.setWidth(100);
    sizes.resize(line.field);
    expect(line.field.style.height).toBe("52px");
    await nextFrame();
    expect(line.field.style.height).toBe("150px");

    line.setWidth(600);
    sizes.resize(line.field);
    await nextFrame();
    expect(line.field.style.height).toBe("26px");
    line.readAtHeights.length = 0;
    sizes.resize(line.field);
    await nextFrame();
    expect(line.readAtHeights).toEqual([]);

    line.rerender("x".repeat(61));
    expect(line.field.style.height).toBe("52px");
  } finally {
    line.unmount();
    sizes.restore();
  }
});

// A box taken down after its width change was seen, before the frame that fits it, is not fitted
// in that frame: the frame holds no box that has left the page.
test("a box unmounted before the frame that would fit it is not fitted", async () => {
  const sizes = installResizeObserver();
  const line = renderLookLine("x".repeat(60));
  try {
    expect(line.field.style.height).toBe("52px");
    line.setWidth(100);
    sizes.resize(line.field);
    line.unmount();
    line.readAtHeights.length = 0;
    await nextFrame();
    expect([line.field.style.height, line.readAtHeights]).toEqual(["52px", []]);
  } finally {
    sizes.restore();
  }
});

// Every fitted box on the page shares one window `resize` listener and one `loadingdone`
// listener. A resize reads the width of every box before the first fit writes a height, so the
// page is laid out once for the reading rather than once per box, and the last box taken down
// takes both listeners off.
test("fitted boxes share one resize and one loadingdone listener, read every width before fitting on a resize, and the last box takes the listeners off", () => {
  const { fonts, restore } = stubFonts();
  const windowAdds = spyOn(window, "addEventListener");
  const windowRemoves = spyOn(window, "removeEventListener");
  const fontAdds = spyOn(fonts, "addEventListener");
  const fontRemoves = spyOn(fonts, "removeEventListener");
  const calls = (spy: { mock: { calls: unknown[][] } }, type: string) =>
    spy.mock.calls.filter(([name]) => name === type).length;
  const first = renderLookLine("x".repeat(60));
  const second = renderLookLine("x".repeat(60));
  try {
    expect([calls(windowAdds, "resize"), calls(fontAdds, "loadingdone")]).toEqual([1, 1]);

    // Each box's width and fit, in the order the resize reads them.
    const order: string[] = [];
    for (const [name, line] of [
      ["first", first],
      ["second", second],
    ] as const) {
      for (const property of ["offsetWidth", "scrollHeight"] as const) {
        const own = Object.getOwnPropertyDescriptor(line.field, property);
        Object.defineProperty(line.field, property, {
          configurable: true,
          get: () => {
            order.push(`${name} ${property}`);
            return own?.get?.call(line.field);
          },
        });
      }
      line.setWidth(100);
    }
    act(() => {
      window.dispatchEvent(new Event("resize"));
    });
    expect([first.field.style.height, second.field.style.height]).toEqual(["150px", "150px"]);
    expect(order.slice(0, 2)).toEqual(["first offsetWidth", "second offsetWidth"]);
    expect(order.slice(2).every((read) => read.endsWith("scrollHeight"))).toBe(true);

    first.unmount();
    expect([calls(windowRemoves, "resize"), calls(fontRemoves, "loadingdone")]).toEqual([0, 0]);
    second.unmount();
    expect([calls(windowRemoves, "resize"), calls(fontRemoves, "loadingdone")]).toEqual([1, 1]);
  } finally {
    windowAdds.mockRestore();
    windowRemoves.mockRestore();
    restore();
  }
});
