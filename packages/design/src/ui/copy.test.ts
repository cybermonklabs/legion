import { afterEach, beforeEach, expect, mock, spyOn, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";
import { installClipboard, installExecCommand } from "./clipboard-fixture";
import { copyText, useCopy } from "./copy";

const legacyCopy = mock(() => true);
let restores: (() => void)[] = [];
const button = document.createElement("button");
const field = document.createElement("input");
const words = document.createElement("p");
words.textContent = "Some words the reader selected.";

beforeEach(() => {
  legacyCopy.mockClear();
  document.body.append(words, button, field);
  const select = spyOn(HTMLTextAreaElement.prototype, "select").mockImplementation(function (
    this: HTMLTextAreaElement
  ) {
    this.focus();
    getSelection()?.selectAllChildren(this);
  });
  restores = [installExecCommand(legacyCopy), () => select.mockRestore()];
});

afterEach(() => {
  for (const restore of restores) restore();
  for (const element of [words, button, field]) element.remove();
});

const refuse = () => Promise.reject(new Error("denied"));

test("a copy the browser refuses after the reader typed in a field writes nothing and leaves the field its focus and its caret", async () => {
  const refused = Promise.withResolvers<void>();
  restores.push(installClipboard(() => refused.promise));
  button.focus();
  const copying = copyText("CORE-1");
  field.focus();
  field.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "a" }));
  field.value = "ab";
  field.setSelectionRange(2, 2);
  refused.reject(new Error("denied"));
  expect(await copying).toBe(false);
  expect(legacyCopy).not.toHaveBeenCalled();
  expect(document.activeElement).toBe(field);
  expect([field.selectionStart, field.selectionEnd]).toEqual([2, 2]);
});

test("the hidden text box gives the focus back to the control that held it and the selection back to the reader", async () => {
  restores.push(installClipboard(refuse));
  button.focus();
  getSelection()?.selectAllChildren(words);
  expect(await copyText("CORE-1")).toBe(true);
  expect(legacyCopy).toHaveBeenCalledTimes(1);
  expect(document.activeElement).toBe(button);
  expect(getSelection()?.toString()).toBe("Some words the reader selected.");
});

test("the hidden text box gives a field that held the focus its focus and its caret back", async () => {
  restores.push(installClipboard(refuse));
  field.value = "abcd";
  field.focus();
  field.setSelectionRange(2, 2);
  expect(await copyText("CORE-1")).toBe(true);
  expect(document.activeElement).toBe(field);
  expect([field.selectionStart, field.selectionEnd]).toEqual([2, 2]);
});

test("a browser with no clipboard copies through the hidden text box", async () => {
  const held = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
  restores.push(() => {
    if (held === undefined) Reflect.deleteProperty(navigator, "clipboard");
    else Object.defineProperty(navigator, "clipboard", held);
  });
  expect(await copyText("dev:4.7")).toBe(true);
  expect(legacyCopy).toHaveBeenCalledTimes(1);
});

test("the hidden text box gives the focus to what holds it when the browser refuses, where no act of the reader moved it", async () => {
  const refused = Promise.withResolvers<void>();
  restores.push(installClipboard(() => refused.promise));
  button.focus();
  const copying = copyText("CORE-1", button);
  field.focus();
  refused.reject(new Error("denied"));
  expect(await copying).toBe(true);
  expect(legacyCopy).toHaveBeenCalledTimes(1);
  expect(document.activeElement).toBe(field);
});

test("the hidden text box leaves the focus on the page where the control that took it is gone", async () => {
  const refused = Promise.withResolvers<void>();
  restores.push(installClipboard(() => refused.promise));
  button.focus();
  const copying = copyText("CORE-1", button);
  field.focus();
  field.remove();
  refused.reject(new Error("denied"));
  expect(await copying).toBe(true);
  expect(document.activeElement).toBe(document.body);
});

test("of two copies that are out together, the newest press says its result", async () => {
  const first = Promise.withResolvers<void>();
  const second = Promise.withResolvers<void>();
  const answers = [first.promise, second.promise];
  restores.push(installClipboard(() => answers.shift() ?? Promise.resolve()));
  const { result, unmount } = renderHook(() => useCopy());
  act(() => result.current.copy("CORE-1"));
  act(() => result.current.copy("CORE-2"));
  await act(async () => first.resolve());
  expect(result.current.state).toEqual({ pending: true, status: "idle" });
  await act(async () => second.resolve());
  expect(result.current.state).toEqual({ pending: false, status: "copied" });
  unmount();
});

test("the words of a failed copy stay until the next press has its result, and a finished copy's go at the press", async () => {
  legacyCopy.mockImplementationOnce(() => false);
  const second = Promise.withResolvers<void>();
  const third = Promise.withResolvers<void>();
  const answers = [refuse(), second.promise, third.promise];
  restores.push(installClipboard(() => answers.shift() ?? Promise.resolve()));
  const { result, unmount } = renderHook(() => useCopy());
  await act(async () => result.current.copy("CORE-1"));
  const failed = { failedText: "CORE-1", status: "failed" } as const;
  expect(result.current.state).toEqual({ ...failed, pending: false });
  act(() => result.current.copy("CORE-2"));
  expect(result.current.state).toEqual({ ...failed, pending: true });
  await act(async () => second.resolve());
  const finished = { pending: false, status: "copied" } as const;
  expect(result.current.state).toEqual(finished);
  act(() => result.current.copy("CORE-3"));
  expect(result.current.state).toEqual({ pending: true, status: "idle" });
  await act(async () => third.resolve());
  expect(result.current.state).toEqual(finished);
  unmount();
});

test("a control that is put back says nothing of a copy still out", async () => {
  const held = Promise.withResolvers<void>();
  restores.push(installClipboard(() => held.promise));
  const { result, unmount } = renderHook(() => useCopy());
  act(() => result.current.copy("the old token"));
  act(() => result.current.reset());
  await act(async () => held.resolve());
  expect(result.current.status).toBe("idle");
  unmount();
});
