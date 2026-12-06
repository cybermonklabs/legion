import { expect, test } from "bun:test";

import { holdWhereItStands } from "./hold-where-it-stands";

// The address's row and group have separate hold refs. Either can finish first: anchoring stays
// off until both have ended, then returns to the value before the first, not the second's none.
test("overlapping holds restore anchoring after both end, in either order", () => {
  const page = document.documentElement.style;
  const before = page.overflowAnchor;
  const item = document.createElement("div");
  const first: { current: AbortController | undefined } = { current: undefined };
  const second: { current: AbortController | undefined } = { current: undefined };
  try {
    for (const newerFirst of [true, false]) {
      for (const initial of ["", "auto", "none"]) {
        page.overflowAnchor = initial;
        holdWhereItStands(item, first);
        holdWhereItStands(item, second);
        expect(page.overflowAnchor).toBe("none");
        const [early, late] = newerFirst ? [second, first] : [first, second];
        early.current?.abort();
        expect(page.overflowAnchor, "one hold still runs").toBe("none");
        late.current?.abort();
        expect(page.overflowAnchor, "both holds ended").toBe(initial);
      }
    }
  } finally {
    first.current?.abort();
    second.current?.abort();
    page.overflowAnchor = before;
  }
});
