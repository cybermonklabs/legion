import { jest } from "bun:test";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";

export function userOnFakeClock(): UserEvent {
  return userEvent.setup({ advanceTimers: (ms) => jest.advanceTimersByTime(ms) });
}
