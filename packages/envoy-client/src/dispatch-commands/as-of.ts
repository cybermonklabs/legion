import type { WhoamiResponse } from "@legion/contracts";
import type { AsOfRead } from "../dispatch-http";
import { ToolInputError } from "../tool-input-errors";
import {
  type DispatchToolResult,
  optionalString,
  type SessionContext,
  withLineAbove,
} from "./context";

export const LEFT_OUT = {
  graph: "the reference graph now",
  issueReferences: "the issue's references now",
  coverage: "the spec's coverage now",
  legion: "what Legion does with the issue now",
  liveness: "whether a session runs now",
  unreadThreads: "unread threads",
  credentialRequests: "credential requests",
  blockChanged: "the version in which the block last changed",
  blockPin: "the block at its pinned version",
  postBlock: "where the block starts and ends in its post",
  snoozes: "snoozes",
  checkIn: "the issue's check-in now",
} as const;

export type LeftOutPart = (typeof LEFT_OUT)[keyof typeof LEFT_OUT];

export function leftOutAt(asOf: string): string {
  return `left out at ${asOf}`;
}

export function leftOutWords(asOf: string | undefined): string {
  return asOf === undefined ? "left out by Dispatch" : leftOutAt(asOf);
}

export function orLeftOut<T>(value: T | undefined, asOf: string | undefined): T | string {
  return value === undefined ? leftOutWords(asOf) : value;
}

export type ReadTime = { readonly now: number } | { readonly asOf: string; readonly at: number };

export function readTime(cut: ReadCut | undefined): ReadTime {
  return cut === undefined ? { now: Date.now() } : { asOf: cut.asOf, at: cut.instant() };
}

export const RESULTS_AT_AS_OF_PROBLEM =
  "--at compares each check with one commit, and --as-of reads Dispatch as it stood at a past time, which reads nothing from GitHub: name one of them, not both";

export function resultsAtACutProblem(cut: string): string {
  return `this token reads Dispatch as of ${cut}, which reads nothing from GitHub, and --at compares each check with one commit: drop --at`;
}

export const ABSENT_FIELD_WORDS: Readonly<Record<string, string>> = {
  route_status: "the route's state now",
  route_holder: "the route's holder now",
  route_status_reason: "why the route stands as it does now",
  holder_state: "whether the claim's holder runs now",
  last_seen: "when the claim's holder was last seen",
  takeable_at: "when another session may take the claim",
  claim_liveness: "the liveness of the claim's holder now",
  design_gates: "the design gates",
  pull_request: "the pull request",
  plan_needs: "what the issue's plan needs of other issues",
  "children/*/plan_needs": "what each child's plan needs of other issues",
  plan_needed_by: "the tasks of other issues that need the issue",
  "/holders": "the role holders",
  "/holders_revision": "the revision of the role holders",
  "runs/*/agent": "the agent of each run",
  "runs/*/session": "the session of each run",
  "runs/*/model": "the model of each run",
  "runs/*/type": "the type of each run's role",
  "runs/*/repo": "the repository of each run",
  "runs/*/start_commit": "the start commit of each run",
  "runs/*/end_commit": "the end commit of each run",
  "runs/*/ended_at": "the end of each run",
  "runs/*/result": "the result of each run",
  "runs/*/report": "the handoff of each run's report",
  "runs/*/rating": "the plan rating of each run",
  "runs/*/rating_reason": "the reason of each run's plan rating",
  referenced_by_count: "how many nodes reference each item now",
  conversation_nodes: "whether the issue's conversation holds a requirement or a check",
  last_event_id: "the id of each issue's last event",
  "components/ids": "the component ids",
  "components/unknown": "the unknown components",
  revision: "the revision of each ask's parts",
  "options/*/id": "the ids of ask options",
  "answer/id": "the ids of ask answers",
  waiting_on_person: "the person an ask waits on by its project's default",
  "approval/documents": "the documents of each approval request",
  "approval/content_sha256": "the content hash of each review pinned by the boot fill",
  "approval/content_sha256_source": "the source of each review hash pinned by the boot fill",
  kind: "the kind of each document that a Markdown upload may have made of a file",
  role: "the role of each document whose kind no record gives",
  approval: "the approval of each document whose kind no record gives",
  "versions/*/token": "the version tokens of each document whose kind no record gives",
  question: "the question of each ask whose wording a restore changed",
  "/items": "the session's answers list",
  "/total": "the total count",
  question_tree: "the question tree of each ask whose wording a restore changed",
  options: "the options of each ask whose wording a restore changed",
  multiple: "whether each ask whose wording a restore changed takes several options",
  urgency: "the urgency of each ask whose wording a restore changed",
  body: "the bodies of posts deleted or edited since",
  "reply_block/text": "the text of the block a reply answers",
  "reply_block/removed": "whether the block a reply answers was removed",
  "reply_block/text_tree": "the text tree of the block a reply answers",
  anchor_block: "where each anchored block stands in its document",
  "anchor/orphaned": "whether each anchor's mark was gone",
  "anchor/block_id": "the block id of each anchor a backfill pinned with no event",
  rewrite: "the rewrite of each ask",
  "deliveries/*/state": "the state of each delivery",
  "deliveries/*/reply_id": "the reply of each delivery",
  "deliveries/*/envelope_id": "the envelope of each delivery",
  "deliveries/*/resolve_error": "the error of each delivery",
  "deliveries/*/created_at": "the time of each delivery",
  "deliveries/*/requested_by": "who asked for each delivery",
  "deliveries/*/delivery": "the delivery mode of each delivery",
  "deliveries/*/session_id": "the session of each delivery",
  snoozed_until: "snoozes",
  "/items/*/thread": "the threads",
  "/counts/asks_waiting": "the waiting ask count",
  "/counts/threads_unread": "the unread thread count",
  "/counts/needs_you": "the Needs you count",
  "/counts/by_type": "the counts by type",
  priority_rank: "the priority rank of each entry",
  "/token": "the document token",
  token: "the block tokens",
  embedding: "the block embeddings",
  references: "the references of each block",
  id: "the ids of blocks that no index holds",
  "table/rows/*/id": "the ids of table rows",
  "table/rows/*/cells/*/id": "the ids of table cells",
  compared_with: "what each check is compared with on GitHub now",
  compared_nothing: "why a check is compared with nothing",
  pass_stands: "whether a pass stands now",
  ci: "the CI result of each check",
  ci_unread: "whether the CI of each check could be read",
  commit_stands: "where the commit of each result stands now",
  currency: "the GitHub currency of each result",
  not_counted: "why a result counts for nothing against the current deploy or workflow",
  "checks/*/version": "the document version of each check",
  "items/*/version": "the document version of each check",
  sha256: "the digest of the words of each check",
  check_words_moved: "whether the words of a check moved after each result",
  "checks/*/repo": "the repository of each check's issue",
  "items/*/repo": "the repository of each check's issue",
  "/verification": "the CI verification of the issue's pull requests",
  "/pull_requests": "the issue's pull requests",
  "collaborators/agents": "the agents that took part in the issue",
  "coverage/gaps": "what the spec's requirements lack",
  "coverage/requirements/*/state": "the state of each requirement",
  "coverage/requirements/*/checks": "how many checks serve each requirement",
  "coverage/requirements/*/plan_tasks": "how many plan tasks serve each requirement",
  "coverage/requirements/*/gaps": "what each requirement lacks",
  "close/blockers": "what blocks the issue's verified close",
  "close/request": "the issue's newest close request",
  href: "the link of each ask hit whose document changed since",
  snippet: "the snippet of each ask hit whose wording a restore changed",
  snippet_tree: "the snippet tree of each ask hit whose wording a restore changed",
  snippet_tree_task_comments:
    "the task-comment drawing context of each ask hit whose wording a restore changed",
};

export function absentFieldWords(pointer: string): string {
  const whole = ABSENT_FIELD_WORDS[pointer];
  if (whole !== undefined) return whole;
  const pattern = pointer.replace(/\/\d+(?=\/|$)/g, "/*");
  let words: string | undefined;
  let longest = 0;
  for (const [end, named] of Object.entries(ABSENT_FIELD_WORDS)) {
    if (!end.startsWith("/") && pattern.endsWith(`/${end}`) && end.length > longest) {
      words = named;
      longest = end.length;
    }
  }
  return words ?? pointer;
}

export class ReadCut implements AsOfRead {
  readonly #parts = new Set<string>();
  readonly #absent = new Set<string>();
  #answeredAt: string | undefined;

  constructor(readonly asOf: string) {}

  answeredAt(cut: string): void {
    this.#answeredAt = cut;
  }

  absent(pointers: readonly string[]): void {
    for (const pointer of pointers) this.#absent.add(pointer);
  }

  leftOut(pointer: string): boolean {
    return this.#absent.has(pointer);
  }

  instant(): number {
    const answered = this.#answeredAt;
    if (answered === undefined) {
      throw new Error(`no answer read at ${this.asOf} has named its cut yet`);
    }
    return Date.parse(answered);
  }

  leave(part: LeftOutPart): string {
    this.#parts.add(part);
    return leftOutAt(this.asOf);
  }

  line(): string {
    const named = new Set([...this.#parts, ...[...this.#absent].map(absentFieldWords)]);
    return `Left out at ${this.asOf}: ${named.size === 0 ? "nothing" : [...named].join(", ")}`;
  }
}

export interface Reading {
  readonly whoami: () => Promise<WhoamiResponse>;
  readonly cut: ReadCut | undefined;
}

async function cutOfToken(
  session: SessionContext,
  whoami: () => Promise<WhoamiResponse>
): Promise<string | null> {
  if (session.input.config.credential.mayReadPastTime === false) return null;
  const identity = await whoami();
  return identity.kind === "agent" ? (identity.cut ?? null) : null;
}

export async function readAtCut(
  session: SessionContext,
  whoami: () => Promise<WhoamiResponse>
): Promise<Reading> {
  const tokenCut = await cutOfToken(session, whoami);
  const { tool } = session.input;
  if (
    tokenCut !== null &&
    tool === "dispatch_results" &&
    optionalString(session.args, "at") !== undefined
  ) {
    throw new ToolInputError(tool, [resultsAtACutProblem(tokenCut)]);
  }
  const asOf = tokenCut ?? optionalString(session.args, "as_of");
  return { whoami, cut: asOf === undefined ? undefined : new ReadCut(asOf) };
}

export function printsJson(args: Readonly<Record<string, unknown>>): boolean {
  return args["json"] === true;
}

export function withLeftOut(
  result: DispatchToolResult,
  cut: ReadCut | undefined,
  wholeJson: boolean
): DispatchToolResult {
  if (cut === undefined) return result;
  const line = cut.line();
  return wholeJson
    ? { ...result, warnings: [...(result.warnings ?? []), line] }
    : withLineAbove(line, result);
}
