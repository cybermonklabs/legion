import { expect, test } from "bun:test";
import { act, cleanup, render, renderHook } from "@testing-library/react";

import { abortOnReaderAct, READER_ACTS, useDelayedFocus, useFocusGrant } from "./reader-acts";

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

test("an accepted act keeps only its pending grant, and an outside act ends it permanently", () => {
  const grant = renderHook(useFocusGrant);
  try {
    act(() => {
      grant.result.current.grant(
        () => true,
        (event) => event.type === "pointerdown"
      );
      window.dispatchEvent(new Event("pointerdown"));
    });
    expect(grant.result.current.take()).toBe(true);
    expect(grant.result.current.take()).toBe(false);
    act(() => {
      grant.result.current.grant(
        () => true,
        (event) => event.type === "pointerdown"
      );
      window.dispatchEvent(new Event("wheel"));
      window.dispatchEvent(new Event("pointerdown"));
    });
    expect(grant.result.current.take(), "an accepted act must never revive an aborted grant").toBe(
      false
    );
  } finally {
    act(cleanup);
  }
});

test("accepting an act leaves the delayed landing's focus-leaving watch intact", () => {
  const view = render(<button type="button">Outside</button>);
  const outside = view.getByRole("button", { name: "Outside" });
  const grant = renderHook(useFocusGrant);
  try {
    act(() => {
      grant.result.current.grant(undefined, () => true);
      window.dispatchEvent(new Event("pointerdown"));
      outside.focus();
    });
    expect(grant.result.current.take(), "an accepted act must not bypass outside focus").toBe(
      false
    );
    expect(document.activeElement).toBe(outside);
  } finally {
    act(cleanup);
  }
});

test("an accepted act leaves following cancellation and unmount cancellation intact", () => {
  const delayed = renderHook(useDelayedFocus);
  const following = new AbortController();
  const landing = delayed.result.current(
    () => true,
    following.signal,
    () => true
  );
  act(() => {
    window.dispatchEvent(new Event("pointerdown"));
  });
  expect(landing.signal.aborted).toBe(false);
  following.abort();
  expect(landing.signal.aborted).toBe(true);
  const next = delayed.result.current(
    () => true,
    undefined,
    () => true
  );
  delayed.unmount();
  expect(next.signal.aborted).toBe(true);
});

test("accepting an act neither calls the abort callback nor leaves it live after cancellation", () => {
  let ended = 0;
  const landing = abortOnReaderAct(
    () => {
      ended += 1;
    },
    (event) => event.type === "pointerdown"
  );
  try {
    window.dispatchEvent(new Event("pointerdown"));
    expect(ended).toBe(0);
    expect(landing.signal.aborted).toBe(false);
    window.dispatchEvent(new Event("wheel"));
    window.dispatchEvent(new Event("keydown"));
    expect(ended).toBe(1);
  } finally {
    landing.abort();
  }
});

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
