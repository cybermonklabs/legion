import { expect, test } from "bun:test";
import rows from "../fixtures/envoy-native/delivery-mode.json";
import { frameDeliveryMode } from "./envoy-native-delivery-mode";

for (const row of rows) {
  test(`delivery.mode: ${row.name}`, () => {
    const nest = "nest" in row ? Number(row.nest) : 0;
    const payload = nest
      ? row.payload?.replace("[]", "[".repeat(nest) + "]".repeat(nest))
      : row.payload;
    if (row.refused) expect(() => frameDeliveryMode(payload ?? undefined)).toThrow();
    else expect(frameDeliveryMode(payload ?? undefined)).toBe(row.mode);
  });
}
