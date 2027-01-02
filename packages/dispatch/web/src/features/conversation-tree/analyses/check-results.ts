import type { CheckBlock, CheckResult } from "@legion/contracts";
import { useQueries } from "@tanstack/react-query";
import { standingResultsQuery } from "../../../api/queries";
import {
  type CheckState,
  checkStanding,
  namedCommit,
  newestFirst,
  stateAtCommit,
} from "../../../lib/check-state";
import { GLYPH_TOKENS, NODE_STATE_WORDS } from "../../issue-page/page-words";
import type { RowLabelState } from "../../issue-page/RowLabel";
import { storedNodeAddress } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { nodeOf, parentOf } from "./analysis-nodes";

interface StandingNode extends ConversationNode {
  readonly standing: CheckState;
}

const NO_BLOCKS: readonly CheckBlock[] = [];

function isCheck(node: ConversationNode): boolean {
  return node.kind === "check" || (node.kind === "block" && node.supertag === "check");
}

export function checkStandingOf(node: ConversationNode): CheckState | undefined {
  return "standing" in node ? (node as StandingNode).standing : undefined;
}

export function standingState(state: CheckState): RowLabelState {
  return {
    glyph: GLYPH_TOKENS.states.check[state],
    tone: state === "passed" || state === "failed" ? state : "quiet",
    value: state,
    word: NODE_STATE_WORDS.check[state],
  };
}

export function resultState(result: CheckResult): RowLabelState {
  if (result.retracted !== undefined) return standingState("retracted");
  return standingState(result.verdict === "pass" ? "passed" : "failed");
}

export function checkIssues(issueKey: string, nodes: readonly ConversationNode[]): string[] {
  return [...new Set(nodes.filter(isCheck).map((node) => node.issue ?? issueKey))];
}

function resultNode(result: CheckResult, check: ConversationNode): ConversationNode {
  const state = resultState(result);
  return {
    ...nodeOf(
      "result",
      `dispatch://result/${result.id}`,
      parentOf(check),
      { kind: "result", result },
      {
        at: result.created_at,
        author: null,
        state: "live",
        text: state.word,
        tree: undefined,
        visibility: "project",
      }
    ),
    author: [result.actor],
  };
}

export function withResults(
  nodes: readonly ConversationNode[],
  blocks: readonly CheckBlock[]
): readonly ConversationNode[] {
  if (blocks.length === 0) return nodes;
  const byRef = new Map(blocks.map((block) => [block.ref, block]));
  const held = new Set(nodes.map((node) => node.id));
  const made: ConversationNode[] = [];
  let matched = false;
  const drawn = nodes.map((node) => {
    const block = isCheck(node) ? byRef.get(storedNodeAddress(node)) : undefined;
    if (block === undefined) return node;
    matched = true;
    for (const result of newestFirst(block.results ?? [])) {
      if (held.has(result.id)) continue;
      held.add(result.id);
      made.push(resultNode(result, node));
    }
    const commit = namedCommit(blocks.filter((each) => each.issue_key === block.issue_key));
    const standing = stateAtCommit(checkStanding(block), commit);
    return { ...node, standing } satisfies StandingNode;
  });
  return matched ? [...drawn, ...made] : nodes;
}

function blocksOf(
  reads: readonly { readonly data?: { readonly checks?: readonly CheckBlock[] | null } }[]
): readonly CheckBlock[] {
  const blocks = reads.flatMap((read) => read.data?.checks ?? []);
  return blocks.length === 0 ? NO_BLOCKS : blocks;
}

export function useCheckBlocks(keys: readonly string[], enabled: boolean): readonly CheckBlock[] {
  return useQueries({
    combine: blocksOf,
    queries: keys.map((key) => ({ ...standingResultsQuery(key, false), enabled })),
  });
}
