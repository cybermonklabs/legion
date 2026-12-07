import { expect, test } from "bun:test"
import { deployedApprovalReaders } from "@legion/envoy-client/test/approval-readers"

// The approval reader inventory's completeness scan of this package's deployed sources
// (`deployedApprovalReaders`, over `packages/contracts/testdata/approval-readers.json`): each file
// of claude-envoy/src, which the Codex plugin is built from too, that names a contract parser of
// the three shapes is an entry's anchor.
test("every deployed claude-envoy file that parses the approval shapes is an inventory entry's", () => {
  expect(deployedApprovalReaders("claude-envoy").unregistered).toEqual([])
})
