import { describe, expect, test } from "bun:test";
import { DELIVERY_READY_PATHS, parseDeliveryReadyReport } from "./legion-wake-report";

const SESSION = "01a267a4-8b26-780d-b92a-f3fac36dc874";
const AT = 1_798_416_000_000;

function payload(fields: Record<string, unknown>): string {
  return JSON.stringify({
    kind: "delivery_ready",
    at: AT,
    path: "old",
    session: SESSION,
    ...fields,
  });
}

describe("parseDeliveryReadyReport", () => {
  test("refuses a report with no session, or an empty one, naming session", () => {
    const noSession = JSON.stringify({ kind: "delivery_ready", at: AT, path: "old" });
    expect(() => parseDeliveryReadyReport(noSession)).toThrow("report: session: ");
    expect(() => parseDeliveryReadyReport(payload({ session: "" }))).toThrow("report: session: ");
  });

  test("refuses a path other than new or old, naming path", () => {
    for (const path of ["", "NEW", "new ", "later"]) {
      expect(() => parseDeliveryReadyReport(payload({ path })), path).toThrow("report: path: ");
    }
  });

  test("reads a report without missing_since with no such key, and keeps one it carries", () => {
    expect(Object.keys(parseDeliveryReadyReport(payload({})))).not.toContain("missing_since");
    expect(parseDeliveryReadyReport(payload({ missing_since: AT - 60_000 })).missing_since).toBe(
      AT - 60_000
    );
  });

  test("reads a report of each path", () => {
    for (const path of DELIVERY_READY_PATHS) {
      expect(parseDeliveryReadyReport(payload({ path }))).toEqual({
        kind: "delivery_ready",
        at: AT,
        path,
        session: SESSION,
      });
    }
  });
});
