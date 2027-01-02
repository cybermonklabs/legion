import type {
  IssueAskRow,
  IssueChild,
  IssueCoverage,
  IssueDetails,
  RequirementCoverage,
} from "@legion/contracts";
import type { CheckV2 } from "@legion/contracts/dispatch-api-v2";
import { primarySpec } from "../../api/issue-cache";
import type { IssueChecks } from "../../api/read-shapes";
import { issueStatuses } from "../../lib/issue-status";
import {
  blockNodeId,
  checkStanding,
  namedCommit,
  nodeIdOf,
  stateAtCommit,
  statementState,
} from "../issue-page/statement-rules";
import { readersTurn } from "./useWaitingItems";

export interface Tile<Entry> {
  readonly counted: readonly Entry[];
  readonly whole: number;
}

export interface ChildrenTile extends Tile<IssueChild> {
  readonly statuses: readonly { readonly status: string; readonly count: number }[];
}

export type TileIssue = Pick<IssueDetails, "artifacts" | "key" | "primary_artifact_id">;

export const TILE_LIST_STEP = 20;

export function metTile(
  issue: TileIssue,
  coverage: IssueCoverage | undefined,
  results: IssueChecks | undefined
): Tile<RequirementCoverage> {
  const statements = coverage?.requirements ?? [];
  const specSlug = primarySpec(issue)?.slug ?? "";
  const nodeOf = nodeIdOf(issue);
  const read = results?.checks ?? [];
  const commit = namedCommit(read);
  const checks = read.map((check) => ({
    atCommit: stateAtCommit(checkStanding(check), commit),
    serves: new Set((check.serves ?? []).map(nodeOf)),
  }));
  return {
    counted: statements.filter((statement) => {
      const node = blockNodeId(specSlug, statement.block_id);
      return statementState(checks.filter((check) => check.serves.has(node))) === "met";
    }),
    whole: statements.length,
  };
}

export function passedTile(results: IssueChecks | undefined): Tile<CheckV2> {
  const checks = results?.checks ?? [];
  const commit = namedCommit(checks);
  return {
    counted: checks.filter((check) => stateAtCommit(checkStanding(check), commit) === "passed"),
    whole: checks.length,
  };
}

export function childrenTile(issue: Pick<IssueDetails, "children">): ChildrenTile {
  const children = issue.children ?? [];
  const present = new Set(children.map((child) => child.status));
  const known: readonly string[] = issueStatuses;
  const statuses = [
    ...known.filter((status) => present.has(status)),
    ...[...present].filter((status) => !known.includes(status)).sort(),
  ];
  return {
    counted: children.filter((child) => child.status === "done"),
    statuses: statuses.map((status) => ({
      count: children.filter((child) => child.status === status).length,
      status,
    })),
    whole: children.length,
  };
}

export function questionsTile(
  asks: readonly IssueAskRow[] | undefined,
  viewer: string | undefined
): Tile<IssueAskRow> {
  const open = (asks ?? []).filter((ask) => ask.state === "open");
  const readers = new Set(readersTurn(open, viewer));
  return { counted: open.filter((ask) => !readers.has(ask)), whole: open.length };
}

export function tileList<Entry>(
  entries: readonly Entry[],
  pages: number
): { readonly shown: readonly Entry[]; readonly left: number } {
  const shown = entries.slice(0, pages * TILE_LIST_STEP);
  return { left: entries.length - shown.length, shown };
}
