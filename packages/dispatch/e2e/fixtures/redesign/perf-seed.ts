import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  getArtifactBlocks,
  listIssueAsks,
} from "../../api";
import { asFixtureAgent, requirement, seedOwner } from "./shape";

export const PERFORMANCE_COUNTS = {
  statements: 42,
  askBlocks: 11,
  checks: 49,
  planTasks: 26,
  children: 37,
  asks: 34,
  comments: 188,
  roots: 67,
  replies: 120,
  onText: 1,
} as const;

/** The fixed performance shape is separate from the worst-case functional generators. */
export async function seedPerformance() {
  const spec = [
    ...Array.from({ length: PERFORMANCE_COUNTS.statements }, (_, index) =>
      requirement(`r-${index + 1}`, `Amber statement ${index + 1} keeps every word.`)
    ),
    ...Array.from(
      { length: PERFORMANCE_COUNTS.askBlocks },
      (_, index) =>
        `:::ask{#q-${index + 1} urgency="med"}\nWhich synthetic branch ${index + 1} should stand?\n:::\n`
    ),
  ].join("\n");
  const owner = await seedOwner("PERF", spec);
  const verification = await createIssueArtifact(owner.key, {
    content: Array.from(
      { length: PERFORMANCE_COUNTS.checks },
      (_, index) =>
        `:::check{#c-${index + 1} serves="dispatch://${owner.key}/spec#b-r-${(index % 42) + 1}" surface="browser" when="before_merge" run="synthetic-read"}\nBirch check ${index + 1} reads the whole statement.\n:::\n`
    ).join("\n"),
    name: "verification.md",
  });
  const plan = await createIssueArtifact(owner.key, {
    content: Array.from(
      { length: PERFORMANCE_COUNTS.planTasks },
      (_, index) =>
        `:::plan_task{#t-${index + 1} serves="dispatch://${owner.key}/spec#b-r-${(index % 42) + 1}"}\nCedar task ${index + 1} keeps the recorded order.\n:::\n`
    ).join("\n"),
    name: "plan.md",
  });
  const children = [];
  for (let index = 0; index < PERFORMANCE_COUNTS.children; index += 1) {
    children.push(
      await createIssue({
        force: true,
        parent: owner.key,
        project: owner.project,
        title: `Dune child ${index + 1}`,
      })
    );
  }
  for (let index = PERFORMANCE_COUNTS.askBlocks; index < PERFORMANCE_COUNTS.asks; index += 1) {
    await createAsk(
      owner.key,
      { question: `Elm question ${index + 1}?`, urgency: "med" },
      asFixtureAgent
    );
  }
  const roots = [];
  for (let index = 0; index < PERFORMANCE_COUNTS.roots; index += 1) {
    roots.push(await createComment(owner.key, { body: `Fern post ${index + 1} stays whole.` }));
  }
  const replies = [];
  for (let index = 0; index < PERFORMANCE_COUNTS.replies; index += 1) {
    const parent = roots[index % roots.length];
    if (parent === undefined) throw new Error("performance reply has no root");
    replies.push(
      await createComment(owner.key, {
        body: `Grove reply ${index + 1} stays with its root.`,
        reply_to: parent.id,
      })
    );
  }
  const onText = await createComment(owner.key, {
    anchor: { artifact: owner.artifact.id, quote: "Amber statement 1 keeps every word." },
    body: "Heath comment on text.",
  });
  return {
    ...owner,
    asks: await listIssueAsks(owner.key),
    children,
    counts: PERFORMANCE_COUNTS,
    onText,
    plan: plan.artifact,
    replies,
    roots,
    verification: verification.artifact,
    specBlocks: await getArtifactBlocks(owner.artifact.id),
  };
}
