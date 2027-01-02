import { expect, test } from "bun:test";

import { issueTabs } from "./issue-tab-list";

test("the issue row holds a count's place on each tab that can carry one, and a count of 0 leaves it as empty as a count not read yet", () => {
  const counted = (counts: Parameters<typeof issueTabs>[1]) =>
    issueTabs(true, counts)
      .filter((tab) => tab.counted === true)
      .map((tab) => `${tab.id}:${tab.count ?? "-"}`);
  expect(counted({})).toEqual([
    "spec:-",
    "verification:-",
    "decisions:-",
    "plan:-",
    "threads:-",
    "artifacts:-",
  ]);
  expect(counted({ decisions: 0, spec: 4 })).toEqual([
    "spec:4",
    "verification:-",
    "decisions:-",
    "plan:-",
    "threads:-",
    "artifacts:-",
  ]);
  expect(
    issueTabs(true)
      .filter((tab) => tab.counted !== true)
      .map((tab) => tab.id)
  ).toEqual(["dashboard", "conversation", "children", "activity", "collaborators"]);
});
