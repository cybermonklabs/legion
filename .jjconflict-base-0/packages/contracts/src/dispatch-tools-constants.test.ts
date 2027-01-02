import { expect, test } from "bun:test";
import { PRIORITY_SCHEDULING } from "./dispatch-tools-constants";

test("the priority words keep the retirement clause and name the gateway class", () => {
  expect(PRIORITY_SCHEDULING).toContain("Numeric priority does not.");
  expect(PRIORITY_SCHEDULING).toContain("until a later change retires them");
  expect(PRIORITY_SCHEDULING).toContain("P0 work uses the high model-gateway class");
  expect(PRIORITY_SCHEDULING).toContain(
    "A holder's resolved priority decides which cap counts it and which gateway class it gets."
  );
});
