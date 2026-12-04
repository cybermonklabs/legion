/** State of `e2e/theme.stub.e2e.ts`: one issue with a spec, an ask and a comment anchored on the
 *  spec, and an unanchored comment whose body holds a link.
 *
 *  The reader already holds both read marks the row's pages would send (plan section 6, the
 *  architect's read-mark decision): the spec's read version at the version the Spec tab shows,
 *  and the issue's `last_read_seq` at its head. So the page sends neither mark, and its second
 *  visit to the spec reads nothing a write of its own changed. */
import { defineState } from "../types";

export interface ThemeScene {
  readonly ask: string;
  readonly comment: string;
  readonly issue: string;
  readonly title: string;
}

/** The session that asks and comments, as the seed acts for it. */
const session = {
  actor: { kind: "session" as const, id: "e2e-theme" },
  as: "agent" as const,
};

export const THEME_TITLE = "Roll out the new pipeline";

export const themeState = defineState({
  id: "theme",
  fixed: {
    issueKey: "CORE-1",
    specId: "4d20b53e-61ee-4eee-a52e-11732953beac",
    specBlockId: "6f05c343-1002-4834-b6f6-5986776bf5b7",
    askId: "910db200-e4de-47a1-ab20-bf7d19bf0c42",
    commentId: "d1a883ab-18a8-465a-9e95-c08933585dd8",
    noteId: "d62a3158-27af-4603-bcac-917c021532f5",
    headSeq: "4",
  },
  scene: (ids): ThemeScene => ({
    ask: ids.askId,
    comment: ids.commentId,
    issue: ids.issueKey,
    title: THEME_TITLE,
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({
      project: "CORE",
      spec: "Decide the rollout plan.",
      title: THEME_TITLE,
    });
    const ask = await api.createAsk(
      issue.key,
      { anchor: { artifact: "spec", quote: "Decide" }, question: "Ship this week?" },
      session
    );
    const comment = await api.createComment(
      issue.key,
      { body: "See [the plan](https://example.com/plan)." },
      session
    );
    // Anchored on the spec, so the margin has a card and the review panel something to show.
    const note = await api.createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "Decide" }, body: "left a note" },
      session
    );
    const detail = await api.getIssue(issue.key);
    const specId = detail.primary_artifact_id;
    const [block] = await api.getArtifactBlocks(specId);
    if (block === undefined) throw new Error(`the spec of ${issue.key} answered no block`);
    // The marks the page would send, made first so the page sends neither (plan section 6).
    await api.putDocumentRead(specId, await api.latestVersion(specId));
    const [head] = await api.getIssueEvents(issue.key, { limit: 1, order: "desc" });
    if (head === undefined) throw new Error(`${issue.key} answered no event at its head`);
    await api.putIssueState(issue.key, { last_read_seq: head.seq });
    return {
      issueKey: issue.key,
      specId,
      specBlockId: block.id,
      askId: ask.id,
      commentId: comment.id,
      noteId: note.id,
      headSeq: String(head.seq),
    };
  },
});
