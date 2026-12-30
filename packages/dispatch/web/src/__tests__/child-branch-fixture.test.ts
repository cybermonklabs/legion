import { expect, test } from "bun:test";

import type { IssueDetails } from "../api/types";
import issueBody from "../features/dashboard/fixtures/issue.json";
import { childBranchPage } from "./child-branch-fixture";

test("the child branch page of captured children that hold no blockers gives each child an empty blocker list", () => {
  const issue = issueBody as unknown as IssueDetails;
  const children = issue.children ?? [];
  expect(
    children.map((child) => "blockers" in child),
    "the captured issue no longer holds seven children without blockers"
  ).toEqual([false, false, false, false, false, false, false]);
  const page = childBranchPage(issue.key, children);
  expect(page.nodes.map((node) => node.id)).toEqual(children.map((child) => child.key));
  expect(page.nodes.map((node) => node.child?.blockers)).toEqual(children.map(() => []));
});
