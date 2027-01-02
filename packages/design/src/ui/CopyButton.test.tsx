import { expect, mock, test } from "bun:test";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { CopyButton } from "./CopyButton";
import { installClipboard, installExecCommand } from "./clipboard-fixture";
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
    expect(feedback.closest('[aria-live="polite"], [role="status"]')).not.toBeNull();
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
    expect(await screen.findByText(/^Copy failed/)).toBeDefined();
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
    expect((await within(container).findByRole("status")).textContent).toBe(
      "Copy failed - CORE-42"
    );
    expect(screen.getByText("CORE-42", { selector: "code" }).className).toContain("select-all");
    rerender(<CopyButton failureIn={line} label="Copy issue key" text="CORE-42" />);
    expect(within(container).queryByRole("status")).toBeNull();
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
    expect((await screen.findByText("Copied")).className).toBe("sr-only");
    expect(icon()).toBe("check");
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
