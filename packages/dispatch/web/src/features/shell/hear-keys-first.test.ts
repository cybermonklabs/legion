import { expect, jest, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";

import { beginRead, endRead, READS_QUIET_MS } from "../../lib/read-observation";

function press(key: string): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key });
  document.body.dispatchEvent(event);
  return event;
}

test("a page that loads again without the document says why the keys do nothing, and a click lets them act", async () => {
  window.sessionStorage.setItem(
    "dispatch.typing-hold",
    JSON.stringify({ address: window.location.pathname, document: "artifact-1" })
  );
  await import("../doc/lost-document-line");
  jest.useFakeTimers();
  await import("./hear-keys-first");
  const region = await waitFor(() => {
    const found = document.body.querySelector(":scope > [aria-live]");
    if (found === null) throw new Error("the page has no region for the line");
    return found;
  });
  expect(region.textContent, "before the first held key").toBe("");
  expect(press("2").defaultPrevented).toBe(true);
  expect(screen.getByRole("status").textContent).toStartWith("The text is coming back.");

  endRead(beginRead("/api/v1/issues/CORE-1"), 1);
  jest.advanceTimersByTime(READS_QUIET_MS + 500);
  expect(screen.getByRole("status").textContent).toStartWith("This document takes no text now.");
  beginRead("/version.json");
  press("2");
  expect(screen.getByRole("status").textContent).toStartWith("This document takes no text now.");
  document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
  expect(screen.queryByRole("status")).toBeNull();
  expect(press("2").defaultPrevented).toBe(false);
  expect(region.isConnected).toBe(false);
});
