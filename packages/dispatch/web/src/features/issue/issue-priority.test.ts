import { expect, test } from "bun:test";

import { issuePriority } from "./issue-priority";

// A view the page makes with no issue row behind it carries no inherited field: an Inbox Agent
// row (`rowPriority`) and an issue page whose issue is not read yet hand `issuePriority`
// `{ priority: null }`. It works at none, from nowhere, while a row Dispatch answers, which
// carries both fields, works at the priority it inherits, from the issue that holds it.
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
