import { expect, test } from "bun:test";

test("Bun exposes the imported test but not globalThis.test", () => {
  expect(typeof test).toBe("function");
  expect(typeof globalThis.test).toBe("undefined");
});
