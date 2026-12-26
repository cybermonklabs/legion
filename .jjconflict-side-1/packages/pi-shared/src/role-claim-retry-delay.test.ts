import { expect, test } from "bun:test";
import { roleClaimRetryFirstDelayMs } from "./role-claim-retry-delay";

const setting = "LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS";

test.each([
  [undefined, 1_000],
  ["", 1_000],
  ["100", 100],
  ["1", 1],
  ["1000", 1_000],
] as const)(
  "retry setting %j gives a delay of %d ms without warning",
  (value, delay) => {
    const warnings: string[] = [];
    expect(
      roleClaimRetryFirstDelayMs(
        { [setting]: value },
        { warn: (message) => warnings.push(message) }
      )
    ).toBe(delay);
    expect(warnings).toEqual([]);
  },
  210_000
);

test.each([" ", "soon", "1.5", "-1", "0", "+5", "1e3", "0x10", "1001", "60000"])(
  "invalid retry setting %j keeps the default delay and warns",
  (value) => {
    const warnings: string[] = [];
    expect(
      roleClaimRetryFirstDelayMs(
        { [setting]: value },
        { warn: (message) => warnings.push(message) }
      )
    ).toBe(1_000);
    expect(warnings).toHaveLength(1);
    expect(warnings[0]).toContain(setting);
  },
  210_000
);
