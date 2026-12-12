/** State of `e2e/text-typed-blocks.stub.e2e.ts`: one issue of `CORE` with one comment whose body
 *  is a decision block (`:::ask`) with an urgency and two options, written by an agent session.
 *
 *  A decision block is no shape the API takes in a body - the server refuses such a body with
 *  400 DECISION_BLOCK_IN_BODY - so the state writes the comment straight into `comments` with
 *  `e2e/decision-bodies.ts#seedDecisionBody`, the helper the family's seed called. Such a comment
 *  appends no event, so the issue's head stays its `issue.created`. */
import { defineState } from "../types";

export interface TextTypedBlocksScene {
  readonly comment: string;
  readonly issue: string;
}

export const TEXT_TYPED_BLOCKS_TITLE = "Decision in a comment";

export const textTypedBlocksState = defineState({
  id: "text-typed-blocks",
  fixed: {
    issueKey: "CORE-1",
    specId: "5c4dc2b5-1cbe-47b2-9e7e-e8a94830945b",
    commentId: "23eaecd4-1dc5-400d-b4c5-ca67bed87c87",
  },
  scene: (ids): TextTypedBlocksScene => ({ comment: ids.commentId, issue: ids.issueKey }),
  make: async ({ api, decisionBodies }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: TEXT_TYPED_BLOCKS_TITLE });
    const commentId = await decisionBodies.seedDecisionBody({
      author: { id: "e2e-text-blocks-agent", kind: "session" },
      body: ':::ask{urgency="high"}\nWhich one?\n\n- A: first\n- B: second\n:::\n',
      issueKey: issue.key,
    });
    const detail = await api.getIssue(issue.key);
    return { issueKey: issue.key, specId: detail.primary_artifact_id, commentId };
  },
});
