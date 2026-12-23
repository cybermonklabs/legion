import type { DeliveryPR, DeliverySessionGroup } from "../../../api/types";
import {
  DEPLOYED_LABELS,
  NO_ISSUE,
  NO_PRIORITY,
  NO_SESSION,
  PLACEHOLDER_LABELS,
  shortRepoLabel,
} from "./facets";
import { parentAgentLabel } from "./parentAgent";

const PRIORITY_RANK: Record<NonNullable<DeliveryPR["priority"]>, number> = {
  P0: 0,
  P1: 1,
  P2: 2,
  P3: 3,
};
const NO_PRIORITY_RANK = 4;

export interface IssueSortKey {
  priorityRank: number;
  key: string;
}

export interface PRListRow {
  pr: DeliveryPR;
  mergedMs: number | undefined;
  prLabel: string;
  issueLabel: string;
  issueSort: IssueSortKey | undefined;
  parentAgentLabel: string;
  parentAgentSort: string | undefined;
  size: number | undefined;
  deployedLabel: string;
  deployedMs: number | undefined;
  leadTimeMinutes: number | undefined;
}

export function leadTimeMinutes(pr: DeliveryPR): number | undefined {
  if (pr.merged_at === null || pr.deployed_at === null || pr.lead_timed === false) return undefined;
  return (Date.parse(pr.deployed_at) - Date.parse(pr.merged_at)) / 60_000;
}

export function issuePriorityLabel(pr: DeliveryPR): string {
  if (pr.issue === null) return PLACEHOLDER_LABELS[NO_ISSUE];
  const from = pr.priority === null ? null : (pr.priority_from ?? null);
  const source = from === null ? "" : ` \u00b7 from ${from}`;
  return `${pr.issue} \u00b7 ${pr.priority ?? PLACEHOLDER_LABELS[NO_PRIORITY]}${source}`;
}

export function buildPRListRows(
  prs: readonly DeliveryPR[],
  allRepos: readonly string[],
  sessionGroups: readonly DeliverySessionGroup[]
): PRListRow[] {
  return prs.map((pr) => {
    const parentAgent =
      pr.parent_agent === null ? undefined : parentAgentLabel(pr.parent_agent, sessionGroups);
    return {
      pr,
      mergedMs: pr.merged_at === null ? undefined : Date.parse(pr.merged_at),
      prLabel: `${shortRepoLabel(allRepos, pr.repo)}#${pr.number}`,
      issueLabel: issuePriorityLabel(pr),
      issueSort:
        pr.issue === null
          ? undefined
          : {
              priorityRank: pr.priority === null ? NO_PRIORITY_RANK : PRIORITY_RANK[pr.priority],
              key: pr.issue,
            },
      parentAgentLabel: parentAgent ?? PLACEHOLDER_LABELS[NO_SESSION],
      parentAgentSort: parentAgent,
      size:
        pr.additions === null || pr.deletions === null ? undefined : pr.additions + pr.deletions,
      deployedLabel: DEPLOYED_LABELS[pr.deployed_status],
      deployedMs: pr.deployed_at === null ? undefined : Date.parse(pr.deployed_at),
      leadTimeMinutes: leadTimeMinutes(pr),
    };
  });
}

export function compareIssueSort(a: IssueSortKey, b: IssueSortKey): number {
  return (
    a.priorityRank - b.priorityRank || a.key.localeCompare(b.key, undefined, { numeric: true })
  );
}

export const ROW_HEIGHT_PX = 36;
