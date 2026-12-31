import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { createRef } from "react";
import { InlineTextarea } from "./InlineTextarea";

const area = () => screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Title" });

test("the label names the text area and is not drawn", () => {
  const { container } = render(
    <InlineTextarea
      focusShownBy="outline"
      label="Title"
      onChange={() => {}}
      value="Weekly report"
    />
  );
  expect(area().value).toBe("Weekly report");
  expect(container.textContent).toBe("Weekly report");
});

test("a caller's aria-labelledby does not replace the label", () => {
  render(
    <>
      <span id="other">Another name</span>
      <InlineTextarea
        aria-labelledby="other"
        focusShownBy="outline"
        label="Title"
        onChange={() => {}}
        value="Weekly report"
      />
    </>
  );
  expect(area().value).toBe("Weekly report");
});

test("the caller's ref is the text area, and its other props reach it", () => {
  const ref = createRef<HTMLTextAreaElement>();
  render(
    <InlineTextarea
      aria-describedby="hint"
      data-testid="words"
      focusShownBy="outline"
      label="Title"
      maxLength={80}
      onChange={() => {}}
      placeholder="Untitled"
      ref={ref}
      value="Weekly report"
    />
  );
  expect(ref.current).toBe(area());
  expect(area().getAttribute("aria-describedby")).toBe("hint");
  expect(area().getAttribute("data-testid")).toBe("words");
  expect(area().maxLength).toBe(80);
  expect(area().placeholder).toBe("Untitled");
});

test("each event reaches the caller, and the text area handles no key itself", () => {
  const heard: string[] = [];
  const hear = (event: { readonly type: string }) => heard.push(event.type);
  render(
    <InlineTextarea
      focusShownBy="outline"
      label="Title"
      onBlur={hear}
      onCompositionEnd={hear}
      onCompositionStart={hear}
      onCompositionUpdate={hear}
      onInput={hear}
      onKeyDown={hear}
      onPaste={hear}
      value="Weekly report"
    />
  );
  for (const key of ["Enter", "Escape", "Tab", "ArrowUp", "Backspace"]) {
    expect(fireEvent.keyDown(area(), { key }), key).toBe(true);
  }
  fireEvent.compositionStart(area());
  fireEvent.compositionUpdate(area());
  fireEvent.compositionEnd(area());
  expect(fireEvent.paste(area())).toBe(true);
  fireEvent.input(area(), { target: { value: "Monthly report" } });
  fireEvent.blur(area());
  expect(heard).toEqual([
    ...Array<string>(5).fill("keydown"),
    "compositionstart",
    "compositionupdate",
    "compositionend",
    "paste",
    "input",
    "blur",
  ]);
});

test("a controlled text area shows its caller's value alone", () => {
  const change = mock((_words: string) => {});
  const drawn = (value: string) => (
    <InlineTextarea
      focusShownBy="outline"
      label="Title"
      onChange={(event) => change(event.currentTarget.value)}
      value={value}
    />
  );
  const { rerender } = render(drawn("Weekly report"));
  fireEvent.input(area(), { target: { value: "Monthly report" } });
  expect(change.mock.calls).toEqual([["Monthly report"]]);
  expect(area().value).toBe("Weekly report");
  rerender(drawn("Yearly report"));
  expect(area().value).toBe("Yearly report");
});
