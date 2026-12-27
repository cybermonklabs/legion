import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { legionTaskWake } from "./legion-task-wake";

describe("legionTaskWake", () => {
  test("reads the delivery id from the payload the daemon writes", () => {
    const written = readFileSync(
      new URL("../fixtures/legion-task-wake.json", import.meta.url),
      "utf8"
    );
    expect(legionTaskWake(written)).toBe("outbox:42");
  });

  test("answers undefined for every other message", () => {
    for (const payload of [
      undefined,
      "",
      "not json",
      "null",
      '"outbox:42"',
      "{}",
      '{"legionTask":{}}',
      '{"legionTask":{"deliveryId":""}}',
      '{"legionTask":{"deliveryId":42}}',
      '{"task":"Implement it.","delivery_id":"outbox:42","claim":"legion-legion-1-implementer"}',
    ]) {
      expect(legionTaskWake(payload)).toBeUndefined();
    }
  });
});
