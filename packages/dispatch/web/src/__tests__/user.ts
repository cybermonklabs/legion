import { jest } from "bun:test";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";

type SetupOptions = NonNullable<Parameters<typeof userEvent.setup>[0]>;

export function userOnFakeClock(options: Omit<SetupOptions, "advanceTimers"> = {}): UserEvent {
  return userEvent.setup({ ...options, advanceTimers: (ms) => jest.advanceTimersByTime(ms) });
}
