import { expect, test } from "bun:test";
import type { Selection } from "../../../../shared/contract";
import overview from "./index";

const window = { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" };

// Fails if the Overview keeps an experiments selection, whose figures the Experiment page shows,
// or sends any other scope away from the stuck list.
test("the Overview sends only an experiments selection to the Experiment page", () => {
  const redirect = (scope: Selection["scope"]) => overview.redirect?.({ scope, window });
  expect(redirect({ kind: "experiments", ids: ["wren-one"] })).toBe("/experiment");
  expect(redirect({ kind: "all" })).toBeUndefined();
  expect(redirect({ kind: "project", project: "DEMO" })).toBeUndefined();
  expect(redirect({ kind: "roots", roots: ["DEMO-3"] })).toBeUndefined();
});
