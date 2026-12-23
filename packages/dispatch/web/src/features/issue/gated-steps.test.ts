import { expect, test } from "bun:test";

import type { ApprovalGateLine, ArtifactWithTrees, IssueDetails } from "../../api/types";
import { issue as fixture, specArtifact } from "../margin/margin-fixture";
import { gatedStepEntries } from "./gated-steps";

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
    { step: "spec", label: "Spec", document: specArtifact, holds: false },
    { step: "criteria", label: "Verification", document: verificationDoc, holds: false },
  ]);
});

test("each step names its own document, the Verification document among them", () => {
  const entries = gatedStepEntries({ ...root, approval_gate: [criteria, spec] });
  expect(entries).toEqual([
    { step: "criteria", label: "Verification", document: verificationDoc, holds: false },
    { step: "spec", label: "Spec", document: specArtifact, holds: false },
  ]);
  // The gate names the document by id; the full issue artifact (with its review trees) survives.
  expect(entries[0]?.document).toBe(verificationDoc);
});

test("a step the issue holds no document for is drawn with no document", () => {
  const none = { ...root, approval_gate: [{ ...criteria, artifact_id: null }] };
  expect(gatedStepEntries(none)).toEqual([
    { step: "criteria", label: "Verification", document: undefined, holds: false },
  ]);
});

test("a step naming a document absent from the issue read is drawn with no document", () => {
  const missing = { ...root, approval_gate: [{ ...criteria, artifact_id: "not-listed" }] };
  expect(gatedStepEntries(missing)).toEqual([
    { step: "criteria", label: "Verification", document: undefined, holds: false },
  ]);
});

test("a step word this build has no name for is left out and the rest keep their order", () => {
  // A Dispatch newer than this build may gate another step; the header draws what it knows.
  const newer: IssueDetails = {
    ...root,
    approval_gate: [spec, { ...primary, step: "thresholds" }, criteria],
  };

  expect(gatedStepEntries(newer)).toEqual([
    { step: "spec", label: "Spec", document: specArtifact, holds: false },
    { step: "criteria", label: "Verification", document: verificationDoc, holds: false },
  ]);
});

// A step whose design gate holds the tree carries it (the issue read's `design_gates`), so the
// Review group says the tree waits on that step's approval (the design's 11.2, Review; step 9's
// review, fix 13); a gate that holds nothing, or names another step, holds none.
test("a step the tree's gate holds says so, and the others hold nothing", () => {
  const held: IssueDetails = {
    ...root,
    approval_gate: [spec, criteria],
    design_gates: [
      { artifact_id: specArtifact.id, holds: true, step: "spec" },
      { artifact_id: verificationDoc.id, holds: null, step: "criteria" },
    ],
  };
  expect(gatedStepEntries(held).map((entry) => [entry.step, entry.holds])).toEqual([
    ["spec", true],
    ["criteria", false],
  ]);
});
