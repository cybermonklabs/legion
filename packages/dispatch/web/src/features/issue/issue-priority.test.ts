import { expect, test } from "bun:test";

import { issuePriority } from "./issue-priority";

test("a view with no inherited fields works at none, and a row Dispatch answers at what it inherits", () => {
  expect(issuePriority({ priority: null }), "a view with no inherited fields").toEqual({
    from: null,
    level: null,
    own: null,
  });
  expect(
    issuePriority({ priority: null, priority_from: "ACME-1", resolved_priority: 0 }),
    "an inherited P0"
  ).toEqual({ from: "ACME-1", level: 0, own: null });
});
