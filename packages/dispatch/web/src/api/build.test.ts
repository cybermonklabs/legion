import { expect, test } from "bun:test";

import { runningBuild } from "./build";

/** Appends a script element whose source is `src`, as a page's `index.html` names its chunks;
 *  remove it when the row ends. */
function pageScript(src: string): HTMLScriptElement {
  const script = document.createElement("script");
  script.type = "application/json";
  script.src = src;
  document.head.append(script);
  return script;
}

// The page names its build by the entry chunk its index.html loads, the value Dispatch's build
// registry and `GET /api/v1/dashboard/builds` name a build by; any other script is not the build.
test("a built page's build is its entry chunk", () => {
  const other = pageScript("/assets/vendor-abc123.js");
  const entry = pageScript("/assets/index-DlehwQaL.js?v=1");
  try {
    expect(runningBuild()).toBe("/assets/index-DlehwQaL.js");
  } finally {
    other.remove();
    entry.remove();
  }
});

// Vite's dev server loads /src/main.tsx and names no entry chunk; its build id stands in.
test("a page that names no entry chunk is the build id Vite defines", () => {
  const globals = globalThis as { __DISPATCH_BUILD__?: string };
  globals.__DISPATCH_BUILD__ = "dev-build";
  const devScript = pageScript("/src/main.tsx");
  try {
    expect(runningBuild()).toBe("dev-build");
  } finally {
    devScript.remove();
    Reflect.deleteProperty(globals, "__DISPATCH_BUILD__");
  }
});

// bun's test runner defines no build id: such a page names no build rather than failing.
test("a page with neither names no build", () => {
  expect(runningBuild()).toBe("");
});
