import { expect, mock, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: an input method's key, which user-event cannot mark
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { ASK_MENU_WORDS, REWRITE_INSTRUCTIONS_WORDS } from "./ask-body-words";
import { RewriteInstructionsBox } from "./RewriteInstructionsBox";

// The box a Rewrite's instructions are typed in: the field takes the focus, Enter sends, Shift+Enter
// adds a line, a ready choice sends its own words, Escape or the focus leaving closes it, and it
// refuses an empty send and one past 2,000 characters.

/** The box as its host holds it (`useAskRewrite`): what the field holds, kept across closings,
 *  and the selection it opens with, which the first change ends. */
function Host({
  initial = "",
  onClose = () => {},
  onSend,
  returnFocus = () => {},
  running = false,
  selectAll = false,
}: {
  initial?: string;
  onClose?: () => void;
  onSend: (instructions: string) => void;
  returnFocus?: () => void;
  running?: boolean;
  selectAll?: boolean;
}): ReactNode {
  const [held, setHeld] = useState({ selectAll, text: initial });
  return (
    <div>
      <RewriteInstructionsBox
        onClose={onClose}
        onSend={onSend}
        onTextChange={(text) => setHeld({ selectAll: false, text })}
        returnFocus={returnFocus}
        running={running}
        selectAll={held.selectAll}
        text={held.text}
      />
      <button type="button">Elsewhere</button>
    </div>
  );
}

const field = () => screen.getByRole("textbox", { name: REWRITE_INSTRUCTIONS_WORDS.label });

test("the box opens with the focus in its field, and Enter sends what it holds, trimmed", async () => {
  const user = userEvent.setup();
  const onSend = mock((_instructions: string) => {});
  const view = render(<Host onSend={onSend} />);
  try {
    expect(document.activeElement).toBe(field());
    expect(field()).toHaveAttribute("placeholder", REWRITE_INSTRUCTIONS_WORDS.placeholder);
    await user.keyboard("  shorter, keep the term lease mirror  {Enter}");
    expect(onSend.mock.calls).toEqual([["shorter, keep the term lease mirror"]]);
  } finally {
    view.unmount();
  }
});

test("Shift+Enter adds a line and sends nothing", async () => {
  const user = userEvent.setup();
  const onSend = mock((_instructions: string) => {});
  const view = render(<Host onSend={onSend} />);
  try {
    await user.keyboard("shorter{Shift>}{Enter}{/Shift}plainer");
    expect(onSend).not.toHaveBeenCalled();
    expect(field()).toHaveValue("shorter\nplainer");
    await user.keyboard("{Enter}");
    expect(onSend.mock.calls).toEqual([["shorter\nplainer"]]);
  } finally {
    view.unmount();
  }
});

test("Enter on an empty field or white space sends nothing and says to type or pick", async () => {
  const user = userEvent.setup();
  const onSend = mock((_instructions: string) => {});
  const view = render(<Host onSend={onSend} />);
  try {
    await user.keyboard("{Enter}");
    expect(onSend).not.toHaveBeenCalled();
    expect(screen.getByRole("status").textContent).toBe(REWRITE_INSTRUCTIONS_WORDS.empty);
    expect(field()).toHaveAccessibleDescription(REWRITE_INSTRUCTIONS_WORDS.empty);
    await user.keyboard("   {Enter}");
    expect(onSend).not.toHaveBeenCalled();
    // Typing takes the refusal away until the next send.
    await user.keyboard("x");
    expect(screen.queryByRole("status")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("each ready choice sends its own instructions at once, whatever the field holds", async () => {
  const user = userEvent.setup();
  for (const choice of REWRITE_INSTRUCTIONS_WORDS.choices) {
    const onSend = mock((_instructions: string) => {});
    const view = render(<Host initial="a draft of mine" onSend={onSend} />);
    try {
      await user.click(screen.getByRole("button", { name: choice.label }));
      expect(onSend.mock.calls).toEqual([[choice.instructions]]);
    } finally {
      view.unmount();
    }
  }
  expect(REWRITE_INSTRUCTIONS_WORDS.choices.map((choice) => choice.label)).toEqual([
    "Shorter",
    "Plainer",
    "More detail",
  ]);
});

test("Escape closes the box and sends nothing", async () => {
  const user = userEvent.setup();
  const onSend = mock((_instructions: string) => {});
  const onClose = mock(() => {});
  const outer = mock(() => {});
  const view = render(
    // A key the box takes goes no further: a card's Escape would close more than the box.
    // biome-ignore lint/a11y/noStaticElementInteractions: the test's own listener above the box.
    <div onKeyDown={outer}>
      <Host onClose={onClose} onSend={onSend} />
    </div>
  );
  try {
    await user.keyboard("shorter{Escape}");
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onSend).not.toHaveBeenCalled();
    expect(outer.mock.calls.map((call) => (call as unknown as [KeyboardEvent])[0].key)).toEqual([
      "s",
      "h",
      "o",
      "r",
      "t",
      "e",
      "r",
    ]);
  } finally {
    view.unmount();
  }
});

test("the focus leaving the box closes it, and the focus moving inside it does not", async () => {
  const user = userEvent.setup();
  const onClose = mock(() => {});
  const view = render(<Host onClose={onClose} onSend={() => {}} />);
  try {
    // The first choice is inside the box: Tab from the field to it closes nothing.
    await user.tab();
    expect(document.activeElement).toBe(
      screen.getByRole("button", { name: REWRITE_INSTRUCTIONS_WORDS.choices[0].label })
    );
    expect(onClose).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Elsewhere" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("past 1,800 characters the box shows its count, and past 2,000 it refuses to send", async () => {
  const user = userEvent.setup();
  const onSend = mock((_instructions: string) => {});
  const view = render(<Host onSend={onSend} />);
  const fill = async (text: string) => {
    await user.clear(field());
    await user.paste(text);
  };
  try {
    const count = () => view.container.querySelector("[data-rewrite-instructions-count]");
    await fill("a".repeat(1_800));
    expect(count()).toBeNull();
    await fill("a".repeat(1_801));
    expect(count()?.textContent).toBe("1,801 / 2,000");
    // Characters are code points: 2,000 of them send, however many UTF-16 units they take.
    await fill("é".repeat(1_000) + "😀".repeat(1_000));
    expect(count()?.textContent).toBe("2,000 / 2,000");
    await user.keyboard("{Enter}");
    expect(onSend).toHaveBeenCalledTimes(1);
    await fill("a".repeat(2_001));
    await user.keyboard("{Enter}");
    expect(onSend).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("status").textContent).toBe(REWRITE_INSTRUCTIONS_WORDS.too_long);
  } finally {
    view.unmount();
  }
});
test("a box opened with its text selected selects all of it, and one opened without puts the caret at the end", () => {
  const selected = render(<Host initial="change the labels" onSend={() => {}} selectAll />);
  try {
    const node = field() as HTMLTextAreaElement;
    expect([node.selectionStart, node.selectionEnd]).toEqual([0, "change the labels".length]);
  } finally {
    selected.unmount();
  }
  const kept = render(<Host initial="shorter" onSend={() => {}} />);
  try {
    const node = field() as HTMLTextAreaElement;
    expect([node.selectionStart, node.selectionEnd]).toEqual(["shorter".length, "shorter".length]);
  } finally {
    kept.unmount();
  }
});

// The box mounts afresh at each opening and selects what it opened with once: the first change
// ends the host's selection, and the caret the person moved before it stays where they put it.
test("in a box opened with its text selected, typing where the person put the caret keeps the caret there", async () => {
  const user = userEvent.setup();
  const view = render(<Host initial="change the labels" onSend={() => {}} selectAll />);
  try {
    const node = field() as HTMLTextAreaElement;
    act(() => node.setSelectionRange(0, 0));
    await user.keyboard("Do not ");
    expect(node).toHaveValue("Do not change the labels");
  } finally {
    view.unmount();
  }
});

// Safari sends the Enter and the Escape that end an input method's composition after its
// `compositionend`, with `isComposing` false and keyCode 229: they confirm a word, or drop a
// candidate, and neither sends nor closes the box (`inputMethodKey`).
test("an input method's Enter sends nothing and its Escape closes nothing", async () => {
  const user = userEvent.setup();
  const onSend = mock((_instructions: string) => {});
  const onClose = mock(() => {});
  const view = render(<Host onClose={onClose} onSend={onSend} />);
  try {
    await user.keyboard("短く");
    for (const key of ["Enter", "Escape"]) {
      // An input method's keys, which user-event cannot mark: Safari's after `compositionend`
      // (keyCode 229) and one inside the composition (`isComposing`).
      fireEvent.keyDown(field(), { isComposing: false, key, keyCode: 229 });
      fireEvent.keyDown(field(), { isComposing: true, key });
    }
    expect(onSend).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    await user.keyboard("{Enter}");
    expect(onSend.mock.calls).toEqual([["短く"]]);
  } finally {
    view.unmount();
  }
});

// Safari, and Firefox on macOS, give a button no focus on a mouse press: the press's default action
// moves the focus from the field to the page, so the field's blur names no element, and the button
// takes the click only at the release. The box closes on that blur, as its host closes it, so a
// ready choice the box no longer draws at the release would send nothing.
test("a ready choice pressed the Safari way, which moves no focus to it, still sends its words", () => {
  const onSend = mock((_instructions: string) => {});
  function ClosingHost(): ReactNode {
    const [open, setOpen] = useState(true);
    const [text, setText] = useState("");
    return open ? (
      <RewriteInstructionsBox
        onClose={() => setOpen(false)}
        onSend={onSend}
        onTextChange={setText}
        returnFocus={() => {}}
        running={false}
        selectAll={false}
        text={text}
      />
    ) : null;
  }
  const view = render(<ClosingHost />);
  try {
    expect(document.activeElement).toBe(field());
    const choice = screen.getByRole("button", {
      name: REWRITE_INSTRUCTIONS_WORDS.choices[0].label,
    });
    // The press: unless the page prevents it, Safari blurs the field to the page.
    if (fireEvent.mouseDown(choice)) act(() => field().blur());
    // The release: the click reaches the choice only while the page still draws it.
    if (choice.isConnected) fireEvent.click(choice);
    expect(onSend.mock.calls).toEqual([[REWRITE_INSTRUCTIONS_WORDS.choices[0].instructions]]);
  } finally {
    view.unmount();
  }
});

// Escape and a send end the box's work, and the person goes on from the card: the focus goes back
// to its Rewrite control, never to the page.
test("Escape and a send give the focus back to the Rewrite control", async () => {
  const user = userEvent.setup();
  const onSend = mock((_instructions: string) => {});
  const onClose = mock(() => {});
  const control = () => screen.getByRole("button", { name: "Elsewhere" });
  const view = render(
    <Host onClose={onClose} onSend={onSend} returnFocus={() => control().focus()} />
  );
  try {
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(control());
    expect(onClose).toHaveBeenCalled();
    act(() => field().focus());
    await user.keyboard("shorter{Enter}");
    expect(onSend.mock.calls).toEqual([["shorter"]]);
    expect(document.activeElement).toBe(control());
  } finally {
    view.unmount();
  }
});

// A box another run holds the ask under keeps what it holds, says that a rewrite is running, and
// sends nothing, from Enter or from a ready choice, until that run ends.
test("while another run holds the ask, the box says a rewrite is running and sends nothing", async () => {
  const user = userEvent.setup();
  const onSend = mock((_instructions: string) => {});
  const view = render(<Host initial="Use plainer words." onSend={onSend} running />);
  try {
    expect(field()).toHaveValue("Use plainer words.");
    expect(screen.getByRole("status").textContent).toBe(ASK_MENU_WORDS.rewrite_refused);
    expect(field()).toHaveAccessibleDescription(ASK_MENU_WORDS.rewrite_refused);
    await user.keyboard("{Enter}");
    await user.click(
      screen.getByRole("button", { name: REWRITE_INSTRUCTIONS_WORDS.choices[0].label })
    );
    expect(onSend).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});
