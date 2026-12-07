import { expect, test } from "bun:test"
import { deployedApprovalReaders } from "@legion/envoy-client/test/approval-readers"

test("every deployed claude-envoy file that parses the approval shapes is an inventory entry's", () => {
  expect(deployedApprovalReaders("claude-envoy").unregistered).toEqual([])
})
