import { expect, mock, test } from "bun:test";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { CopyWordsButton } from "./CopyWordsButton";
import { installClipboard } from "./clipboard-fixture";
import { PaletteScope } from "./PaletteScope";
import { TooltipsOff } from "./TooltipsOff";

function copyFromBox(): boolean {
  document.querySelector<HTMLTextAreaElement>("textarea[readonly]")?.focus();
  return true;
}

test("a copy button with words shows them with its icon, keeps its full name and confirms as the icon alone does", async () => {
  const writeText = mock(async (_text: string) => undefined);
  const restore = installClipboard(writeText);
  try {
    render(
      <PaletteScope name="page">
        <CopyWordsButton
          label="Copy session ID planner-0001"
          marks={{ "data-chrome": "" }}
          text="planner-0001"
          words="Session ID"
        />
      </PaletteScope>
    );
    const button = screen.getByRole("button", { name: "Copy session ID planner-0001" });
    expect(button.textContent).toBe("Session ID");
    expect(button.querySelector("svg")?.getAttribute("data-icon")).toBe("copy");
    expect(button.querySelector("[data-chrome]")?.textContent).toBe("Session ID");
    expect(button.getAttribute("data-palette")).toBe("page");
    act(() => button.focus());
    fireEvent.click(button);
    const feedback = await screen.findByText("Copied");
    expect(feedback.getAttribute("role")).toBe("status");
    expect(feedback.getAttribute("data-palette")).toBe("page");
    expect(writeText.mock.calls).toEqual([["planner-0001"]]);
    expect(document.activeElement).toBe(button);
  } finally {
    restore();
  }
});

test("a copy that fails leaves the text of a button with words on the page to select", async () => {
  const restore = installClipboard(async () => {
    throw new Error("Clipboard permission denied");
  });
  const original = Object.getOwnPropertyDescriptor(document, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: () => false });
  try {
    render(
      <CopyWordsButton
        label="Copy session ID planner-0001"
        text="planner-0001"
        words="Session ID"
      />
    );
    fireEvent.click(screen.getByRole("button", { name: "Copy session ID planner-0001" }));
    expect((await screen.findByText("Copy failed")).getAttribute("role")).toBe("status");
    expect(screen.getByText("planner-0001").tagName).toBe("CODE");
  } finally {
    if (original === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", original);
    restore();
  }
});

test("a copy the browser refuses after a newer copy does not copy over it", async () => {
  const held = Promise.withResolvers<void>();
  const written: string[] = [];
  const restore = installClipboard((text) => {
    written.push(text);
    return written.length === 1 ? held.promise : Promise.resolve();
  });
  const original = Object.getOwnPropertyDescriptor(document, "execCommand");
  const execCopy = mock(() => true);
  Object.defineProperty(document, "execCommand", { configurable: true, value: execCopy });
  try {
    render(
      <>
        <CopyWordsButton label="Copy session ID planner-0001" text="planner-0001" words="ID" />
        <CopyWordsButton label="Copy session title Planner" text="Planner" words="title" />
      </>
    );
    const title = screen.getByRole("button", { name: "Copy session title Planner" });
    fireEvent.click(screen.getByRole("button", { name: "Copy session ID planner-0001" }));
    fireEvent.pointerDown(title);
    fireEvent.click(title);
    held.reject(new Error("Clipboard permission denied"));
    expect(await screen.findByText("Copy failed")).toBeDefined();
    expect(execCopy).not.toHaveBeenCalled();
    expect(written).toEqual(["planner-0001", "Planner"]);
  } finally {
    if (original === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", original);
    restore();
  }
});

test("a copy the hidden text box takes puts the focus on the button that was pressed", async () => {
  const restore = installClipboard(async () => {
    throw new Error("Clipboard permission denied");
  });
  const original = Object.getOwnPropertyDescriptor(document, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: copyFromBox });
  try {
    render(
      <CopyWordsButton
        label="Copy session ID planner-0001"
        text="planner-0001"
        words="Session ID"
      />
    );
    const button = screen.getByRole("button", { name: "Copy session ID planner-0001" });
    fireEvent.click(button);
    expect(await screen.findByText("Copied")).toBeDefined();
    expect(document.activeElement === button).toBe(true);
  } finally {
    if (original === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", original);
    restore();
  }
});

test("a copy the hidden text box takes gives the focus back to a field that held it", async () => {
  const restore = installClipboard(async () => {
    throw new Error("Clipboard permission denied");
  });
  const original = Object.getOwnPropertyDescriptor(document, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: copyFromBox });
  try {
    render(
      <>
        <CopyWordsButton label="Copy session ID planner-0001" text="planner-0001" words="ID" />
        <input aria-label="Comment" />
      </>
    );
    const comment = screen.getByRole("textbox", { name: "Comment" });
    act(() => comment.focus());
    fireEvent.click(screen.getByRole("button", { name: "Copy session ID planner-0001" }));
    expect(await screen.findByText("Copied")).toBeDefined();
    expect(document.activeElement === comment).toBe(true);
  } finally {
    if (original === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", original);
    restore();
  }
});

test("a copy the hidden text box takes puts the focus on the button where an element above took it, as in Safari", async () => {
  const restore = installClipboard(async () => {
    throw new Error("Clipboard permission denied");
  });
  const original = Object.getOwnPropertyDescriptor(document, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: copyFromBox });
  try {
    render(
      <section aria-label="Details" tabIndex={-1}>
        <CopyWordsButton label="Copy session ID planner-0001" text="planner-0001" words="ID" />
      </section>
    );
    const button = screen.getByRole("button", { name: "Copy session ID planner-0001" });
    act(() => screen.getByRole("region", { name: "Details" }).focus());
    fireEvent.click(button);
    expect(await screen.findByText("Copied")).toBeDefined();
    expect(document.activeElement === button).toBe(true);
  } finally {
    if (original === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", original);
    restore();
  }
});

test("the text to select after a failure is the text of the press, not the text now", async () => {
  const held = Promise.withResolvers<void>();
  const restore = installClipboard(() => held.promise);
  const original = Object.getOwnPropertyDescriptor(document, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: () => false });
  try {
    const { rerender } = render(
      <CopyWordsButton label="Copy session title" text="Planner" words="title" />
    );
    fireEvent.click(screen.getByRole("button", { name: "Copy session title" }));
    rerender(
      <CopyWordsButton label="Copy session title" text="Planner, second day" words="title" />
    );
    held.reject(new Error("Clipboard permission denied"));
    expect(await screen.findByText("Copy failed")).toBeDefined();
    expect(screen.getByText("Planner").tagName).toBe("CODE");
    expect(screen.queryByText("Planner, second day")).toBeNull();
  } finally {
    if (original === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", original);
    restore();
  }
});

test("a copy button with words says its whole name on hover, and nothing where tooltips are off", () => {
  const button = (
    <CopyWordsButton label="Copy session ID planner-0001" text="planner-0001" words="ID" />
  );
  const { rerender } = render(button);
  const drawn = () => screen.getByRole("button", { name: "Copy session ID planner-0001" });
  expect(drawn().getAttribute("title")).toBe("Copy session ID planner-0001");
  rerender(<TooltipsOff>{button}</TooltipsOff>);
  expect(drawn().hasAttribute("title")).toBe(false);
});
