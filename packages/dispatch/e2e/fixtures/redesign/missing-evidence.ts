import {
  createIssueArtifact,
  createNamedVersion,
  editArtifact,
  recordCheckResult,
  retractCheckResult,
} from "../../api";
import { asFixtureAgent } from "./shape";

export const EVIDENCE_STATES = [
  "none",
  "unread",
  "historical",
  "out-of-date",
  "retracted",
] as const;

type EvidenceState = (typeof EVIDENCE_STATES)[number];

const checkBlock = (state: EvidenceState) => `c-${state}`;
const checkWords = (state: EvidenceState) => `Amber ${state} evidence.`;

/** The one check whose words change after the named cut, and the words that replace them. */
const CHANGED_STATE: EvidenceState = "out-of-date";
const CHANGED_WORDS = "Birch changed-definition evidence.";

/** None, unread, historical, changed-definition and retracted evidence are distinct records. */
export async function seedMissingEvidence(key: string) {
  const artifact = await createIssueArtifact(key, {
    content: EVIDENCE_STATES.map(
      (state) =>
        `:::check{#${checkBlock(state)} serves="dispatch://${key}/spec#b-r-one" surface="browser" when="before_merge" run="synthetic-read"}\n${checkWords(state)}\n:::\n`
    ).join("\n"),
    name: "verification.md",
  });
  const historical = await createNamedVersion(artifact.artifact.id, "Synthetic historical cut");
  const results = [];
  for (const state of ["historical", "out-of-date", "retracted"] as const) {
    const result = await recordCheckResult(
      key,
      {
        check: checkBlock(state),
        commit: "c".repeat(40),
        negative_control: "Missing evidence cannot pass.",
        observed: `Synthetic ${state} observation.`,
        role: "tester",
        verdict: "pass",
      },
      asFixtureAgent
    );
    results.push(result.result);
    if (state === "retracted")
      await retractCheckResult(
        result.result.id,
        { reason: "Synthetic wrong observation." },
        asFixtureAgent
      );
  }
  await editArtifact(artifact.artifact.id, {
    ops: [
      {
        find: checkWords(CHANGED_STATE),
        op: "replace",
        with: CHANGED_WORDS,
      },
    ],
  });
  return {
    artifact: artifact.artifact,
    // The check the edit above rewrote: its stored block, its words at the named cut
    // (`historical`) and the words that replaced them after it.
    changed: {
      block: checkBlock(CHANGED_STATE),
      atCut: checkWords(CHANGED_STATE),
      afterCut: CHANGED_WORDS,
    },
    historical,
    key,
    results,
    unreadCheck: checkBlock("unread"),
  };
}
