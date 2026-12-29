import { z } from "zod";
import { issueKey, nonEmpty } from "./record-values";

export const PlanTask = z.strictObject({
  id: z.string(),
  steps: z.string().nullable(),
  parent: z.string().nullable(),
  body: z.string(),
});
export type PlanTask = z.infer<typeof PlanTask>;

export const StoredText = z.strictObject({
  artifact: nonEmpty,
  issue: issueKey,
  name: nonEmpty,
  reference: nonEmpty.nullable(),
  markdown: z.string(),
  planTasks: z.array(PlanTask),
});
export type StoredText = z.infer<typeof StoredText>;

export type TextBlock = {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
  readonly markdown: string;
  readonly attributes?: readonly { readonly name: string; readonly value: string | number }[];
};

const holds = (outer: TextBlock, inner: TextBlock) =>
  outer.from <= inner.from && inner.to <= outer.to;

export function planTasks(blocks: readonly TextBlock[]): PlanTask[] {
  return blocks.flatMap((task) => {
    if (task.type !== "plan_task") return [];
    const held = blocks
      .filter((block) => block !== task && holds(task, block))
      .sort((a, b) => a.from - b.from || b.to - a.to);
    const body: string[] = [];
    let nested: TextBlock | undefined;
    for (const [index, block] of held.entries()) {
      if (nested !== undefined && holds(nested, block)) continue;
      if (block.type === "plan_task") {
        nested = block;
        continue;
      }
      const next = held[index + 1];
      if (next === undefined || !holds(block, next)) body.push(block.markdown);
    }
    const attributes = new Map(task.attributes?.map((each) => [each.name, String(each.value)]));
    return [
      {
        id: task.id,
        steps: attributes.get("steps") ?? null,
        parent: attributes.get("parent") ?? null,
        body: body.join("\n\n"),
      },
    ];
  });
}
