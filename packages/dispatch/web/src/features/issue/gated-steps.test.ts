import { expect, test } from "bun:test";

import type { ApprovalGateLine, ArtifactWithTrees, IssueDetails } from "../../api/types";
import { issue as fixture, specArtifact } from "../margin/margin-fixture";
import { gatedStepEntries } from "./gated-steps";

const decisionsDoc: ArtifactWithTrees = {
  ...specArtifact,
  id: "artifact-2",
  name: "decisions.md",
  slug: "decisions",
  primary: false,
  role: "decisions",
};

const verificationDoc: ArtifactWithTrees = {
  ...specArtifact,
  id: "artifact-3",
  name: "verification.md",
  slug: "verification",
  primary: false,
  role: "verification",
};

const root: IssueDetails = {
  ...fixture,
  artifacts: [specArtifact, decisionsDoc, verificationDoc],
};

const primary: ApprovalGateLine = { approval: null, artifact_id: specArtifact.id };
const spec: ApprovalGateLine = { ...primary, step: "spec" };
const decisions: ApprovalGateLine = {
  approval: null,
  artifact_id: decisionsDoc.id,
  step: "decisions",
};
const criteria: ApprovalGateLine = {
  approval: null,
  artifact_id: verificationDoc.id,
  step: "criteria",
};

test("a gate with only the unnamed primary document draws no steps", () => {
  expect(gatedStepEntries({ ...root, approval_gate: [primary] })).toEqual([]);
});

test("an empty gate draws no steps", () => {
  expect(gatedStepEntries({ ...root, approval_gate: [] })).toEqual([]);
});

test("an issue that is not its tree's root draws none, whatever its project gates", () => {
  const child: IssueDetails = { ...root, approval_gate: [primary], parent: "CORE-9" };

  expect(gatedStepEntries(child)).toEqual([]);
});

test("an issue whose parent is in another project is a root of its own project and draws its steps", () => {
  // A parent of another project passes nothing on, so the issue stands in its own project's
  // gate as a root does; only a parent of the issue's own project makes it a child.
  const rootUnderAnotherProject: IssueDetails = {
    ...root,
    approval_gate: [decisions, spec],
    parent: "OTHR-6",
  };
  expect(gatedStepEntries(rootUnderAnotherProject).map((entry) => entry.step)).toEqual([
    "decisions",
    "spec",
  ]);
});

test("an older issue read with no gate and an unread issue draw no steps", () => {
  expect(gatedStepEntries(root)).toEqual([]);
  expect(gatedStepEntries(undefined)).toEqual([]);
});

test("the steps are drawn in the order the deployment published them, not the enumeration's", () => {
  expect(gatedStepEntries({ ...root, approval_gate: [spec, decisions] })).toEqual([
    { step: "spec", label: "Spec", document: specArtifact },
    { step: "decisions", label: "Decisions", document: decisionsDoc },
  ]);
});

test("each step names its own document, the Verification document among them", () => {
  const entries = gatedStepEntries({ ...root, approval_gate: [decisions, criteria, spec] });
  expect(entries).toEqual([
    { step: "decisions", label: "Decisions", document: decisionsDoc },
    { step: "criteria", label: "Verification", document: verificationDoc },
    { step: "spec", label: "Spec", document: specArtifact },
  ]);
  // The gate names the document by id; the full issue artifact (with its review trees) survives.
  expect(entries[0]?.document).toBe(decisionsDoc);
});

test("a step the issue holds no document for is drawn with no document", () => {
  const none = { ...root, approval_gate: [{ ...decisions, artifact_id: null }] };
  expect(gatedStepEntries(none)).toEqual([
    { step: "decisions", label: "Decisions", document: undefined },
  ]);
});

test("a step naming a document absent from the issue read is drawn with no document", () => {
  const missing = { ...root, approval_gate: [{ ...decisions, artifact_id: "not-listed" }] };
  expect(gatedStepEntries(missing)).toEqual([
    { step: "decisions", label: "Decisions", document: undefined },
  ]);
});

test("a step word this build has no name for is left out and the rest keep their order", () => {
  // A Dispatch newer than this build may gate a fourth step; the header draws what it knows.
  const newer: IssueDetails = {
    ...root,
    approval_gate: [spec, { ...primary, step: "thresholds" }, decisions],
  };

  expect(gatedStepEntries(newer)).toEqual([
    { step: "spec", label: "Spec", document: specArtifact },
    { step: "decisions", label: "Decisions", document: decisionsDoc },
  ]);
});
