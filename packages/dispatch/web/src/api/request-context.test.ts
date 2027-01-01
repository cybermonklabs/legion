import { afterEach, expect, spyOn, test } from "bun:test";

import {
  resetWebIdentity,
  WEB_BROWSER_KEY,
  webRequestHeaders,
  webSocketParameters,
} from "./request-context";

const V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

afterEach(() => {
  window.localStorage.removeItem(WEB_BROWSER_KEY);
  resetWebIdentity();
});

const named = () => {
  const headers = webRequestHeaders("background");
  return { browser: headers["Dispatch-Web-Browser"], tab: headers["Dispatch-Web-Tab"] };
};

test("a tab names one browser and one tab on each request and socket, and a second tab names the same browser", () => {
  const first = named();
  expect(first.browser).toMatch(V4);
  expect(first.tab).toMatch(V4);
  expect(first.tab).not.toBe(first.browser);
  expect(named()).toEqual(first);
  expect(webSocketParameters()).toMatchObject({ web_browser: first.browser, web_tab: first.tab });

  resetWebIdentity();

  const second = named();
  expect(second.browser).toBe(first.browser);
  expect(second.tab).not.toBe(first.tab);
});

test("a kept browser identifier of another form is replaced", () => {
  window.localStorage.setItem(WEB_BROWSER_KEY, "alice@example.com");
  const { browser } = named();
  expect(browser).toMatch(V4);
  expect(window.localStorage.getItem(WEB_BROWSER_KEY)).toBe(browser);
});

test("a page whose browser refuses it storage names one browser for its life", () => {
  const refused = () => {
    throw new DOMException("The operation is insecure.", "SecurityError");
  };
  const reads = spyOn(Storage.prototype, "getItem").mockImplementation(refused);
  const writes = spyOn(Storage.prototype, "setItem").mockImplementation(refused);
  try {
    const first = named();
    expect(first.browser).toMatch(V4);
    expect(named()).toEqual(first);
  } finally {
    reads.mockRestore();
    writes.mockRestore();
  }
});
