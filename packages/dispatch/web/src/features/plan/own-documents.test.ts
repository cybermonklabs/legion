import { expect, test } from "bun:test";

import type { Artifact } from "../../api/types";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { ownDocumentRefs } from "./own-documents";

function document(slug: string, extra: Pick<Partial<Artifact>, "primary" | "role"> = {}): Artifact {
  return {
    created_at: "2026-10-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: `artifact-${slug}`,
    issue_key: "CORE-1",
    kind: "doc",
    name: slug,
    primary: false,
    project: "CORE",
    ref_key: `CORE-1/${slug}`,
    session_id: null,
    slug,
    versions: [],
    ...extra,
  };
}

test("the issue's own spec, plan and verification are its own documents, and its notes are not", () => {
  const spec = document("spec-md", { primary: true });
  const plan = document("plan-md", { role: "plan" });
  const verification = document("verification-md", { role: "verification" });
  const chosen = document("widget-work-md");
  const checks = document("checks-md");
  const notes = document("notes-md");
  const issue = {
    ...issueDetails(),
    artifacts: [spec, plan, verification, chosen, checks, notes],
    key: "CORE-1",
    plan_artifact_id: chosen.id,
    primary_artifact_id: spec.id,
    verification_artifact_id: checks.id,
  };
  expect([...ownDocumentRefs(issue, undefined)].sort()).toEqual([
    "dispatch://CORE-1/artifact/checks-md",
    "dispatch://CORE-1/artifact/plan-md",
    "dispatch://CORE-1/artifact/verification-md",
    "dispatch://CORE-1/artifact/widget-work-md",
    "dispatch://CORE-1/spec",
  ]);
});

test("without the issue's read the tab's plan is still its own document", () => {
  expect([...ownDocumentRefs(undefined, document("plan-md"))]).toEqual([
    "dispatch://CORE-1/artifact/plan-md",
  ]);
});
