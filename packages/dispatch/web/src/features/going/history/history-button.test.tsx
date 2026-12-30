import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { userOnFakeClock } from "../../../__tests__/user";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { RunHead } from "../plan-card/PlanCard";
import { type Bar, flush, openBar, planSeen } from "../plan-card/plan-bar-fixture";
import { HISTORY_LABEL } from "./history-route";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
});

test("the run head draws History only where it is given, and presses it once", async () => {
  const user = userOnFakeClock();
  const alone = render(<RunHead issue="DEMO-15" onClose={() => undefined} title="Set it to P1" />);
  expect(screen.queryByRole("button", { name: HISTORY_LABEL })).toBeNull();
  expect(screen.getByRole("button", { name: "Close" })).toBeTruthy();
  alone.unmount();

  const went = jest.fn(() => {});
  const closed = jest.fn(() => {});
  render(<RunHead issue="DEMO-15" onClose={closed} onHistory={went} title="Set it to P1" />);
  await user.click(screen.getByRole("button", { name: HISTORY_LABEL }));
  expect(went).toHaveBeenCalledTimes(1);
  expect(closed).not.toHaveBeenCalled();
});

test("the bar's own head offers History and pressing it closes the bar", async () => {
  let bar: Bar | undefined;
  try {
    bar = openBar();
    await planSeen(bar);
    const head = document.querySelector("[data-plan-head]");
    if (!(head instanceof HTMLElement)) throw new Error("the bar drew no run head");
    await bar.user.click(within(head).getByRole("button", { name: HISTORY_LABEL }));
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar?.restore();
  }
});
