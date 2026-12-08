import { beforeAll, expect, test } from "bun:test";

import type { Artifact, GatedStep, IssueDetails, Project } from "../../api/types";
import { issue as fixture, specArtifact } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { gatedStepEntries } from "./gated-steps";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const verificationDoc: Artifact = {
  ...specArtifact,
  id: "artifact-3",
  name: "verification.md",
  slug: "verification",
  primary: false,
  role: "verification",
};

/** A root issue on a Dispatch older than document roles: it answers no Verification document id
 *  at all, the way an older server leaves the field off the wire. */
const { verification_artifact_id: _unroled, ...unroledFixture } = fixture;
const olderRoot = {
  ...unroledFixture,
  artifacts: [specArtifact, verificationDoc],
} as IssueDetails;

const root: IssueDetails = { ...olderRoot, verification_artifact_id: "artifact-3" };

const ungated: Project = {
  key: "CORE",
  name: "Core",
  created_at: "2026-09-09T00:00:00Z",
  open_asks: 0,
  gated_steps: [],
  proven_sessions: false,
};

function gating(...gated_steps: GatedStep[]): Project {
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

  expect(gatedStepEntries(gating("criteria", "spec"), child)).toEqual([]);
});

test("an issue whose parent is in another project is a root of its own project and draws its steps", () => {
  // A parent of another project passes nothing on, so the issue stands in its own project's
  // gate as a root does; only a parent of the issue's own project makes it a child.
  const rootUnderAnotherProject: IssueDetails = { ...root, parent: "OTHR-6" };

  // The spec's step comes first, then the rest in the order the deployment published them
  // (`specFirst`, the design's 11.2, Review).
  expect(
    gatedStepEntries(gating("criteria", "spec"), rootUnderAnotherProject).map((entry) => entry.step)
  ).toEqual(["spec", "criteria"]);
  expect(gatedStepEntries(gating("criteria", "spec"), { ...root, parent: "CORE-9" })).toEqual([]);
});

test("neither the unread project nor the unread issue draws a step", () => {
  expect(gatedStepEntries(undefined, root)).toEqual([]);
  expect(gatedStepEntries(gating("spec"), undefined)).toEqual([]);
});

// The project's published steps say which steps the deployment gates, never whether the daemon's
// gate holds a tree on one: a list built from them holds nothing (`holds`), and the issue read's
// own gates are what say it (the rows below).
test("the steps are drawn in the order the deployment published them, not the enumeration's", () => {
  expect(gatedStepEntries(gating("spec", "criteria"), root)).toEqual([
    { step: "spec", label: "Spec", document: specArtifact, holds: false },
    { step: "criteria", label: "Verification", document: verificationDoc, holds: false },
  ]);
});

test("each step names its own document, the Verification document among them", () => {
  // The spec's step leads, whatever place the deployment published it in, and the rest keep
  // the published order (`specFirst`).
  expect(gatedStepEntries(gating("criteria", "spec"), root)).toEqual([
    { step: "spec", label: "Spec", document: specArtifact, holds: false },
    { step: "criteria", label: "Verification", document: verificationDoc, holds: false },
  ]);
});

test("a step the issue holds no document for is drawn with no document", () => {
  const none: IssueDetails = { ...root, verification_artifact_id: "" };

  expect(gatedStepEntries(gating("criteria"), none)).toEqual([
    { step: "criteria", label: "Verification", document: undefined, holds: false },
  ]);
});

test("a step an older server answers no id for at all is drawn with no document", () => {
  expect(gatedStepEntries(gating("criteria"), olderRoot)).toEqual([
    { step: "criteria", label: "Verification", document: undefined, holds: false },
  ]);
});

test("a step word this build has no name for is left out and the rest keep their order", () => {
  // A Dispatch newer than this build may gate another step; the header draws what it knows.
  const newer: Project = {
    ...ungated,
    gated_steps: ["spec", "thresholds", "criteria"] as unknown as GatedStep[],
  };

  expect(gatedStepEntries(newer, root)).toEqual([
    { step: "spec", label: "Spec", document: specArtifact, holds: false },
    { step: "criteria", label: "Verification", document: verificationDoc, holds: false },
  ]);
});

// A Dispatch of the release before may still answer the retired `decisions` step in a project's
// list; the header draws no step for it and asks for no document by that role. The spec's step
// leads the steps it draws (`specFirst`).
test("the retired decisions step is left out and the rest keep their order", () => {
  expect(gatedStepEntries(gating("decisions", "criteria", "spec"), root)).toEqual([
    { step: "spec", label: "Spec", document: specArtifact, holds: false },
    { step: "criteria", label: "Verification", document: verificationDoc, holds: false },
  ]);
});
