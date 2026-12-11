import { createComment, createIssue } from "../../api";

export const OUTLINE_CHILDREN = 63;
export const OUTLINE_COMMENTS = 205;

/** A 63-reply branch and 205 root comments; the last reply is an explicit later-page target. */
export async function seedOutlinePaging(key: string, project: string) {
  const root = await createComment(key, { body: "Amber paged branch." });
  const replies = [];
  for (let index = 0; index < OUTLINE_CHILDREN; index += 1) {
    replies.push(
      await createComment(key, {
        body: `Birch reply ${String(index + 1).padStart(3, "0")}.`,
        reply_to: root.id,
      })
    );
  }
  const comments = [root];
  for (let index = 1; index < OUTLINE_COMMENTS; index += 1) {
    comments.push(
      await createComment(key, { body: `Cedar post ${String(index + 1).padStart(3, "0")}.` })
    );
  }
  const children = [];
  for (let index = 0; index < 51; index += 1) {
    children.push(
      await createIssue({ force: true, parent: key, project, title: `Dune child ${index + 1}` })
    );
  }
  const later = replies.at(-1);
  const child = children.at(-1);
  if (later === undefined || child === undefined)
    throw new Error("paging shape has no later target");
  return {
    child,
    children,
    comments,
    key,
    later,
    replies,
    root,
    address: `/issues/${key}/comments/${later.id}`,
    reference: `dispatch://${key}/comment/${later.id}`,
    first: replies.slice(0, 50),
    remaining: OUTLINE_CHILDREN - 50,
  };
}
