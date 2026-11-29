import { expect, test } from "bun:test";
import { type DispatchToolSpec, dispatchToolSpecs } from "./dispatch-tools";

for (const name of ["dispatch_review", "dispatch_answer"]) {
  test(`${name} validation rejects non-object inputs without throwing`, () => {
    const spec: DispatchToolSpec | undefined = dispatchToolSpecs.find((spec) => spec.name === name);
    const validation = spec?.validation;
    if (validation === undefined) throw new Error(`no validation for ${name}`);
    for (const value of [null, undefined, false, "text", []]) {
      expect(validation.check(value)).toBe(false);
    }
  });
}

test("a review's owner validation cannot use a ref instead of an issue or project", () => {
  const validation = dispatchToolSpecs.find((spec) => spec.name === "dispatch_review")?.validation;
  if (validation === undefined) throw new Error("no review validation");
  expect(validation.check({ verdict: "approved", ref: "dispatch://DSP-1" })).toBe(false);
  expect(validation.check({ verdict: "approved", issue: "DSP-1" })).toBe(true);
  expect(validation.check({ verdict: "approved", project: "DSP", artifact: "runbook-md" })).toBe(
    true
  );
});
