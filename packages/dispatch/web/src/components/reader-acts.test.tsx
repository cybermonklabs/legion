import { expect, test } from "bun:test";
import { act, cleanup, render, renderHook } from "@testing-library/react";

import { READER_ACTS } from "../lib/reader-acts";
import { abortOnReaderAct, useDelayedFocus, useFocusGrant } from "./reader-acts";

for (const type of READER_ACTS) {
  test(`a default focus grant still ends at every ${type}`, () => {
    const view = render(<button type="button">Landing</button>);
    const target = view.getByRole("button", { name: "Landing" });
    const grant = renderHook(useFocusGrant);
    try {
      act(() => {
        grant.result.current.grant(() => true);
        window.dispatchEvent(new Event(type));
        if (grant.result.current.take()) target.focus();
      });
      expect(
        document.activeElement,
        "a default focus grant must still stop at every reader act"
      ).toBe(document.body);
    } finally {
      act(cleanup);
    }
  });
}

test("an opening gesture shares the grant's cancellation and consumption signal", () => {
  const grant = renderHook(useFocusGrant);
  try {
    const expired = grant.result.current.grant();
    expect(expired.aborted).toBe(false);
    act(() => {
      window.dispatchEvent(new Event("wheel"));
    });
    expect(expired.aborted).toBe(true);
    const consumed = grant.result.current.grant();
    expect(grant.result.current.take()).toBe(true);
    expect(consumed.aborted).toBe(true);
    const superseded = grant.result.current.grant();
    grant.result.current.grant();
    expect(superseded.aborted).toBe(true);
  } finally {
    act(cleanup);
  }
});

test("a delayed landing keeps following cancellation and unmount cancellation intact", () => {
  const delayed = renderHook(useDelayedFocus);
  const following = new AbortController();
  const landing = delayed.result.current(() => true, following.signal);
  expect(landing.signal.aborted).toBe(false);
  following.abort();
  expect(landing.signal.aborted).toBe(true);
  const next = delayed.result.current(() => true);
  delayed.unmount();
  expect(next.signal.aborted).toBe(true);
});

test("a reader act calls the abort callback once", () => {
  let ended = 0;
  const landing = abortOnReaderAct(() => {
    ended += 1;
  });
  try {
    expect(ended).toBe(0);
    expect(landing.signal.aborted).toBe(false);
    window.dispatchEvent(new Event("wheel"));
    window.dispatchEvent(new Event("keydown"));
    expect(ended).toBe(1);
  } finally {
    landing.abort();
  }
});
