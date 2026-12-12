import { expect, test } from "bun:test";

import type { ApprovalGateLine, ArtifactWithTrees, IssueDetails } from "../../api/types";
import { issue as fixture, specArtifact } from "../margin/margin-fixture";
import { gatedStepEntries, type StepEntry } from "./gated-steps";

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
  artifacts: [specArtifact, verificationDoc],
};

const primary: ApprovalGateLine = { approval: null, artifact_id: specArtifact.id };
const spec: ApprovalGateLine = { ...primary, step: "spec" };
const criteria: ApprovalGateLine = {
  approval: null,
  artifact_id: verificationDoc.id,
  step: "criteria",
};
const specEntry: StepEntry = {
  document: specArtifact,
  holds: false,
  label: "Spec",
  step: "spec",
};
const criteriaEntry: StepEntry = {
  document: verificationDoc,
  holds: false,
  label: "Verification",
  step: "criteria",
};

test("a gate with only the unnamed primary document draws no steps", () => {
  expect(gatedStepEntries({ ...root, approval_gate: [primary] })).toEqual([]);
});

test("an empty gate draws no steps", () => {
  expect(gatedStepEntries({ ...root, approval_gate: [] })).toEqual([]);
});

test("a child with only an unnamed primary gate draws no steps", () => {
  const child: IssueDetails = { ...root, approval_gate: [primary], parent: "CORE-9" };
  expect(gatedStepEntries(child)).toEqual([]);
});

test("an issue whose parent is in another project is a root of its own project and draws its steps", () => {
  // A parent of another project passes nothing on, so the issue stands in its own project's
  // gate as a root does; only a parent of the issue's own project makes it a child.
  const rootUnderAnotherProject: IssueDetails = {
    ...root,
    approval_gate: [criteria, spec],
    parent: "OTHR-6",
  };
  expect(gatedStepEntries(rootUnderAnotherProject).map((entry) => entry.step)).toEqual([
    "criteria",
    "spec",
  ]);
});

test("an older issue read with no gate and an unread issue draw no steps", () => {
  expect(gatedStepEntries(root)).toEqual([]);
  expect(gatedStepEntries(undefined)).toEqual([]);
});

test("the steps are drawn in the order the deployment published them, not the enumeration's", () => {
  expect(gatedStepEntries({ ...root, approval_gate: [spec, criteria] })).toEqual([
    specEntry,
    criteriaEntry,
  ]);
});

test("each step names its own document, the Verification document among them", () => {
  const entries = gatedStepEntries({ ...root, approval_gate: [criteria, spec] });
  expect(entries).toEqual([criteriaEntry, specEntry]);
  // The gate names the document by id; the full issue artifact (with its review trees) survives.
  expect(entries[0]?.document).toBe(verificationDoc);
});

test("a step the issue holds no document for is drawn with no document", () => {
  const none = { ...root, approval_gate: [{ ...criteria, artifact_id: null }] };
  expect(gatedStepEntries(none)).toEqual([{ ...criteriaEntry, document: undefined }]);
});

test("a step naming a document absent from the issue read is drawn with no document", () => {
  const missing = { ...root, approval_gate: [{ ...criteria, artifact_id: "not-listed" }] };
  expect(gatedStepEntries(missing)).toEqual([{ ...criteriaEntry, document: undefined }]);
});

test("a step word this build has no name for is left out and the rest keep their order", () => {
  // A Dispatch newer than this build may gate another step; the header draws what it knows.
  const newer: IssueDetails = {
    ...root,
    approval_gate: [spec, { ...primary, step: "thresholds" }, criteria],
  };
  expect(gatedStepEntries(newer)).toEqual([specEntry, criteriaEntry]);
});

test("the retired decisions step is left out and the rest keep their published order", () => {
  expect(
    gatedStepEntries({
      ...root,
      approval_gate: [{ ...primary, step: "decisions" }, criteria, spec],
    })
  ).toEqual([criteriaEntry, specEntry]);
});

test("only matching issue gates hold a supplied approval step", () => {
  expect(
    gatedStepEntries({
      ...root,
      approval_gate: [criteria, spec],
      design_gates: [{ step: "spec", artifact_id: specArtifact.id, holds: true }],
    })
  ).toEqual([criteriaEntry, { ...specEntry, holds: true }]);
});

test("a held child keeps its supplied named approval step", () => {
  expect(
    gatedStepEntries({
      ...root,
      parent: "CORE-9",
      approval_gate: [spec],
      design_gates: [{ step: "spec", artifact_id: specArtifact.id, holds: true }],
    })
  ).toEqual([{ ...specEntry, holds: true }]);
});

test("design gates alone never manufacture approval steps", () => {
  expect(
    gatedStepEntries({
      ...root,
      design_gates: [{ step: "spec", artifact_id: specArtifact.id, holds: true }],
    })
  ).toEqual([]);
});
