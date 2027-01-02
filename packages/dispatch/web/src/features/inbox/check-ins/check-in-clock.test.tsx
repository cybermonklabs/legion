import { expect, jest, test } from "bun:test";
import type { CheckInReminderView, CheckInRowMark } from "@legion/contracts/dispatch-api-v2";
import { act, render } from "@testing-library/react";

import { resetTimestampTick, TICK_INTERVAL_MS } from "../../../components/list/age";
import { CheckInDivider } from "./CheckInDivider";
import { CheckInMark } from "./CheckInMark";

const MINUTE = 60_000;

test("a check-in's mark and its unanswered time follow the clock with no new read", () => {
  jest.useFakeTimers();
  const ago = (ms: number): string => new Date(Date.now() - ms).toISOString();
  const overdue: CheckInRowMark = {
    id: "check-in-1",
    mark: { kind: "", since: null },
    next_due_at: ago(9 * MINUTE + 45_000),
    state: "active",
  };
  const silent: CheckInRowMark = {
    id: "check-in-2",
    mark: { kind: "silent", since: ago(5 * MINUTE + 15_000) },
    next_due_at: null,
    state: "active",
  };
  const reminder = (id: string): CheckInReminderView => ({
    due_at: ago(45_000),
    id,
    recorded_at: ago(45_000),
    session_id: "planner",
    session_title: "Release bot",
    text: "What is ready to ship?",
    thread_id: "comment-1",
  });
  const view = render(
    <>
      <CheckInMark checkIn={overdue} />
      <CheckInMark checkIn={silent} />
      <CheckInDivider reminders={[reminder("one"), reminder("two")]} unanswered />
    </>
  );
  const drawn = () => ({
    marks: [...view.container.querySelectorAll("[data-check-in-mark]")].map(
      (mark) => mark.textContent
    ),
    unanswered: view.container.querySelector("[data-check-in-line] time")?.textContent,
  });

  try {
    expect(drawn()).toEqual({ marks: ["Silent 5m"], unanswered: "under a minute" });
    for (const [tick, marks, unanswered] of [
      [1, ["Not reminded 10m", "Silent 5m"], "1 minute"],
      [2, ["Not reminded 10m", "Silent 6m"], "1 minute"],
      [3, ["Not reminded 11m", "Silent 6m"], "2 minutes"],
    ] as const) {
      act(() => {
        jest.advanceTimersByTime(TICK_INTERVAL_MS);
      });
      expect(drawn(), `the lines at tick ${tick}`).toEqual({ marks: [...marks], unanswered });
    }
  } finally {
    view.unmount();
    resetTimestampTick();
    jest.useRealTimers();
  }
});
