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

/** None, unread, historical, changed-definition and retracted evidence are distinct records. */
export async function seedMissingEvidence(key: string) {
  const artifact = await createIssueArtifact(key, {
    content: EVIDENCE_STATES.map(
      (state) =>
        `:::check{#c-${state} serves="dispatch://${key}/spec#b-r-one" surface="browser" when="before_merge" run="synthetic-read"}\nAmber ${state} evidence.\n:::\n`
    ).join("\n"),
    name: "verification.md",
  });
  const historical = await createNamedVersion(artifact.artifact.id, "Synthetic historical cut");
  const results = [];
  for (const state of ["historical", "out-of-date", "retracted"] as const) {
    const result = await recordCheckResult(
      key,
      {
        check: `c-${state}`,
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
        find: "Amber out-of-date evidence.",
        op: "replace",
        with: "Birch changed-definition evidence.",
      },
    ],
  });
  return { artifact: artifact.artifact, historical, key, results, unreadCheck: "c-unread" };
}
