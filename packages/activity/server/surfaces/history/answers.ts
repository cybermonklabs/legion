/** The comments of an issue tree, read from Dispatch. */
import type { DispatchGet, TreeRecords } from "./collect";
import { type CommentText, readCommentTexts } from "./comments";

/** The comment reads of one tree that run at once. */
const commentReadsAtOnce = 8;

/**
 * The comments of every issue of the tree, `commentReadsAtOnce` issues at a time. An issue whose
 * comments Dispatch did not return is in `unread`, with why.
 */
export async function readTreeTexts(
  records: TreeRecords,
  dispatch: DispatchGet,
  origin: string | undefined,
  signal: AbortSignal | undefined,
  onProgress: (words: string) => void
) {
  const issues = [...records.issues.values()];
  const repositories = [
    ...new Set([...records.pulls.keys()].map((id) => id.split("#")[0] ?? "")),
  ].filter((name) => name !== "");
  const texts: CommentText[] = [];
  const unread = new Map<string, string>();
  const queue = [...issues];
  let done = 0;
  await Promise.all(
    Array.from({ length: commentReadsAtOnce }, async () => {
      for (let issue = queue.shift(); issue; issue = queue.shift()) {
        const read = await readCommentTexts(dispatch, issue.key, {
          origin,
          signal,
          repository: issue.repository ?? null,
          repositories,
        });
        if ("error" in read) unread.set(issue.key, read.error);
        else texts.push(...read.texts);
        done += 1;
        onProgress(`Read the comments of ${done} of ${issues.length} issues`);
      }
    })
  );
  return { texts, unread };
}
