import { expect, mock, test } from "bun:test";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { CopyWordsButton } from "./CopyWordsButton";
import { installClipboard } from "./clipboard-fixture";
import { PaletteScope } from "./PaletteScope";
import { TooltipsOff } from "./TooltipsOff";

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
