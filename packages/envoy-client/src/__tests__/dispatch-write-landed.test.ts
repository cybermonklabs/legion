import { describe, expect, test } from "bun:test";
import { writeMayHaveLanded } from "../dispatch-commands/failures";
import { DispatchGatewayError, DispatchServiceError } from "../dispatch-http";

describe("writeMayHaveLanded", () => {
  test("Dispatch error status alone leaves the write unconfirmed", () => {
    for (const [status, landed] of [
      [408, true],
      [500, true],
      [503, true],
      [400, true],
      [404, true],
      [409, true],
      [429, true],
    ] as const) {
      const refusal = new DispatchServiceError(`HTTP_${status}`, status, `refused ${status}`);
      expect({ status, landed: writeMayHaveLanded(refusal) }).toEqual({ status, landed });
    }
  });

  test("a gateway's answer may have landed after the same statuses", () => {
    for (const [status, landed] of [
      [408, true],
      [502, true],
      [429, false],
      [404, false],
    ] as const) {
      const page = new DispatchGatewayError(status, `answered ${status}`, "a retry may succeed");
      expect({ status, landed: writeMayHaveLanded(page) }).toEqual({ status, landed });
    }
  });

  test("a failure with no status may have landed", () => {
    expect(writeMayHaveLanded(new Error("The operation timed out."))).toBe(true);
  });
});
