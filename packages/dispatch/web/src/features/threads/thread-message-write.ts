/**
 * The write kind of the post New thread sends on the new issue page's Threads
 * (`issue-page/threads/MessageBox.tsx`, dispatch://INFRA-5704): a comment that mentions the agent
 * chosen, which that part's own box writes, since `MentionField` has no setting that turns `@`
 * off (R11). Its sends go through the write store under a kind of their own (`defineWriteKind`),
 * as every content write does. A tab of the build before this one kept such a write as a message
 * of the issue under the same name, which the store takes up as it went out.
 *
 * It stands here, beside the shared thread code and outside `issue-page/threads/`, because the
 * store takes up the writes a reload interrupted once, as the person signs in (`Writes.resume`),
 * and drops each whose kind it does not know then: so the kind loads with the shell
 * (`writes/kinds.ts`), which no module of `issue-page/threads/` may join (spec R18).
 */
import { myRepliesKey } from "../../api/queries";
import { type Shape, shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-store";

/** What the store keeps of one post a box sent: the issue it is on, and the reader's words. */
export interface ThreadMessage {
  readonly issueKey: string;
  readonly body: string;
}

const keptMessage = shape.record({
  body: shape.string,
  issueKey: shape.string,
}) satisfies Shape<ThreadMessage>;

/**
 * A post of a box of Threads. Once it lands, the issue's comment reads are read again, which
 * Threads' pages stand under (`["comments", key, "threads", …]`) - every message is a comment
 * with the same id, so a kept message of the build before this one lands there too - so the
 * record draws the new entry whether or not its box is still drawn, and so are the reader's
 * unread threads, which a write of theirs moves. The words it carried are the reader's own text,
 * which the shell's line offers to copy where a conflict refuses it.
 */
export const threadMessageWrite = defineWriteKind<ThreadMessage>({
  draft: (write) => write.detail.body,
  kept: keptMessage,
  landed: (client, write) => {
    void client.invalidateQueries({ queryKey: ["comments", write.detail.issueKey] });
    void client.invalidateQueries({ queryKey: myRepliesKey });
  },
  name: "threads-message",
});
