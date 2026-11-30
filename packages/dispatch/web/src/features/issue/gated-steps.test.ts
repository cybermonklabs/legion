import { beforeAll, expect, test } from "bun:test";

import type { ArtifactV2, GatedStep, IssueDetails, ProjectV2 } from "../../api/types";
import { issue as fixture, specArtifact } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { gatedStepEntries } from "./gated-steps";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const decisionsDoc: ArtifactV2 = {
  ...specArtifact,
  id: "artifact-2",
  name: "decisions.md",
  slug: "decisions",
  primary: false,
  role: "decisions",
};

const verificationDoc: ArtifactV2 = {
  ...specArtifact,
  id: "artifact-3",
  name: "verification.md",
  slug: "verification",
  primary: false,
  role: "verification",
};

/** A root issue on a Dispatch older than the design gate's steps: it answers no decisions
 *  document id at all, the way an older server leaves the field off the wire. */
const olderRoot: IssueDetails = {
  ...fixture,
  artifacts: [specArtifact, decisionsDoc, verificationDoc],
  verification_artifact_id: "artifact-3",
};

const root: IssueDetails = { ...olderRoot, decisions_artifact_id: "artifact-2" };

const ungated: ProjectV2 = {
  key: "CORE",
  name: "Core",
  created_at: "2026-09-09T00:00:00Z",
  open_asks: 0,
  gated_steps: [],
  proven_sessions: false,
};

function gating(...gated_steps: GatedStep[]): ProjectV2 {
  return { ...ungated, gated_steps };
}

test("a project whose deployment published no gated steps draws none", () => {
  expect(gatedStepEntries(ungated, root)).toEqual([]);
});

test("a project that gates nothing draws none", () => {
  expect(gatedStepEntries(gating(), root)).toEqual([]);
});

test("an issue that is not its tree's root draws none, whatever its project gates", () => {
  const child: IssueDetails = { ...root, parent: "CORE-9" };

  expect(gatedStepEntries(gating("decisions", "spec"), child)).toEqual([]);
});

test("an issue whose parent is in another project is a root of its own project and draws its steps", () => {
  // A parent of another project passes nothing on, so the issue stands in its own project's
  // gate as a root does; only a parent of the issue's own project makes it a child.
  const rootUnderAnotherProject: IssueDetails = { ...root, parent: "OTHR-6" };

  expect(
    gatedStepEntries(gating("decisions", "spec"), rootUnderAnotherProject).map(
      (entry) => entry.step
    )
  ).toEqual(["decisions", "spec"]);
  expect(gatedStepEntries(gating("decisions", "spec"), { ...root, parent: "CORE-9" })).toEqual([]);
});

test("neither the unread project nor the unread issue draws a step", () => {
  expect(gatedStepEntries(undefined, root)).toEqual([]);
  expect(gatedStepEntries(gating("spec"), undefined)).toEqual([]);
});

test("the steps are drawn in the order the deployment published them, not the enumeration's", () => {
  expect(gatedStepEntries(gating("spec", "decisions"), root)).toEqual([
    { step: "spec", label: "Spec", document: specArtifact },
    { step: "decisions", label: "Decisions", document: decisionsDoc },
  ]);
});

test("each step names its own document, the Verification document among them", () => {
  expect(gatedStepEntries(gating("decisions", "criteria", "spec"), root)).toEqual([
    { step: "decisions", label: "Decisions", document: decisionsDoc },
    { step: "criteria", label: "Verification", document: verificationDoc },
    { step: "spec", label: "Spec", document: specArtifact },
  ]);
});

test("a step the issue holds no document for is drawn with no document", () => {
  const none: IssueDetails = { ...root, decisions_artifact_id: "" };

  expect(gatedStepEntries(gating("decisions"), none)).toEqual([
    { step: "decisions", label: "Decisions", document: undefined },
  ]);
});

test("a step an older server answers no id for at all is drawn with no document", () => {
  expect(gatedStepEntries(gating("decisions"), olderRoot)).toEqual([
    { step: "decisions", label: "Decisions", document: undefined },
  ]);
});

test("a step word this build has no name for is left out and the rest keep their order", () => {
  // A Dispatch newer than this build may gate a fourth step; the header draws what it knows.
  const newer: ProjectV2 = {
    ...ungated,
    // The project read names its steps as plain words, a word this build has no name for among them.
    gated_steps: ["spec", "thresholds", "decisions"],
  };

  expect(gatedStepEntries(newer, root)).toEqual([
    { step: "spec", label: "Spec", document: specArtifact },
    { step: "decisions", label: "Decisions", document: decisionsDoc },
  ]);
});
