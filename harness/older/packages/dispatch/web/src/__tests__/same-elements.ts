import { expect } from "bun:test";

export function expectSameElements(actual: readonly Element[], expected: readonly Element[]): void {
  expect(actual.length).toBe(expected.length);
  for (const [index, element] of expected.entries()) {
    expect(actual[index]).toBe(element);
  }
}
