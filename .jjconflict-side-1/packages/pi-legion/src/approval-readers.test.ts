import { expect, test } from "bun:test";
import { deployedApprovalReaders } from "@legion/envoy-client/test/approval-readers";

test("every deployed pi-legion file that parses the approval shapes is an inventory entry's, and no anchor there is dead", () => {
  const { unregistered, deadAnchors } = deployedApprovalReaders("pi-legion");
  expect(unregistered).toEqual([]);
  expect(deadAnchors).toEqual([]);
});
