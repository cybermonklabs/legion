export type MergeKind = "forward" | "other-branch" | "internal";
export type FixState = "before" | "transition" | "after";

export interface MergeRecord {
  oid: string;
  date: string;
  headline: string;
  parents: string[];
  kind: MergeKind;
  branch_parent?: string;
  upstream_parent?: string;
  upstream_on_main?: boolean;
  upstream_on_base?: boolean;
  conflicts?: string[] | null;
  error?: string;
}

export interface ForcePushRecord {
  date: string;
  before: string | null;
  after: string | null;
  main_at_push?: string | null;
  already_contains_main?: boolean;
  conflicts: string[] | null;
  error?: string;
}

export interface PullRequestRecord {
  number: number;
  title: string;
  state: "OPEN" | "MERGED" | "CLOSED";
  baseRefName: string;
  headRefName: string;
  headRefOid: string;
  mergedAt: string | null;
  createdAt: string;
  closedAt?: string | null;
  commit_count: number;
  merges: MergeRecord[];
  force_pushes: ForcePushRecord[];
  open_conflicts_now?: string[] | null;
  open_behind_base?: boolean;
}

export interface RawRun {
  since: string;
  until: string;
  origin_main: string;
  prs: PullRequestRecord[];
  measured_at?: string;
  selection?: "updated-since";
}

export interface GraphCommit {
  oid: string;
  messageHeadline: string;
  committedDate: string;
  parents: { nodes: Array<{ oid: string }> };
}
export interface GraphForcePush {
  createdAt: string;
  beforeCommit: { oid: string } | null;
  afterCommit: { oid: string } | null;
}
export interface GraphPullRequest {
  number: number;
  title: string;
  state: "OPEN" | "MERGED" | "CLOSED";
  baseRefName: string;
  headRefName: string;
  headRefOid: string;
  mergedAt: string | null;
  createdAt: string;
  closedAt: string | null;
  commits: GraphCommit[];
  forcePushes: GraphForcePush[];
}

export interface FixSpec {
  glob: string;
  commit: string;
}
export interface FixPair {
  oid: string;
  glob: string;
  commit: string;
  branch_parent?: string;
  upstream_parent?: string;
  paths: string[];
}
export type FixStates = Map<string, Map<string, FixState>>;

export class UsageError extends Error {}
