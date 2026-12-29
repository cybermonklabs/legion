import type { CreateCommentInput, CreateMessageInput } from "./dispatch-api.generated";
import { decodeBlockId, ISSUE_KEY_PATTERN } from "./dispatch-block-ref";

const UUID = "[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}";
const MESSAGE_ADDRESS = new RegExp(
  `^dispatch://(${ISSUE_KEY_PATTERN.source.slice(1, -1)})/message/(${UUID})(?:#b-(.*))?$`,
  "s"
);

export interface UnderMessage {
  readonly issue: string;
  readonly id: string;
  readonly block?: string;
}

export function underMessage(under: string): UnderMessage | undefined {
  const match = MESSAGE_ADDRESS.exec(under);
  if (match === null) return undefined;
  const [, issue = "", id = "", fragment] = match;
  if (fragment === undefined) return { issue, id: id.toLowerCase() };
  const block = decodeBlockId(fragment);
  return block === undefined ? undefined : { issue, id: id.toLowerCase(), block };
}

export interface UnderWriter<Comment, Message> {
  comment(issue: string, input: Pick<CreateCommentInput, "body" | "under">): Promise<Comment>;
  message(
    issue: string,
    input: Pick<CreateMessageInput, "body" | "in_reply_to" | "in_reply_to_block">
  ): Promise<Message>;
}

export type UnderWritten<Comment, Message> =
  | { readonly kind: "comment"; readonly comment: Comment }
  | { readonly kind: "message"; readonly message: Message; readonly inReplyTo: string };

export async function writeUnder<Comment, Message>(
  writer: UnderWriter<Comment, Message>,
  issue: string,
  under: string,
  body: string
): Promise<UnderWritten<Comment, Message>> {
  const parent = underMessage(under);
  if (parent === undefined) {
    return { kind: "comment", comment: await writer.comment(issue, { body, under }) };
  }
  const message = await writer.message(issue, {
    body,
    in_reply_to: parent.id,
    ...(parent.block === undefined ? {} : { in_reply_to_block: parent.block }),
  });
  return { kind: "message", message, inReplyTo: parent.id };
}
