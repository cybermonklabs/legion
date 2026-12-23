import { test as bunTest, type TestOptions } from "bun:test";
import { cleanup } from "@testing-library/react";

function unmountingAfter<Args extends unknown[]>(
  body: (...args: Args) => unknown
): (...args: Args) => Promise<void> {
  return async (...args) => {
    try {
      await body(...args);
    } finally {
      cleanup();
    }
  };
}

export function test(label: string, body: () => unknown, options?: number | TestOptions): void {
  bunTest(label, unmountingAfter(body), options);
}

test.each = ((table: readonly unknown[]) =>
  (label: string, body: (...args: unknown[]) => unknown, options?: number | TestOptions) =>
    bunTest.each([...table])(label, unmountingAfter(body), options)) as typeof bunTest.each;
