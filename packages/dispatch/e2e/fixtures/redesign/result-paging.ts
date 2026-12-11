import { createIssueArtifact, recordCheckResult, retractCheckResult } from "../../api";
import { asFixtureAgent } from "./shape";

export const RESULT_COUNTS = [50, 51, 55, 63] as const;
export const ELIGIBLE_COMMIT = "a".repeat(40);
export const RETRACTED_COMMIT = "b".repeat(40);

/** Shared checks and immutable observations at, below and beyond the 50-result page. */
export async function seedResultPaging(key: string) {
  const artifact = await createIssueArtifact(key, {
    content: RESULT_COUNTS.map(
      (count) =>
        `:::check{#c-${count} serves="dispatch://${key}/spec#b-r-one dispatch://${key}/spec#b-r-two" surface="browser" when="before_merge" run="synthetic-read"}\nAmber check ${count}.\n:::\n`
    ).join("\n"),
    name: "verification.md",
  });
  const checks = [];
  for (const count of RESULT_COUNTS) {
    const results = [];
    for (let index = 0; index < count; index += 1) {
      const recorded = await recordCheckResult(
        key,
        {
          check: `c-${count}`,
          commit: index === count - 1 ? RETRACTED_COMMIT : ELIGIBLE_COMMIT,
          negative_control: "A missing observation fails the identity comparison.",
          observed: `Amber observation ${count}-${index + 1}.`,
          role: "tester",
          verdict: "pass",
        },
        asFixtureAgent
      );
      results.push(recorded.result);
    }
    const latest = results.at(-1);
    if (latest === undefined) throw new Error("result shape has no latest observation");
    await retractCheckResult(
      latest.id,
      { reason: "Synthetic retracted observation." },
      asFixtureAgent
    );
    checks.push({ block: `c-${count}`, count, remaining: Math.max(0, count - 50), results });
  }
  return { artifact: artifact.artifact, checks, key };
}
