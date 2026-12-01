import { expect, spyOn, test } from "bun:test";
import { render } from "@testing-library/react";

import { Timestamp } from "./Timestamp";

test("Timestamp renders the current relative label for a frozen clock", () => {
  const now = Date.parse("2026-09-10T12:00:00.000Z");
  const at = new Date(now - 5 * 60_000).toISOString();
  const nowSpy = spyOn(Date, "now").mockReturnValue(now);
  const view = render(<Timestamp at={at} />);

  try {
    const time = view.getByText("5 minutes ago");
    expect(time.tagName).toBe("TIME");
    expect(time.getAttribute("dateTime")).toBe(at);
    expect(time.getAttribute("title")).toBe(new Date(at).toLocaleString());
  } finally {
    view.unmount();
    nowSpy.mockRestore();
  }
});

test("Timestamp reflects a future time as 'in N minutes'", () => {
  const now = Date.parse("2026-09-10T12:00:00.000Z");
  const at = new Date(now + 2 * 60_000).toISOString();
  const nowSpy = spyOn(Date, "now").mockReturnValue(now);
  const view = render(<Timestamp at={at} />);

  try {
    expect(view.getByText("in 2 minutes")).toBeDefined();
  } finally {
    view.unmount();
    nowSpy.mockRestore();
  }
});

// The formatter is made on the first age a page words, not as the module loads: the page's first
// screen on the Evals tab draws no timestamp, and the module is in the entry its boot evaluates.
test("loading the module makes no relative-time formatter; the first age words makes one, and the next none", async () => {
  const Real = Intl.RelativeTimeFormat;
  let made = 0;
  const counted = class extends Real {
    constructor(...args: ConstructorParameters<typeof Real>) {
      super(...args);
      made += 1;
    }
  };
  Reflect.set(Intl, "RelativeTimeFormat", counted);
  try {
    // A copy of the module of its own, since the one this file imports has loaded already.
    const copy: string = "./relative-time.ts?made-at-load";
    const loaded: { relativeTimeLabel: (at: Date, now: number) => string | undefined } =
      await import(copy);
    expect(made).toBe(0);

    const now = Date.parse("2026-09-10T12:00:00.000Z");
    expect(loaded.relativeTimeLabel(new Date(now - 5 * 60_000), now)).toBe("5 minutes ago");
    expect(made).toBe(1);
    expect(loaded.relativeTimeLabel(new Date(now - 2 * 60 * 60_000), now)).toBe("2 hours ago");
    expect(made).toBe(1);
  } finally {
    Reflect.set(Intl, "RelativeTimeFormat", Real);
  }
});
