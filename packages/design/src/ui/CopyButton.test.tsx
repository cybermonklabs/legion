import { expect, mock, test } from "bun:test";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { CopyButton } from "./CopyButton";
import { installClipboard } from "./clipboard-fixture";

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
  const original = Object.getOwnPropertyDescriptor(document, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: () => false });
  try {
    render(<CopyButton label="Copy issue key" text="CORE-42" />);
    const button = screen.getByRole("button", { name: "Copy issue key" });
    await act(async () => {
      fireEvent.click(button);
    });
    expect(writeText.mock.calls).toEqual([["CORE-42"]]);
    expect(screen.queryByText("Copied")).toBeNull();
  } finally {
    if (original === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", original);
    restore();
  }
});

test("a browser's legacy copy writes the same selected text and restores focus and selection", async () => {
  const restore = installClipboard(async () => {
    throw new Error("Clipboard API unavailable");
  });
  const original = Object.getOwnPropertyDescriptor(document, "execCommand");
  const copy = mock((command: string) => {
    expect(command).toBe("copy");
    const field = document.querySelector<HTMLTextAreaElement>("textarea[readonly]");
    expect(field?.value).toBe("CORE-42");
    expect(field?.selectionStart).toBe(0);
    expect(field?.selectionEnd).toBe(7);
    return true;
  });
  Object.defineProperty(document, "execCommand", { configurable: true, value: copy });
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
    if (original === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", original);
    restore();
  }
});

test("a refused copy leaves the focus where the reader moved it while the browser asked", async () => {
  const { promise, reject: refuse } = Promise.withResolvers<void>();
  const restore = installClipboard(() => promise);
  const original = Object.getOwnPropertyDescriptor(document, "execCommand");
  const copy = mock(() => true);
  Object.defineProperty(document, "execCommand", { configurable: true, value: copy });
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
    act(() => comment.focus());
    const taken = mock(() => undefined);
    comment.addEventListener("blur", taken);
    refuse(new Error("Clipboard permission denied"));
    expect(await screen.findByText("Copy failed")).toBeDefined();
    expect(copy).not.toHaveBeenCalled();
    expect(taken).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(comment);
  } finally {
    if (original === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", original);
    restore();
  }
});
