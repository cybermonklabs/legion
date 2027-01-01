import type { ArtifactBlock, IssueCheckResults, IssueDetails } from "@legion/contracts";
import { roleDocument } from "../../api/issue-cache";
import { planTasks } from "../plan/plan-tasks";
import { type CheckState, type FILTER_SIGNAL_WORDS, NODE_STATE_WORDS } from "./page-words";
import { checkStanding } from "./statement-rules";

export type BriefFilter = "plan" | "verification";

export interface BriefSignal {
  readonly count: number;
  readonly unit?: keyof typeof FILTER_SIGNAL_WORDS;
}

export interface BriefCounts {
  readonly checks:
    | {
        readonly count: number | undefined;
        readonly states: readonly { readonly count: number; readonly state: CheckState }[];
      }
    | undefined;
  readonly plan: BriefSignal | undefined;
}

const CHECK_STATES = Object.keys(NODE_STATE_WORDS.check) as CheckState[];

export function briefCountsOf(
  checks: { readonly count: number | undefined; readonly states: Iterable<CheckState> },
  plan: BriefSignal,
  filtered: boolean
): BriefCounts {
  const inState = new Map<CheckState, number>();
  for (const state of checks.states) inState.set(state, (inState.get(state) ?? 0) + 1);
  return {
    checks:
      checks.count === 0 && !filtered
        ? undefined
        : {
            count: checks.count,
            states: CHECK_STATES.flatMap((state) => {
              const count = inState.get(state) ?? 0;
              return count === 0 ? [] : [{ count, state }];
            }),
          },
    plan: plan.count === 0 && !filtered ? undefined : plan,
  };
}

export interface TreeCheck {
  readonly block: string | undefined;
}

export function inShortCounts({
  issue,
  planBlocks,
  results,
  treeChecks,
}: {
  readonly issue: Pick<IssueDetails, "artifacts" | "plan_artifact_id" | "verification_artifact_id">;
  readonly planBlocks: readonly ArtifactBlock[] | undefined;
  readonly results: IssueCheckResults | undefined;
  readonly treeChecks: readonly TreeCheck[] | undefined;
}): BriefCounts | undefined {
  const plan = roleDocument(issue, "plan");
  if (results === undefined || (plan !== undefined && planBlocks === undefined)) return undefined;
  const blocks = new Set<string>();
  const states: CheckState[] = [];
  for (const check of results.checks ?? []) {
    blocks.add(check.block_id);
    if ((check.results ?? []).length === 0) continue;
    const { state } = checkStanding(check);
    if (state !== "no-result") states.push(state);
  }
  let count: number | undefined;
  if (treeChecks !== undefined) {
    let alone = 0;
    for (const { block } of treeChecks) {
      if (block === undefined) alone += 1;
      else blocks.add(block);
    }
    count = blocks.size + alone;
  }
  const steps = planTasks(plan, planBlocks).length;
  return briefCountsOf({ count, states }, { count: steps, unit: "steps" }, false);
}
