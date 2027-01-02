import { expect, jest, mock, test } from "bun:test";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { CopyButton } from "./CopyButton";
import { CopyWordsButton } from "./CopyWordsButton";
import { heardLine, installClipboard, installExecCommand } from "./clipboard-fixture";
import { COPY_HEARD_ATTRIBUTE } from "./copy";
import { TooltipsOff } from "./TooltipsOff";

test("CopyButton writes the exact text before confirming without moving focus", async () => {
  const { promise, resolve: finishCopy } = Promise.withResolvers<void>();
  const writeText = mock((_text: string) => promise);
  const restore = installClipboard(writeText);
  try {
    const { container } = render(
      <CopyButton label="Copy note" text={"CORE-42 — café\n  Details"} />
    );
    const button = screen.getByRole("button", { name: "Copy note" });
    expect(button.getAttribute("type")).toBe("button");
    expect(button.querySelector("svg")?.getAttribute("aria-hidden")).toBe("true");
    expect(button.textContent).toBe("");
    act(() => button.focus());
    fireEvent.click(button);
    await waitFor(() => expect(writeText.mock.calls).toEqual([["CORE-42 — café\n  Details"]]));
    expect(screen.queryByText("Copied")).toBeNull();

    finishCopy();
    const feedback = await screen.findByText("Copied");
    expect(container.contains(feedback)).toBe(true);
    expect(heardLine().textContent).toBe("Copied to the clipboard");
    expect(screen.getByRole("button", { name: "Copy note" })).toBe(button);
    expect(document.activeElement).toBe(button);
  } finally {
    restore();
  }
});

test("a refused clipboard write does not announce success", async () => {
  const writeText = mock(async (_text: string) => {
    throw new Error("Clipboard permission denied");
  });
  const restore = installClipboard(writeText);
  const restoreCommand = installExecCommand(() => false);
  try {
    render(<CopyButton label="Copy issue key" text="CORE-42" />);
    const button = screen.getByRole("button", { name: "Copy issue key" });
    await act(async () => {
      fireEvent.click(button);
    });
    expect(writeText.mock.calls).toEqual([["CORE-42"]]);
    expect(screen.queryByText("Copied")).toBeNull();
  } finally {
    restoreCommand();
    restore();
  }
});

test("a browser's legacy copy writes the same selected text and restores focus and selection", async () => {
  const restore = installClipboard(async () => {
    throw new Error("Clipboard API unavailable");
  });
  const copy = mock((command: string) => {
    expect(command).toBe("copy");
    const field = document.querySelector<HTMLTextAreaElement>("textarea[readonly]");
    expect(field?.value).toBe("CORE-42");
    expect(field?.selectionStart).toBe(0);
    expect(field?.selectionEnd).toBe(7);
    return true;
  });
  const restoreCommand = installExecCommand(copy);
  try {
    render(
      <>
        <p>words the person selected</p>
        <CopyButton label="Copy issue key" text="CORE-42" />
      </>
    );
    const button = screen.getByRole("button", { name: "Copy issue key" });
    act(() => button.focus());
    getSelection()?.selectAllChildren(screen.getByText("words the person selected"));
    fireEvent.click(button);
    expect(await screen.findByText("Copied")).toBeDefined();
    expect(copy).toHaveBeenCalledTimes(1);
    expect(getSelection()?.toString()).toBe("words the person selected");
    expect(document.querySelector("textarea[readonly]")).toBeNull();
    expect(document.activeElement).toBe(button);
  } finally {
    restoreCommand();
    restore();
  }
});

test("a refused copy leaves the focus where the reader moved it while the browser asked", async () => {
  const { promise, reject: refuse } = Promise.withResolvers<void>();
  const restore = installClipboard(() => promise);
  const copy = mock(() => true);
  const restoreCommand = installExecCommand(copy);
  try {
    render(
      <>
        <CopyButton label="Copy issue key" text="CORE-42" />
        <input aria-label="Comment" />
      </>
    );
    const button = screen.getByRole("button", { name: "Copy issue key" });
    const comment = screen.getByRole("textbox", { name: "Comment" });
    act(() => button.focus());
    fireEvent.click(button);
    fireEvent.pointerDown(comment);
    act(() => comment.focus());
    const taken = mock(() => undefined);
    comment.addEventListener("blur", taken);
    refuse(new Error("Clipboard permission denied"));
    expect(await screen.findByText(/^Copy failed -/)).toBeDefined();
    expect(copy).not.toHaveBeenCalled();
    expect(taken).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(comment);
  } finally {
    restoreCommand();
    restore();
  }
});

test("a copy that fails shows its words and the text to select beside the button, or in the line its caller gives it", async () => {
  const restore = installClipboard(async () => {
    throw new Error("Clipboard permission denied");
  });
  const restoreCommand = installExecCommand(() => false);
  const line = document.createElement("p");
  document.body.append(line);
  try {
    const { container, rerender } = render(<CopyButton label="Copy issue key" text="CORE-42" />);
    fireEvent.click(screen.getByRole("button", { name: "Copy issue key" }));
    expect((await within(container).findByText(/^Copy failed -/)).textContent).toBe(
      "Copy failed - CORE-42"
    );
    expect(screen.getByText("CORE-42", { selector: "code" }).className).toContain("select-all");
    rerender(<CopyButton failureIn={line} label="Copy issue key" text="CORE-42" />);
    expect(within(container).queryByText(/^Copy failed -/)).toBeNull();
    expect(line.textContent).toBe("Copy failed - CORE-42");
  } finally {
    line.remove();
    restoreCommand();
    restore();
  }
});

test("a copy button marks itself after a copy where its caller asks for the mark", async () => {
  const restore = installClipboard(async () => undefined);
  try {
    render(<CopyButton copiedMark label="Copy issue key" text="CORE-42" />);
    const button = screen.getByRole("button", { name: "Copy issue key" });
    const icon = () => button.querySelector("svg")?.getAttribute("data-icon");
    expect(icon()).toBe("copy");
    fireEvent.click(button);
    await waitFor(() => expect(icon()).toBe("check"));
    expect(heardLine().textContent).toBe("Copied to the clipboard");
    expect(screen.queryByText("Copied")).toBeNull();
  } finally {
    restore();
  }
});

test("a copy button takes its text from the press where its caller reads the press", async () => {
  const writeText = mock(async (_text: string) => undefined);
  const restore = installClipboard(writeText);
  try {
    render(
      <CopyButton label="Copy issue key" text={(event) => (event.ctrlKey ? "reference" : "key")} />
    );
    const button = screen.getByRole("button", { name: "Copy issue key" });
    fireEvent.click(button);
    await screen.findByText("Copied");
    fireEvent.click(button, { ctrlKey: true });
    await waitFor(() => expect(writeText.mock.calls).toEqual([["key"], ["reference"]]));
  } finally {
    restore();
  }
});

test("a copy button says its name on hover, and nothing where tooltips are off", () => {
  const button = <CopyButton label="Copy issue key" text="CORE-42" />;
  const { rerender } = render(button);
  expect(screen.getByRole("button").getAttribute("title")).toBe("Copy issue key");
  rerender(<TooltipsOff>{button}</TooltipsOff>);
  expect(screen.getByRole("button").getAttribute("title")).toBeNull();
});

test("the line a screen reader knows stands empty before the first press, and says each of two equal failures", async () => {
  const answers = [Promise.withResolvers<void>(), Promise.withResolvers<void>()];
  let asked = 0;
  const restore = installClipboard(() => answers[asked++]?.promise ?? Promise.resolve());
  const restoreCommand = installExecCommand(() => false);
  document.querySelector(`[${COPY_HEARD_ATTRIBUTE}]`)?.remove();
  try {
    render(
      <>
        <CopyButton label="Copy issue key" text="CORE-42" />
        <CopyWordsButton label="Copy session ID" text="planner" words="ID" />
      </>
    );
    const button = screen.getByRole("button", { name: "Copy issue key" });
    const line = heardLine();
    expect(line.textContent).toBe("");
    const shown = () => screen.queryByText("CORE-42", { selector: "code" });
    const held = [null, shown];
    for (const [at, answer] of answers.entries()) {
      fireEvent.click(button);
      expect(line.textContent).toBe("");
      expect(shown() === null).toBe(held[at] === null);
      await act(async () => answer.reject(new Error("denied")));
      expect(line.textContent).toBe("Copy failed");
      expect(shown()?.parentElement?.textContent).toBe("Copy failed - CORE-42");
    }
    expect(heardLine()).toBe(line);
  } finally {
    restoreCommand();
    restore();
  }
});

test("Copied goes away by itself", async () => {
  jest.useFakeTimers();
  const restore = installClipboard(async () => undefined);
  try {
    render(<CopyButton label="Copy issue key" text="CORE-42" />);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Copy issue key" }));
    });
    expect(screen.queryByText("Copied")).not.toBeNull();
    act(() => jest.advanceTimersByTime(1499));
    expect(screen.queryByText("Copied")).not.toBeNull();
    act(() => jest.advanceTimersByTime(1));
    expect(screen.queryByText("Copied")).toBeNull();
  } finally {
    restore();
    jest.useRealTimers();
  }
});

test("a copy the hidden text box takes leaves the focus on the row whose key pressed the button in it", async () => {
  const restore = installClipboard(async () => {
    throw new Error("Clipboard permission denied");
  });
  const restoreCommand = installExecCommand(() => {
    document.querySelector<HTMLTextAreaElement>("textarea[readonly]")?.focus();
    return true;
  });
  try {
    render(
      <section aria-label="Row" tabIndex={-1}>
        <CopyButton label="Copy issue key" text="CORE-42" />
      </section>
    );
    const row = screen.getByRole("region", { name: "Row" });
    act(() => row.focus());
    act(() => screen.getByRole("button", { name: "Copy issue key" }).click());
    expect(await screen.findByText("Copied")).toBeDefined();
    expect(document.activeElement === row).toBe(true);
  } finally {
    restoreCommand();
    restore();
  }
});

for (const [kind, control] of [
  ["a copy button", <CopyButton key="icon" label="Copy issue key" text="CORE-42" />],
  [
    "a copy button with words",
    <CopyWordsButton key="words" label="Copy issue key" text="CORE-42" words="Key" />,
  ],
] as const) {
  test(`${kind} takes no second press while its copy is out`, async () => {
    const held = Promise.withResolvers<void>();
    const writes: string[] = [];
    const restore = installClipboard((text) => {
      writes.push(text);
      return held.promise;
    });
    try {
      render(control);
      const button = screen.getByRole("button", { name: "Copy issue key" });
      act(() => button.focus());
      fireEvent.click(button);
      expect(button.getAttribute("aria-busy")).toBe("true");
      fireEvent.click(button);
      expect(writes).toEqual(["CORE-42"]);
      expect(document.activeElement === button).toBe(true);
      await act(async () => held.resolve());
      expect(button.getAttribute("aria-busy")).toBeNull();
      await act(async () => {
        fireEvent.click(button);
      });
      expect(writes).toEqual(["CORE-42", "CORE-42"]);
    } finally {
      restore();
    }
  });
}
