// register-dom.ts runs first so every imported module sees the same DOM.
import { afterEach, expect, jest } from "bun:test";
import { join } from "node:path";
import { timeLeft } from "@legion/test-fixtures/wait";
import * as matchers from "@testing-library/jest-dom/matchers";
import { cleanup, configure, getConfig } from "@testing-library/react";
import { configureDesign } from "../../src/config";
import { resetWhereThePageLeftIt } from "../../src/shell/readers-place";
import { installActRule } from "../../src/testing/act-rule";

configureDesign({
  actionBounds: { sendMs: 30_000, requestMs: 30_000 },
  searchMaxLength: 1000,
  hoverCard: {
    contains: (target) =>
      target instanceof Element && target.closest("#sample-hover-card") !== null,
    openedIn: (row) => row.querySelector('[aria-describedby~="sample-hover-card"]') !== null,
  },
});

expect.extend(matchers);

// Testing Library detects held clocks through a global jest, which Bun does not install.
Object.assign(globalThis, { jest });

const reactAsyncWrapper = getConfig().asyncWrapper;
configure({
  asyncWrapper: (wait) => {
    if (jest.isFakeTimers()) {
      configure({ asyncUtilTimeout: 10_000 });
      return reactAsyncWrapper(wait);
    }
    const left = timeLeft();
    if (left === 0) {
      return Promise.reject(
        new Error(
          "a wait or user action began with no time left before its row's deadline, a margin " +
            "before the row's --timeout: refused, so the row ends here, at this line, inside its guard"
        )
      );
    }
    configure({ asyncUtilTimeout: left });
    return reactAsyncWrapper(wait);
  },
});

afterEach(() => {
  cleanup();
  resetWhereThePageLeftIt();
  jest.useRealTimers();
});

// The shared act rule belongs after cleanup, so its failure skips no reset or restore.

installActRule({ roots: [join(import.meta.dir, ".."), join(import.meta.dir, "../../src")] });
