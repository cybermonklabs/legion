import { myRepliesKey } from "../../api/queries";
import { type Shape, shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-kind";

export interface ThreadMessage {
  readonly issueKey: string;
  readonly body: string;
}

const keptMessage = shape.record({
  body: shape.string,
  issueKey: shape.string,
}) satisfies Shape<ThreadMessage>;

export const threadMessageWrite = defineWriteKind<ThreadMessage>({
  draft: (write) => write.detail.body,
  kept: keptMessage,
  landed: (client, write) => {
    void client.invalidateQueries({ queryKey: ["comments", write.detail.issueKey] });
    void client.invalidateQueries({ queryKey: myRepliesKey });
  },
  name: "threads-message",
  recoverInIndicator: () => true,
});
