import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";

import { LOADING_HOLD_MS } from "../../lib/loading-hold";
import { useFrameShown, useLoadingHold } from "./issue-loading";

function Frame({ name }: { name: string }) {
  return <p data-testid="frame">{useLoadingHold() ? name : null}</p>;
}

const drawn = () => screen.getByTestId("frame").textContent;
const pass = (ms: number) => act(() => void jest.advanceTimersByTime(ms));

beforeEach(() => void jest.useFakeTimers());
afterEach(() => void jest.useRealTimers());

test("a load shorter than the hold draws no frame, and a longer one draws it", () => {
  render(<Frame name="first" />);
  pass(LOADING_HOLD_MS - 1);
  expect(drawn()).toBe("");
  pass(1);
  expect(drawn()).toBe("first");
});

test("a frame that takes over from another goes on with its hold", () => {
  const view = render(<Frame key="script" name="script" />);
  pass(LOADING_HOLD_MS - 100);
  view.rerender(<Frame key="read" name="read" />);
  expect(drawn()).toBe("");
  pass(100);
  expect(drawn()).toBe("read");
  view.rerender(<Frame key="again" name="again" />);
  expect(drawn(), "the frame went away at the hand-over").toBe("again");
});

test("a frame that comes after the last one has gone waits again", () => {
  render(<Frame name="first" />).unmount();
  pass(LOADING_HOLD_MS);
  render(<Frame name="second" />);
  expect(drawn()).toBe("");
});

test("the shell hears once that a frame is shown, also when another takes over", () => {
  const heard: boolean[] = [];
  function Shell() {
    const shown = useFrameShown();
    if (heard.at(-1) !== shown) heard.push(shown);
    return null;
  }
  const page = (name: string | undefined) => (
    <>
      <Shell />
      {name === undefined ? null : <Frame key={name} name={name} />}
    </>
  );
  const view = render(page("script"));
  pass(LOADING_HOLD_MS);
  expect(heard, "the shell hears of the frame as it comes").toEqual([false, true]);
  view.rerender(page("read"));
  expect(heard).toEqual([false, true]);
  view.rerender(page(undefined));
  expect(heard).toEqual([false, true, false]);
});
