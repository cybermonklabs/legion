/** State of `e2e/layout.stub.e2e.ts`: one issue of `CORE` with a short spec and one comment of the
 *  reader's own, which a deep link names. */
import { defineState } from "../types";

export interface LayoutScene {
  readonly comment: string;
  readonly issue: string;
}

export const layoutState = defineState({
  id: "layout",
  fixed: {
    issueKey: "CORE-1",
    specId: "2301d5c4-3758-4360-b245-4bc0769d4487",
    commentId: "c4daab0b-13e0-4576-83f1-5d94d5bbb53e",
  },
  scene: (ids): LayoutScene => ({ comment: ids.commentId, issue: ids.issueKey }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({
      project: "CORE",
      spec: "Review this tablet issue.",
      title: "Review at tablet width",
    });
    const comment = await api.createComment(issue.key, { body: "Open this review item." });
    const detail = await api.getIssue(issue.key);
    return { issueKey: issue.key, specId: detail.primary_artifact_id, commentId: comment.id };
  },
});
