import { roleDocument } from "../../api/issue-cache";
import type { ArtifactBlock, IssueCheckResults, IssueDetails } from "../../api/types";
import { type CheckState, type FILTER_SIGNAL_WORDS, NODE_STATE_WORDS } from "../issue-page/page-words";
import { blockNodeId, checkStanding } from "../issue-page/statement-rules";
import { planTasks } from "../plan/plan-tasks";

export type BriefFilter = "plan" | "verification";

export interface BriefSignal {
  readonly count: number;
  readonly unit?: keyof typeof FILTER_SIGNAL_WORDS;
}

export interface BriefCounts {
  readonly checks:
    | {
        readonly count: number;
        readonly states: readonly { readonly count: number; readonly state: CheckState }[];
      }
    | undefined;
  readonly plan: BriefSignal | undefined;
}

const CHECK_STATES = Object.keys(NODE_STATE_WORDS.check) as CheckState[];

/** The two rows' counts from each check's state by its node id, and the plan's signal; with no
 *  words typed, a row that counts nothing says so in the page's own line. */
export function briefCountsOf(
  checks: ReadonlyMap<string, string>,
  plan: BriefSignal,
  filtered: boolean
): BriefCounts {
  const inState = new Map<string, number>();
  for (const state of checks.values()) inState.set(state, (inState.get(state) ?? 0) + 1);
  return {
    checks:
      checks.size === 0 && !filtered
        ? undefined
        : {
            count: checks.size,
            states: CHECK_STATES.flatMap((state) => {
              const count = inState.get(state) ?? 0;
              return count === 0 ? [] : [{ count, state }];
            }),
          },
    plan: plan.count === 0 && !filtered ? undefined : plan,
  };
}

/** What the two rows count from the issue's own reads: each check of its Verification document
 *  by the state its results give it (the results read lists every one), and the tasks of its
 *  plan. Undefined while a read they need has not answered. */
export function inShortCounts(
  issue: Pick<IssueDetails, "artifacts" | "plan_artifact_id" | "verification_artifact_id">,
  results: IssueCheckResults | undefined,
  planBlocks: readonly ArtifactBlock[] | undefined
): BriefCounts | undefined {
  const plan = roleDocument(issue, "plan");
  if (results === undefined || (plan !== undefined && planBlocks === undefined)) return undefined;
  const slugs = new Map((issue.artifacts ?? []).map((artifact) => [artifact.id, artifact.slug]));
  const checks = new Map<string, CheckState>();
  for (const check of results.checks ?? []) {
    const slug = slugs.get(check.artifact_id);
    if (slug !== undefined) checks.set(blockNodeId(slug, check.block_id), checkStanding(check).state);
  }
  return briefCountsOf(checks, { count: planTasks(plan, planBlocks).length, unit: "steps" }, false);
}
