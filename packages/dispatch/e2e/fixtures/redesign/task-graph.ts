import { createIssue, createIssueArtifact } from "../../api";

export const TASK_COUNT = 141;
export const NEEDS_EDGE_COUNT = 250;
export const TASK_CHAIN_LENGTH = 43;

export function taskGraph(key: string) {
  const reference = (id: string) => `dispatch://${key}/artifact/plan-md#b-${id}`;
  const tasks = Array.from({ length: 140 }, (_, index) => {
    const number = index + 1;
    const needs =
      number > 1 && number <= 43
        ? [`t${number - 1}`]
        : number === 44
          ? ["t45"]
          : number === 45
            ? ["t46"]
            : number === 46
              ? ["t44"]
              : number >= 47
                ? ["t1", "t2", ...(number < 64 ? ["t3"] : [])]
                : [];
    return {
      id: `t${number}`,
      needs,
      parent: number === 140 ? "t139" : null,
      words: `Synthetic task ${number}.`,
    };
  });
  const markdown = tasks
    .map(
      (task) =>
        `:::plan_task{#${task.id} serves="dispatch://${key}/spec#b-r-one"${task.needs.length === 0 ? "" : ` needs="${task.needs.map(reference).join(" ")}"`}${task.parent === null ? "" : ` parent="${reference(task.parent)}"`}}\n${task.words}\n:::\n`
    )
    .join("\n");
  return { chain: tasks.slice(0, 43), cycle: ["t44", "t45", "t46"], markdown, tasks };
}

/** The supplied lifecycle writer must be the tested owner mode's supported product writer. */
export async function seedTaskGraph(
  key: string,
  project: string,
  overtake: (issue: string, reference: string) => Promise<void>
) {
  const shape = taskGraph(key);
  const plan = await createIssueArtifact(key, { content: shape.markdown, name: "plan.md" });
  const child = await createIssue({
    force: true,
    parent: key,
    project,
    title: "Synthetic descendant work",
  });
  const descendant = await createIssueArtifact(child.key, {
    content: `:::plan_task{#t1 serves="dispatch://${key}/spec#b-r-one"}\nSynthetic descendant with a shared block id.\n:::\n`,
    name: "plan.md",
  });
  await overtake(key, `dispatch://${key}/artifact/${plan.artifact.slug}#b-t139`);
  return {
    ...shape,
    child,
    descendant: descendant.artifact,
    key,
    plan: plan.artifact,
    total: TASK_COUNT,
  };
}
