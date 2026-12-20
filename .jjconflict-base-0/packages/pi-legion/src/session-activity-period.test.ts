import { expect, test } from "bun:test";
import { SESSION_ACTIVITY_PERIOD_MS, sessionActivityPeriodMs } from "./session-activity-period";

/** The log the reader warns to, with the warnings it was given. */
function periodLog(): { readonly warn: (message: string) => void; readonly warnings: string[] } {
  const warnings: string[] = [];
  return { warn: (message) => warnings.push(message), warnings };
}

test("the activity period is 5 seconds; one variable shortens it, and no value lengthens it or leaves it 0", () => {
  expect(SESSION_ACTIVITY_PERIOD_MS).toBe(5_000);

  const read = periodLog();
  expect(sessionActivityPeriodMs({}, read)).toBe(SESSION_ACTIVITY_PERIOD_MS);
  expect(sessionActivityPeriodMs({ LEGION_SESSION_ACTIVITY_PERIOD_MS: "" }, read)).toBe(
    SESSION_ACTIVITY_PERIOD_MS
  );
  expect(sessionActivityPeriodMs({ LEGION_SESSION_ACTIVITY_PERIOD_MS: "250" }, read)).toBe(250);
  expect(sessionActivityPeriodMs({ LEGION_SESSION_ACTIVITY_PERIOD_MS: "1" }, read)).toBe(1);
  expect(sessionActivityPeriodMs({ LEGION_SESSION_ACTIVITY_PERIOD_MS: "5000" }, read)).toBe(5_000);
  expect(read.warnings).toEqual([]);

  for (const bad of [" ", "soon", "1.5", "-1", "0", "+5", "1e3", "0x10", "5001", "60000"]) {
    const refused = periodLog();
    expect(sessionActivityPeriodMs({ LEGION_SESSION_ACTIVITY_PERIOD_MS: bad }, refused), bad).toBe(
      SESSION_ACTIVITY_PERIOD_MS
    );
    expect(refused.warnings, bad).toEqual([
      `legion: LEGION_SESSION_ACTIVITY_PERIOD_MS=${bad} is no whole number of milliseconds from 1 to ${SESSION_ACTIVITY_PERIOD_MS} written in digits, so the wait stays ${SESSION_ACTIVITY_PERIOD_MS} ms`,
    ]);
  }
});
