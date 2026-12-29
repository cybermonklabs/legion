import { expect, test } from "bun:test";

import { runningPage } from "../__tests__/running-page";
import { runningBuild } from "./build";

test("a built page's build is its entry chunk", () => {
  const other = runningPage("/assets/vendor-abc123.js");
  const entry = runningPage("/assets/index-DlehwQaL.js?v=1");
  try {
    expect(runningBuild()).toBe("/assets/index-DlehwQaL.js");
  } finally {
    other.remove();
    entry.remove();
  }
});

test("a page that names no entry chunk is the build id Vite defines", () => {
  const globals = globalThis as { __DISPATCH_BUILD__?: string };
  globals.__DISPATCH_BUILD__ = "dev-build";
  const devScript = runningPage("/src/main.tsx");
  try {
    expect(runningBuild()).toBe("dev-build");
  } finally {
    devScript.remove();
    Reflect.deleteProperty(globals, "__DISPATCH_BUILD__");
  }
});

test("a page with neither names no build", () => {
  expect(runningBuild()).toBe("");
});
