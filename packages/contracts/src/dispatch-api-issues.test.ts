import { expect, test } from "bun:test";
import { IssueEventChangesSchema } from "./dispatch-api-issues";
import type { paths } from "./dispatch-api-v2";

const receipt = {
  operation: "b0b9c33b-5a5b-462e-b785-6a4225da2ee0",
  session: "ses-architect",
  block_id: "",
  tree: "ACME-1",
  kind: "takeover",
  revision: 1,
  issues: ["ACME-2"],
} as const;

test("the takeover route and issue event carry the same complete receipt", () => {
  type Answer =
    paths["/api/v2/issues/{key}/takeovers"]["post"]["responses"][200]["content"]["application/json"];
  const body: Answer["taken_over"] = { ...receipt, issues: ["ACME-2"] };
  expect(IssueEventChangesSchema.parse({ taken_in: body }).taken_in).toEqual(body);
});

test("a takeover receipt must identify the issues whose management moved", () => {
  const { issues: _issues, ...incomplete } = receipt;
  expect(IssueEventChangesSchema.safeParse({ taken_in: incomplete }).success).toBe(false);
});
