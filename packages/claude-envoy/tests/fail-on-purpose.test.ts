import { expect, test } from "bun:test"

// Fails on purpose: shows that the required check now runs //packages/claude-envoy:bun_test.
test("fails on purpose", () => {
  expect(1).toBe(2)
})
