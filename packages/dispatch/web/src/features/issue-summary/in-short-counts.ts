import { roleDocument } from "../../api/issue-cache";
import type { ArtifactBlock, IssueCheckResults, IssueDetails } from "../../api/types";
import {
  type CheckState,
  type FILTER_SIGNAL_WORDS,
  NODE_STATE_WORDS,
} from "../issue-page/page-words";
import { checkStanding } from "../issue-page/statement-rules";
import { planTasks } from "../plan/plan-tasks";

export type BriefFilter = "plan" | "verification";

export interface BriefSignal {
  readonly count: number;
  readonly unit?: keyof typeof FILTER_SIGNAL_WORDS;
}

export interface BriefCounts {
  readonly checks:
    | {
        /** Undefined while part of the checks is still unread: the row then leaves its number out. */
        readonly count: number | undefined;
        readonly states: readonly { readonly count: number; readonly state: CheckState }[];
      }
    | undefined;
  readonly plan: BriefSignal | undefined;
}

const CHECK_STATES = Object.keys(NODE_STATE_WORDS.check) as CheckState[];

/** The two rows' counts from the number of checks, the state of each check a state is given for,
 *  and the plan's signal; with no words typed, a row that counts nothing says so in the page's own
 *  line. */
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

/** A check of the conversation tree that the Verification tab draws, by the block of a document it
 *  was made from, when it was made from one. */
export interface TreeCheck {
  readonly block: string | undefined;
}

/** What the two rows count on a page that draws the conversation tree: the checks the Verification
 *  tab shows, which are the tree's checks and the Verification document's checks, a check that is in
 *  both counted once by its block; a state for each check that has a result; and the plan's tasks.
 *  Undefined while the results or the plan's blocks have not answered; the number is left out while
 *  the tree's checks are unread (`treeChecks` undefined). */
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
