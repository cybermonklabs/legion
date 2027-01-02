import type { MarkV2 } from "@legion/contracts/dispatch-api-v2";

import type { World } from "./world";

type IssueFields = "last_read_seq" | "pinned" | "pinned_items" | "seq";

export type IssueMark = MarkV2 & Required<Pick<MarkV2, IssueFields>>;

function marksByWorld<Mark>(): (world: World) => Map<string, Mark> {
  const stores = new WeakMap<World, Map<string, Mark>>();
  return (world) => {
    const held = stores.get(world) ?? new Map<string, Mark>();
    stores.set(world, held);
    return held;
  };
}

export const issueMarksOf = marksByWorld<IssueMark>();

export const documentMarksOf = marksByWorld<MarkV2>();

export const threadReadsOf = marksByWorld<string>();
