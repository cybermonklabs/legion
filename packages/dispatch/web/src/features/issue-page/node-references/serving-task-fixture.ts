import type { DisplayTree, ReferenceTarget } from "@legion/contracts";
import { graphNode } from "../../../__tests__/graph-fixture";
import type { ReferenceLinks } from "../../../api/reference-links";

const STATEMENT = "dispatch://LAY-2/spec#b-r1";

const EXCERPT_RUNES = 480;

export interface ServingTask {
  readonly edge: NonNullable<ReferenceLinks["edges"]>[number];
  readonly target: ReferenceTarget;
}

export function servingTask(
  block: string,
  words: string,
  content: readonly DisplayTree[] = [
    { content: [{ text: words, type: "text" }], type: "paragraph" },
  ],
  serves: readonly string[] = [STATEMENT]
): ServingTask {
  const ref = `dispatch://LAY-2/artifact/plan-md#b-${block}`;
  const opener = planTaskOpener(block, serves);
  const stored = `${opener}\n${words}\n:::`;
  const excerpt = [...stored].slice(0, EXCERPT_RUNES).join("");
  const inside: readonly DisplayTree[] =
    excerpt === stored
      ? content
      : [
          {
            content: [{ text: excerpt.slice(opener.length + 1), type: "text" }],
            type: "paragraph",
          },
        ];
  const excerptReading: DisplayTree =
    excerpt.length > opener.length
      ? { attrs: { blockId: block, serves }, content: inside, type: "plan_task" }
      : { content: [{ text: excerpt, type: "text" }], type: "paragraph" };
  return {
    edge: {
      created_at: new Date(2026, 10, 15, 9).toISOString(),
      direction: "in",
      excerpt: {
        block_id: block,
        text: excerpt,
        text_tree: { content: [excerptReading], type: "doc" },
      },
      kind: "serves",
      node: graphNode({
        block_id: block,
        document: "dispatch://LAY-2/artifact/plan-md",
        id: `plan-md#${block}`,
        issue_key: "LAY-2",
        kind: "block",
        ref,
      }),
      source_seq: null,
    },
    target: blockTarget(ref, content, excerpt),
  };
}

export function statementsReaching(block: string, runes: number): string[] {
  const serves = [STATEMENT];
  while (planTaskOpener(block, serves).length < runes) {
    serves.push(`dispatch://LAY-2/spec#b-r${serves.length + 1}`);
  }
  return serves;
}

export function blockTarget(
  ref: string,
  content: readonly DisplayTree[],
  name = ""
): ReferenceTarget {
  return { gone: false, kind: "block", name, ref, text_tree: { content, type: "doc" } };
}

function planTaskOpener(block: string, serves: readonly string[]): string {
  return `:::plan_task{#${block} serves="${serves.join(" ")}"}`;
}
