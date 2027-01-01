import { expect, jest, test } from "bun:test";
import { render } from "@testing-library/react";

import { onFakeClock } from "../../__tests__/fake-clock";
import { relativeTimeLabel } from "../../components/list/relative-time";
import { RefRowDetail } from "./RefPickerList";
import type { RefPickerRow } from "./ref-picker";

const NOW = Date.parse("2026-12-06T12:00:00Z");
const SEEN = new Date(NOW - 60_000).toISOString();

function row(): RefPickerRow {
  return {
    detail: "Worker",
    id: "s-1",
    kind: "session",
    label: "s-1",
    reference: "dispatch://agent/s-1",
    seen: SEEN,
  };
}

test("a row's seen words and its title read the clock at each drawing, before and after the clock moves on", async () => {
  await onFakeClock(async () => {
    jest.setSystemTime(NOW);
    const view = render(<RefRowDetail row={row()} />);
    try {
      const before = relativeTimeLabel(new Date(SEEN), NOW);
      expect(view.container.querySelector("time")?.textContent).toBe(before);
      expect(view.container.querySelector("[title]")?.getAttribute("title")).toBe(
        `Worker · ${before}`
      );
      jest.setSystemTime(NOW + 9 * 60_000);
      view.rerender(<RefRowDetail row={row()} />);
      const after = relativeTimeLabel(new Date(SEEN), NOW + 9 * 60_000);
      expect(after).not.toBe(before);
      expect(view.container.querySelector("time")?.textContent).toBe(after);
      expect(view.container.querySelector("[title]")?.getAttribute("title")).toBe(
        `Worker · ${after}`
      );
    } finally {
      view.unmount();
    }
  });
});

test("a row with no sighting draws its detail alone, with no time", () => {
  const view = render(<RefRowDetail row={{ ...row(), seen: undefined }} />);
  try {
    expect(view.container.querySelector("time")).toBeNull();
    expect(view.container.textContent).toBe("Worker");
  } finally {
    view.unmount();
  }
});
