import { expect, mock, test } from "bun:test";
import {
  Combobox,
  type ComboboxActions,
  ComboboxChip,
  ComboboxChipRemove,
  ComboboxChips,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  ComboboxPopup,
  ComboboxStatus,
  ComboboxTextarea,
  type ComboboxTextareaProps,
  ComboboxTrigger,
} from "@legion/design/components/Combobox";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { act, render, screen } from "@testing-library/react";
import { createRef, type RefObject, useState } from "react";

const OPTIONS = ["Alpha", "Alpine", "Bravo", "Charlie"];

function Choices() {
  return (
    <ComboboxPopup data-testid="choices">
      <ComboboxList>
        {(item: string) => (
          <ComboboxItem key={item} value={item}>
            {item}
          </ComboboxItem>
        )}
      </ComboboxList>
      <ComboboxEmpty>No matches</ComboboxEmpty>
      <ComboboxStatus>Available choices</ComboboxStatus>
    </ComboboxPopup>
  );
}

function Single({
  defaultValue,
  onValueChange = () => {},
}: {
  defaultValue?: string;
  onValueChange?: (value: string | null) => void;
}) {
  return (
    <>
      <Combobox items={OPTIONS} defaultValue={defaultValue} onValueChange={onValueChange}>
        <ComboboxInput aria-label="Assignee" />
        <ComboboxTrigger aria-label="Show assignees">Open</ComboboxTrigger>
        <Choices />
      </Combobox>
      <button type="button">After combobox</button>
    </>
  );
}

function expectActive(input: HTMLElement, label: string) {
  const option = screen.getByRole("option", { name: label });
  expect(option).toHaveAttribute("data-highlighted");
  expect(input).toHaveAttribute("aria-activedescendant", option.id);
  expect(input).toHaveFocus();
}

test("typing filters, arrows move virtual focus, and Enter selects in single mode", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onValueChange = mock();
    const view = render(<Single onValueChange={onValueChange} />);
    try {
      const input = screen.getByRole("combobox", { name: "Assignee" });
      await user.type(input, "Al");
      await tick(0);
      expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual([
        "Alpha",
        "Alpine",
      ]);
      expect(screen.getByTestId("choices")).toHaveAttribute("data-anchored-panel", "");
      expect(screen.getByTestId("choices")).toHaveClass("z-popup");
      await user.keyboard("{ArrowDown}");
      expectActive(input, "Alpha");
      await user.keyboard("{ArrowDown}");
      expectActive(input, "Alpine");
      await user.keyboard("{ArrowUp}");
      expectActive(input, "Alpha");
      await user.keyboard("{Enter}");
      await tick(0);
      expect(onValueChange).toHaveBeenCalledWith("Alpha", expect.anything());
      expect(input).toHaveValue("Alpha");
      expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
      expect(input).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

for (const key of ["Escape", "Tab"] as const) {
  test(`${key} closes single mode without changing the selected value`, () =>
    onFakeClock(async () => {
      const user = userOnFakeClock();
      const onValueChange = mock();
      const view = render(<Single defaultValue="Bravo" onValueChange={onValueChange} />);
      try {
        const input = screen.getByRole("combobox", { name: "Assignee" });
        await user.click(input);
        await tick(0);
        expect(screen.getByRole("listbox")).toBeInTheDocument();
        await user.keyboard(`{ArrowDown}{${key}}`);
        await tick(0);
        expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
        expect(input).toHaveValue("Bravo");
        expect(onValueChange).not.toHaveBeenCalled();
      } finally {
        view.unmount();
      }
    }));
}

test("Home and End edit the single-line input rather than navigating the list", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Single />);
    try {
      const input = screen.getByRole<HTMLInputElement>("combobox", { name: "Assignee" });
      await user.type(input, "Al");
      await user.keyboard("{ArrowDown}");
      expectActive(input, "Alpha");
      await user.keyboard("{Home}");
      expect(input.selectionStart).toBe(0);
      expectActive(input, "Alpha");
      await user.keyboard("{End}");
      expect(input.selectionStart).toBe(2);
      expectActive(input, "Alpha");
    } finally {
      view.unmount();
    }
  }));

test("empty results are announced without an active option", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Single />);
    try {
      const input = screen.getByRole("combobox", { name: "Assignee" });
      await user.type(input, "no match");
      await tick(0);
      expect(screen.getByText("No matches")).toBeInTheDocument();
      expect(screen.queryByRole("option")).not.toBeInTheDocument();
      expect(input).not.toHaveAttribute("aria-activedescendant");
    } finally {
      view.unmount();
    }
  }));

test("multiple selections and chip removal update the controlled array", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onValueChange = mock();
    function Multiple() {
      const [value, setValue] = useState<string[]>([]);
      return (
        <Combobox<string, true>
          multiple
          items={OPTIONS}
          value={value}
          onValueChange={(next, details) => {
            onValueChange(next, details);
            setValue(next);
          }}
        >
          <ComboboxChips>
            {value.map((item) => (
              <ComboboxChip key={item}>
                {item}
                <ComboboxChipRemove aria-label={`Remove ${item}`}>Remove</ComboboxChipRemove>
              </ComboboxChip>
            ))}
            <ComboboxInput aria-label="Assignees" />
          </ComboboxChips>
          <Choices />
        </Combobox>
      );
    }
    const view = render(<Multiple />);
    try {
      await user.click(screen.getByRole("combobox", { name: "Assignees" }));
      await tick(0);
      await user.click(screen.getByRole("option", { name: "Alpha" }));
      await user.click(screen.getByRole("option", { name: "Bravo" }));
      expect(onValueChange.mock.calls.map(([value]) => value)).toEqual([
        ["Alpha"],
        ["Alpha", "Bravo"],
      ]);
      expect(screen.getByRole("button", { name: "Remove Alpha" })).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Remove Alpha" }));
      expect(onValueChange.mock.calls.at(-1)?.[0]).toEqual(["Bravo"]);
      expect(screen.queryByRole("button", { name: "Remove Alpha" })).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Remove Bravo" })).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

function TextareaExample({
  textareaRef,
  onKeyDown,
  onValueChange = () => {},
  onOpenChange = () => {},
  defaultInputValue,
}: {
  textareaRef?: RefObject<HTMLTextAreaElement | null>;
  onKeyDown?: ComboboxTextareaProps["onKeyDown"];
  onValueChange?: (value: string | null) => void;
  onOpenChange?: (open: boolean) => void;
  defaultInputValue?: string;
}) {
  return (
    <form aria-label="Composer">
      <Combobox
        items={OPTIONS}
        defaultOpen
        defaultInputValue={defaultInputValue}
        filter={null}
        onValueChange={onValueChange}
        onOpenChange={onOpenChange}
      >
        <ComboboxTextarea ref={textareaRef} aria-label="Message" onKeyDown={onKeyDown} />
        <Choices />
      </Combobox>
    </form>
  );
}

test("public textarea rendering keeps its genuine ref and virtual focus", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const ref = createRef<HTMLTextAreaElement>();
    const view = render(<TextareaExample textareaRef={ref} />);
    try {
      await tick(0);
      const textarea = screen.getByLabelText("Message");
      expect(textarea).toBeInstanceOf(HTMLTextAreaElement);
      expect<HTMLElement | null>(ref.current).toBe(textarea);
      expect(textarea).not.toHaveAttribute("type");
      await user.click(textarea);
      await user.keyboard("{ArrowDown}");
      expectActive(textarea, "Alpha");
      await user.keyboard("{ArrowDown}");
      expectActive(textarea, "Alpine");
      await user.keyboard("{ArrowUp}");
      expectActive(textarea, "Alpha");
    } finally {
      view.unmount();
    }
    expect(ref.current).toBeNull();
  }));

for (const key of ["Home", "End"] as const) {
  test(`textarea ${key} skips Base UI without preventing native caret movement`, () =>
    onFakeClock(async () => {
      const skipped = mock();
      const ref = createRef<HTMLTextAreaElement>();
      const view = render(
        <TextareaExample
          textareaRef={ref}
          defaultInputValue={"first\nsecond"}
          onKeyDown={(event) => {
            const preventBaseUIHandler = event.preventBaseUIHandler;
            event.preventBaseUIHandler = () => {
              skipped();
              preventBaseUIHandler();
            };
          }}
        />
      );
      try {
        await tick(0);
        const textarea = ref.current;
        if (!textarea) throw new Error("Textarea ref was not attached");
        act(() => {
          textarea.focus();
          textarea.setSelectionRange(8, 8);
        });
        const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
        act(() => {
          textarea.dispatchEvent(event);
        });
        expect(skipped).toHaveBeenCalledTimes(1);
        expect(event.defaultPrevented).toBe(false);
        // happy-dom has no native caret default action; the component must not jump to 0 or length.
        expect(textarea.selectionStart).toBe(8);
        expect(textarea).toHaveFocus();
      } finally {
        view.unmount();
      }
    }));
}

test("native textarea Escape closes before the composer's listener, then falls through while closed", () =>
  onFakeClock(async () => {
    const onOpenChange = mock();
    const onValueChange = mock();
    const outerEscape = mock();
    const view = render(
      <TextareaExample
        onOpenChange={onOpenChange}
        onValueChange={onValueChange}
        defaultInputValue="draft"
      />
    );
    const form = screen.getByRole("form", { name: "Composer" });
    const listener = (event: Event) => {
      if (event instanceof KeyboardEvent && event.key === "Escape") outerEscape();
    };
    form.addEventListener("keydown", listener);
    try {
      await tick(0);
      const textarea = screen.getByLabelText<HTMLTextAreaElement>("Message");
      act(() => textarea.focus());
      const openEscape = new KeyboardEvent("keydown", {
        key: "Escape",
        bubbles: true,
        cancelable: true,
      });
      act(() => {
        textarea.dispatchEvent(openEscape);
      });
      await tick(0);
      expect(onOpenChange).toHaveBeenCalledWith(false, expect.anything());
      expect(openEscape.defaultPrevented).toBe(true);
      expect(outerEscape).not.toHaveBeenCalled();
      expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
      const closedValue = textarea.value;
      const closedEscape = new KeyboardEvent("keydown", {
        key: "Escape",
        bubbles: true,
        cancelable: true,
      });
      act(() => {
        textarea.dispatchEvent(closedEscape);
      });
      expect(outerEscape).toHaveBeenCalledTimes(1);
      expect(closedEscape.defaultPrevented).toBe(false);
      expect(textarea).toHaveValue(closedValue);
      expect(onValueChange).not.toHaveBeenCalled();
      expect(textarea).toHaveFocus();
    } finally {
      form.removeEventListener("keydown", listener);
      view.unmount();
    }
  }));

for (const modifiers of [
  { shiftKey: true },
  { ctrlKey: true },
  { metaKey: true },
  { isComposing: true },
]) {
  test(`textarea Enter leaves ${Object.keys(modifiers)[0]} to its host`, () =>
    onFakeClock(async () => {
      const user = userOnFakeClock();
      const onValueChange = mock();
      const view = render(<TextareaExample onValueChange={onValueChange} />);
      try {
        await tick(0);
        const textarea = screen.getByLabelText("Message");
        await user.click(textarea);
        await user.keyboard("{ArrowDown}");
        expectActive(textarea, "Alpha");
        const event = new KeyboardEvent("keydown", {
          key: "Enter",
          bubbles: true,
          cancelable: true,
          ...modifiers,
        });
        act(() => {
          textarea.dispatchEvent(event);
        });
        expect(event.defaultPrevented).toBe(false);
        expect(onValueChange).not.toHaveBeenCalled();
        expect(screen.getByRole("listbox")).toBeInTheDocument();
        expect(textarea).toHaveFocus();
      } finally {
        view.unmount();
      }
    }));
}

type Result = { id: string; label: string };
const RESULTS: Result[] = [
  { id: "a", label: "Alpha" },
  { id: "b", label: "Bravo" },
  { id: "c", label: "Charlie" },
];

function Remote({
  editor,
  actionsRef,
  results = RESULTS,
  query = "same query",
  open,
  loopFocus = true,
  onValueChange = () => {},
  onItemHighlighted = () => {},
}: {
  editor: HTMLElement;
  actionsRef: RefObject<ComboboxActions | null>;
  results?: Result[];
  open?: boolean;
  query?: string;
  loopFocus?: boolean;
  onValueChange?: (value: Result | null) => void;
  onItemHighlighted?: (
    value: Result | undefined,
    details: { index: number; reason: string }
  ) => void;
}) {
  return (
    <Combobox<Result>
      externalInputElement={editor}
      actionsRef={actionsRef}
      items={results}
      filteredItems={results}
      inputValue={query}
      open={open}
      defaultOpen
      loopFocus={loopFocus}
      itemToStringLabel={(item) => item.label}
      isItemEqualToValue={(left, right) => left.id === right.id}
      onValueChange={onValueChange}
      onItemHighlighted={onItemHighlighted}
    >
      <ComboboxPopup>
        <ComboboxList>
          {(item: Result) => (
            <ComboboxItem key={item.id} value={item}>
              {item.label}
            </ComboboxItem>
          )}
        </ComboboxList>
      </ComboboxPopup>
    </Combobox>
  );
}

function makeEditor() {
  const editor = document.createElement("div");
  editor.contentEditable = "true";
  editor.tabIndex = 0;
  editor.setAttribute("role", "textbox");
  editor.setAttribute("aria-label", "Document");
  editor.textContent = "Editor-owned text";
  // An editor is not an input. Fail if attachment tries to use input-only value semantics.
  Object.defineProperty(editor, "value", {
    get() {
      throw new Error("Read .value on contenteditable");
    },
  });
  document.body.append(editor);
  act(() => editor.focus());
  return editor;
}

function externalKey(actionsRef: RefObject<ComboboxActions | null>, key: string, modifiers = {}) {
  let handled: boolean | undefined;
  act(() => {
    handled = actionsRef.current?.dispatchExternalKeyDown?.({ key, ...modifiers });
  });
  return handled;
}

test("external editor keeps focus and ARIA while public actions navigate, select, and close", () =>
  onFakeClock(async () => {
    const editor = makeEditor();
    const actionsRef = createRef<ComboboxActions>();
    const onValueChange = mock();
    const view = render(
      <Remote editor={editor} actionsRef={actionsRef} onValueChange={onValueChange} />
    );
    try {
      await tick(0);
      expect(editor).toHaveFocus();
      expect(editor).toHaveAttribute("role", "combobox");
      expect(editor).toHaveAttribute("aria-expanded", "true");
      expect(editor).toHaveAttribute("aria-controls", screen.getByRole("listbox").id);
      expect(externalKey(actionsRef, "Home")).toBe(true);
      expectActive(editor, "Alpha");
      expect(externalKey(actionsRef, "ArrowDown")).toBe(true);
      expectActive(editor, "Bravo");
      expect(externalKey(actionsRef, "ArrowUp")).toBe(true);
      expectActive(editor, "Alpha");
      expect(externalKey(actionsRef, "Enter")).toBe(true);
      await tick(0);
      expect(onValueChange).toHaveBeenCalledWith(RESULTS[0], expect.anything());
      expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
      expect(editor).toHaveAttribute("role", "textbox");
      expect(editor).not.toHaveAttribute("aria-expanded");
      expect(editor).not.toHaveAttribute("aria-controls");
      expect(editor).not.toHaveAttribute("aria-activedescendant");
      expect(editor).toHaveFocus();
      expect(editor).toHaveTextContent("Editor-owned text");
      expect(externalKey(actionsRef, "ArrowDown")).toBe(false);
    } finally {
      view.unmount();
      editor.remove();
    }
  }));

test("external Escape closes and unrelated, modified, and composing keys fall through", () =>
  onFakeClock(async () => {
    const editor = makeEditor();
    const actionsRef = createRef<ComboboxActions>();
    const view = render(<Remote editor={editor} actionsRef={actionsRef} />);
    try {
      await tick(0);
      expect(externalKey(actionsRef, "ArrowDown")).toBe(true);
      expect(externalKey(actionsRef, "ArrowLeft")).toBe(false);
      expect(externalKey(actionsRef, "Enter", { shiftKey: true })).toBe(false);
      expect(externalKey(actionsRef, "Enter", { ctrlKey: true })).toBe(false);
      expect(externalKey(actionsRef, "Enter", { metaKey: true })).toBe(false);
      expect(externalKey(actionsRef, "Enter", { isComposing: true })).toBe(false);
      const preventDefault = mock();
      const stopPropagation = mock();
      let handled: boolean | undefined;
      act(() => {
        handled = actionsRef.current?.dispatchExternalKeyDown?.({
          key: "Escape",
          preventDefault,
          stopPropagation,
        });
      });
      await tick(0);
      expect(handled).toBe(true);
      expect(preventDefault).toHaveBeenCalledTimes(1);
      expect(stopPropagation).toHaveBeenCalledTimes(1);
      expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
      expect(editor).toHaveFocus();
      expect(externalKey(actionsRef, "Escape")).toBe(false);
    } finally {
      view.unmount();
      editor.remove();
    }
  }));

for (const loopFocus of [true, false]) {
  test(`external Home/End and arrow boundaries respect loopFocus=${loopFocus}`, () =>
    onFakeClock(async () => {
      const editor = makeEditor();
      const actionsRef = createRef<ComboboxActions>();
      const view = render(<Remote editor={editor} actionsRef={actionsRef} loopFocus={loopFocus} />);
      try {
        await tick(0);
        expect(externalKey(actionsRef, "Home")).toBe(true);
        expectActive(editor, "Alpha");
        expect(externalKey(actionsRef, "ArrowUp")).toBe(true);
        expectActive(editor, loopFocus ? "Charlie" : "Alpha");
        expect(externalKey(actionsRef, "End")).toBe(true);
        expectActive(editor, "Charlie");
        expect(externalKey(actionsRef, "ArrowDown")).toBe(true);
        expectActive(editor, loopFocus ? "Alpha" : "Charlie");
      } finally {
        view.unmount();
        editor.remove();
      }
    }));
}

test("same-query async reorder retains the highlighted item by equality rather than index", () =>
  onFakeClock(async () => {
    const editor = makeEditor();
    const actionsRef = createRef<ComboboxActions>();
    const onItemHighlighted = mock();
    const onValueChange = mock();
    const view = render(
      <Remote
        editor={editor}
        actionsRef={actionsRef}
        onItemHighlighted={onItemHighlighted}
        onValueChange={onValueChange}
      />
    );
    try {
      await tick(0);
      externalKey(actionsRef, "Home");
      externalKey(actionsRef, "ArrowDown");
      expectActive(editor, "Bravo");
      const previousId = editor.getAttribute("aria-activedescendant");
      const reordered = [RESULTS[2], RESULTS[0], RESULTS[1]].map((item) => ({ ...item }));
      await act(async () => {
        view.rerender(
          <Remote
            editor={editor}
            actionsRef={actionsRef}
            results={reordered}
            onItemHighlighted={onItemHighlighted}
            onValueChange={onValueChange}
          />
        );
      });
      await tick(0);
      expectActive(editor, "Bravo");
      expect(editor.getAttribute("aria-activedescendant")).not.toBe(previousId);
      expect(onItemHighlighted.mock.calls.at(-1)).toEqual([
        reordered[2],
        expect.objectContaining({ index: 2, reason: "none" }),
      ]);
      expect(externalKey(actionsRef, "Enter")).toBe(true);
      expect(onValueChange).toHaveBeenCalledWith(reordered[2], expect.anything());
    } finally {
      view.unmount();
      editor.remove();
    }
  }));

test("same-query removal falls back to index zero, and empty results clear the highlight", () =>
  onFakeClock(async () => {
    const editor = makeEditor();
    const actionsRef = createRef<ComboboxActions>();
    const onItemHighlighted = mock();
    const view = render(
      <Remote editor={editor} actionsRef={actionsRef} onItemHighlighted={onItemHighlighted} />
    );
    try {
      await tick(0);
      externalKey(actionsRef, "Home");
      externalKey(actionsRef, "ArrowDown");
      expectActive(editor, "Bravo");
      await act(async () => {
        view.rerender(
          <Remote
            editor={editor}
            actionsRef={actionsRef}
            results={[RESULTS[2], RESULTS[0]]}
            onItemHighlighted={onItemHighlighted}
          />
        );
      });
      await tick(0);
      expectActive(editor, "Charlie");
      expect(onItemHighlighted.mock.calls.at(-1)).toEqual([
        RESULTS[2],
        expect.objectContaining({ index: 0, reason: "none" }),
      ]);
      await act(async () => {
        view.rerender(
          <Remote
            editor={editor}
            actionsRef={actionsRef}
            results={[]}
            onItemHighlighted={onItemHighlighted}
          />
        );
      });
      await tick(0);
      expect(editor).not.toHaveAttribute("aria-activedescendant");
      expect(onItemHighlighted.mock.calls.at(-1)).toEqual([
        undefined,
        expect.objectContaining({ index: -1 }),
      ]);
      expect(externalKey(actionsRef, "ArrowDown")).toBe(false);
      expect(externalKey(actionsRef, "Enter")).toBe(false);
    } finally {
      view.unmount();
      editor.remove();
    }
  }));

test("a controlled editor query starts a new highlight scope", () =>
  onFakeClock(async () => {
    const editor = makeEditor();
    const actionsRef = createRef<ComboboxActions>();
    const onItemHighlighted = mock();
    const view = render(
      <Remote editor={editor} actionsRef={actionsRef} onItemHighlighted={onItemHighlighted} />
    );
    try {
      await tick(0);
      externalKey(actionsRef, "Home");
      externalKey(actionsRef, "ArrowDown");
      expectActive(editor, "Bravo");
      view.rerender(
        <Remote
          editor={editor}
          actionsRef={actionsRef}
          query="new query"
          results={[RESULTS[2], RESULTS[1], RESULTS[0]]}
          onItemHighlighted={onItemHighlighted}
        />
      );
      await tick(0);
      expectActive(editor, "Charlie");
      expect(onItemHighlighted.mock.calls.at(-1)).toEqual([
        RESULTS[2],
        expect.objectContaining({ index: 0, reason: "none" }),
      ]);
      expect(editor).toHaveTextContent("Editor-owned text");
    } finally {
      view.unmount();
      editor.remove();
    }
  }));

test("query changes reset highlight instead of retaining the prior result identity", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <Combobox
        items={OPTIONS}
        filteredItems={OPTIONS}
        defaultInputValue="a"
        autoHighlight
        defaultOpen
      >
        <ComboboxInput aria-label="Search" />
        <Choices />
      </Combobox>
    );
    try {
      await tick(0);
      const input = screen.getByRole("combobox", { name: "Search" });
      await user.click(input);
      await user.keyboard("{ArrowDown}{ArrowDown}");
      expectActive(input, "Alpine");
      await user.type(input, "b");
      await tick(0);
      expect(input).toHaveValue("ab");
      expectActive(input, "Alpha");
    } finally {
      view.unmount();
    }
  }));

test("closing and reopening drops the previous cycle's highlight identity", () =>
  onFakeClock(async () => {
    const editor = makeEditor();
    const actionsRef = createRef<ComboboxActions>();
    const view = render(<Remote editor={editor} actionsRef={actionsRef} open />);
    try {
      await tick(0);
      externalKey(actionsRef, "End");
      expectActive(editor, "Charlie");
      view.rerender(<Remote editor={editor} actionsRef={actionsRef} open={false} />);
      await tick(0);
      expect(editor).not.toHaveAttribute("aria-activedescendant");
      view.rerender(
        <Remote
          editor={editor}
          actionsRef={actionsRef}
          results={[RESULTS[2], RESULTS[0], RESULTS[1]]}
          open
        />
      );
      await tick(0);
      expect(externalKey(actionsRef, "ArrowDown")).toBe(true);
      expectActive(editor, "Charlie");
    } finally {
      view.unmount();
      editor.remove();
    }
  }));

test("inline composition keeps the list on its anchored surface without a portal", () =>
  onFakeClock(async () => {
    const view = render(
      <Combobox items={OPTIONS} inline open>
        <ComboboxInput aria-label="Inline search" />
        <Choices />
      </Combobox>
    );
    try {
      await tick(0);
      const popup = screen.getByTestId("choices");
      expect(view.container).toContainElement(popup);
      expect(popup).toHaveAttribute("data-anchored-panel", "");
      expect(popup).toHaveClass("z-popup");
      expect(screen.getAllByRole("option")).toHaveLength(4);
    } finally {
      view.unmount();
    }
  }));
