import type { CommentRead, CreateCommentInput } from "@legion/contracts";
import { commandLine } from "../dispatch-command";
import { issueTopic, type Owner } from "../dispatch-owner";
import { legionRunsPostedIssue, renderAdvice } from "./advice";
import { movedApprovalLine, resolveReplyToAsk } from "./asks";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalString,
  optionalStringArray,
  stringArg,
} from "./context";
import { arrivalText } from "./conversation";
import { anchor } from "./document-targets";
import { dispatchAnswered, refuseMissingPost } from "./failures";
import { itemReplyTo, type ReplyTarget } from "./refs";
import {
  followsAsk,
  notSubscribed,
  resolvedTopic,
  withWriteRecipients,
  writeResultDetails,
} from "./results";

/**
 * `dispatch comment`: post a comment, a reply in a thread, a reply under an ask, or a direct post
 * to one session. A bare `reply_to` (`resolveOwnerArguments` leaves such a call without an
 * owner) posts in the conversation of the comment it names, which the command reads first.
 */
export async function commentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, owner } = context;
  const replyTo = itemReplyTo(args, "reply_to");
  const session = optionalString(args, "session");
  if (session !== undefined) return await directPostCommand(context, session, replyTo);
  if (owner === null && replyTo !== undefined) {
    const parent = await replyParent(context, replyTo.id);
    if (parent.kind === "owned") return await ownedComment(context, parent.owner, parent.artifact);
    return parent.session !== undefined && (await postsAsPerson(context, parent.session))
      ? await directPostCommand(context, parent.session, replyTo)
      : await directReplyCommand(context, replyTo);
  }
  return await ownedComment(context, context.documentOwner(), optionalString(args, "artifact"));
}

/**
 * Whether a bare reply to a post of `conversation`'s direct conversation is a person's next post
 * there rather than this session's answer. The credential says so where it can: one that proves
 * a session answers as that session, and a person's own (a person signed in, or a token acting
 * for its owner with the person scope and no session) posts as the person. Where it says
 * neither, as the shared token, or `whoami` gives no answer, the post's own session does: this
 * session answers a post of its own conversation, and posts as a person in another's.
 */
async function postsAsPerson(context: CommandContext, conversation: string): Promise<boolean> {
  const whoami = await context.client.whoami().catch(() => undefined);
  if (whoami !== undefined) {
    if (whoami.kind === "user") return true;
    if (typeof whoami.session === "string" && whoami.session !== "") return false;
    if (typeof whoami.owner === "string" && whoami.scopes?.includes("person") === true) {
      return true;
    }
  }
  return conversation !== context.hostSession;
}

/** Where a bare `reply_to` posts: the issue or the document of the comment it names, or that
 *  comment's direct conversation, with its session where the read named one. */
type ReplyParent =
  | { readonly kind: "owned"; readonly owner: Owner; readonly artifact?: string }
  | { readonly kind: "direct"; readonly session: string | undefined };

/**
 * The conversation of comment `id`, read as this session. Dispatch refuses the read of a post of
 * a direct conversation, and of nothing else, to a session outside it (403 THREAD_FORBIDDEN) and
 * to a caller that names no session (400 SESSION_REQUIRED), so either refusal says the comment is
 * such a post, whose session the read did not name. A comment on no issue, no document and in no
 * direct conversation is a carried post to a role that no session owns yet, which is answered as
 * a direct post is.
 */
async function replyParent(context: CommandContext, id: string): Promise<ReplyParent> {
  const { client, hostSession } = context;
  let read: CommentRead;
  try {
    read = await client.getComment(id, {}, undefined, hostSession || undefined);
  } catch (error) {
    if (
      (dispatchAnswered(error, 403) && error.code === "THREAD_FORBIDDEN") ||
      (dispatchAnswered(error, 400) && error.code === "SESSION_REQUIRED")
    ) {
      return { kind: "direct", session: undefined };
    }
    throw refuseMissingPost(error, { kind: "comment", id });
  }
  const parent = read.comment;
  if (typeof parent.direct_session_id === "string") {
    return { kind: "direct", session: parent.direct_session_id };
  }
  if (parent.issue_key !== null) {
    return { kind: "owned", owner: { kind: "issue", issue: parent.issue_key } };
  }
  if (typeof parent.artifact_id === "string") {
    const artifact = await client.getArtifact(parent.artifact_id);
    return {
      kind: "owned",
      owner: { kind: "project", project: artifact.project },
      artifact: artifact.id,
    };
  }
  return { kind: "direct", session: undefined };
}

/** How a post of a direct conversation points the agent at that conversation. */
function commentConversationReadBack(commentId: string): string {
  return `${commandLine("dispatch_read", { comment: commentId })} reads the conversation back.`;
}

/** The mentions and the delivery mode a comment call names, as the comment routes take them. */
function mentionsAndDelivery(args: CommandContext["args"]): {
  readonly mentions?: { readonly target: string }[];
  readonly delivery?: string;
} {
  // The schema already refused more mentions than Dispatch takes and any target that is neither
  // role:<name> nor session:<id>, in the server's own words, so each value is sent as it came.
  const mentions = optionalStringArray(args, "mentions");
  return {
    ...(mentions === undefined ? {} : { mentions: mentions.map((target) => ({ target })) }),
    ...defined("delivery", optionalString(args, "delivery")),
  };
}

/**
 * A person's direct post to `session`, `POST /api/v1/agents/{session_id}/comments`, in that
 * session's own conversation, or with `replyTo` the person's next post in it. Its pictures go to
 * that conversation. The route answers once the post's first attempt settled, or within a second
 * with it pending, so its state says whether the session has the words.
 */
async function directPostCommand(
  context: CommandContext,
  session: string,
  replyTo: ReplyTarget | undefined
): Promise<DispatchToolResult> {
  const { args, client, postWithPictures } = context;
  const body = await postWithPictures(stringArg(args, "body"), `agent/${session}`, (upload) =>
    client.agentArtifact(session, upload)
  );
  const post = await client.agentComment(session, {
    body,
    ...(replyTo === undefined ? {} : { reply_to: replyTo.id }),
    ...(replyTo?.block === undefined ? {} : { reply_to_block: replyTo.block }),
    ...mentionsAndDelivery(args),
  });
  const attempt = post.deliveries?.at(-1);
  return withWriteRecipients(
    {
      text: `Posted comment ${post.id} to session ${session}; ${arrivalText(attempt, "post")}. ${commentConversationReadBack(post.reply_to ?? post.id)}`,
      details: {
        session,
        comment: post.id,
        ...(attempt === undefined ? {} : { delivery: attempt.state }),
        ...(replyTo === undefined ? {} : { reply_to: replyTo.id }),
      },
    },
    post
  );
}

/**
 * This session's answer to a post of its direct conversation, `POST
 * /api/v1/comments/{id}/direct-replies`, as `dispatch message --in-reply-to` answers a direct
 * message: attempt 1 is the attempt that delivered the post here, since a person's post is
 * delivered as attempt 1 when it is created, and Dispatch takes the answer as proof the post
 * arrived. A model calling it means to post, so it asks to follow up: once the attempt is
 * answered, Dispatch posts new text as this session's follow-up under its first answer. Its
 * pictures go to this session's own conversation.
 */
async function directReplyCommand(
  context: CommandContext,
  replyTo: ReplyTarget
): Promise<DispatchToolResult> {
  const { args, client, actor, pictures, postWithPictures, hostSession } = context;
  const written = stringArg(args, "body");
  let body = written;
  if (pictures.length > 0) {
    if (!hostSession) {
      throw new Error("host session id is required to send pictures in a direct conversation");
    }
    body = await postWithPictures(written, `agent/${hostSession}`, (upload) =>
      client.agentArtifact(hostSession, upload)
    );
  }
  const id = replyTo.id;
  const reply = await client.directReply(
    id,
    {
      body,
      attempt: 1,
      actor,
      ...(replyTo.block === undefined ? {} : { reply_to_block: replyTo.block }),
    },
    { followUp: true }
  );
  // Text this session already posted in the conversation posts nothing, and Dispatch says so.
  if (reply.duplicate === true && reply.body === body) {
    return withWriteRecipients(
      {
        text:
          `Dispatch already has this exact text in the conversation (comment ${reply.id}); ` +
          "nothing new was posted. Send different text if you have more to say.",
        details: { comment: reply.id, reply_to: id, posted: false, duplicate: true },
      },
      reply
    );
  }
  // A Dispatch that keeps one answer per attempt hands back the stored answer and posts nothing.
  if (reply.body !== body) {
    return withWriteRecipients(
      {
        text:
          `Comment ${id} was already answered by comment ${reply.id}; Dispatch kept that answer ` +
          "and posted nothing. Wait for their next post rather than answering this one again.",
        details: { comment: reply.id, reply_to: id, posted: false },
      },
      reply
    );
  }
  const readBack = commentConversationReadBack(id);
  const follows = reply.answers == null || reply.answers === id ? undefined : reply.answers;
  return withWriteRecipients(
    {
      text:
        follows === undefined
          ? `Replied to comment ${id} with comment ${reply.id}. ${readBack}`
          : `Replied to comment ${id} with comment ${reply.id}, a follow-up threaded under your ` +
            `reply ${follows}. ${readBack}`,
      details: {
        comment: reply.id,
        reply_to: id,
        posted: true,
        ...(follows === undefined ? {} : { follows }),
      },
    },
    reply
  );
}

/** A comment on `owner`, an issue or a project, on the document `artifactReference` names where
 *  it names one: a comment, a reply in its thread, or a reply under an ask. */
async function ownedComment(
  context: CommandContext,
  owner: Owner,
  artifactReference: string | undefined
): Promise<DispatchToolResult> {
  const { args, client, actor, input, resolveDocument, postWithPictures } = context;
  const issueOf = (): string => {
    if (owner.kind !== "issue") throw new Error("issue is required");
    return owner.issue;
  };
  const resolved =
    owner.kind === "project" || artifactReference !== undefined
      ? await resolveDocument(owner, artifactReference)
      : undefined;
  const anchored = resolved ? anchor(resolved.artifact, args) : undefined;
  const replyTo = itemReplyTo(args, "reply_to");
  const replyToAskTarget = itemReplyTo(args, "reply_to_ask");
  const replyToAsk =
    replyToAskTarget === undefined
      ? undefined
      : await resolveReplyToAsk(input.tool, client, owner, resolved, replyToAskTarget.id);
  // reply_to and reply_to_ask are mutually exclusive, so at most one names a block: a block
  // of the comment reply_to answers, or the part of the ask reply_to_ask threads under.
  const replyToBlock = replyTo?.block ?? replyToAskTarget?.block;
  // The schema already refused reply_to alongside reply_to_ask, turn without reply_to_ask,
  // and a turn outside agent|human, so the value is the contract's shape.
  const requestedTurn = optionalString(args, "turn") as CreateCommentInput["turn"];
  const written = stringArg(args, "body");
  const body =
    owner.kind === "project"
      ? await postWithPictures(written, owner.project, (upload) =>
          client.projectArtifact(owner.project, upload)
        )
      : await postWithPictures(written, owner.issue, (upload) =>
          client.artifact(owner.issue, upload)
        );
  const commentInput: CreateCommentInput = {
    body,
    ...(anchored === undefined ? {} : { anchor: anchored }),
    ...(replyTo === undefined ? {} : { reply_to: replyTo.id }),
    ...(replyToBlock === undefined ? {} : { reply_to_block: replyToBlock }),
    ...(replyToAsk === undefined ? {} : { ask_id: replyToAsk }),
    ...(requestedTurn === undefined ? {} : { turn: requestedTurn }),
    ...mentionsAndDelivery(args),
    actor,
  };
  const comment =
    resolved?.owner.kind === "project"
      ? await client.artifactComment(resolved.artifact.id, commentInput)
      : await client.comment(issueOf(), commentInput);
  const commentOwner = resolved === undefined ? issueTopic(issueOf()) : resolvedTopic(resolved);
  const commentDetails =
    resolved === undefined
      ? { issue: comment.issue_key, comment: comment.id }
      : writeResultDetails(resolved, { comment: comment.id });
  const isAskReply = replyToAsk !== undefined;
  const adviceLines = renderAdvice(input.tool, commentOwner.label, comment.advice, {
    isAskReply,
    replyToOwnAsk:
      replyToAsk !== undefined &&
      (comment.advice?.your_open_asks?.some((ask) => ask.id === replyToAsk) ?? false),
    legionRunsIssue: await legionRunsPostedIssue(
      client,
      input.tool,
      comment.issue_key,
      comment.advice,
      isAskReply
    ),
  });
  if (replyToAsk !== undefined) {
    // The server answers whom the ask waits on now that this comment is its newest reply. It
    // differs from this comment's turn for an agent reply on a moved approval request.
    const askState =
      comment.ask_waiting_on === undefined ? "" : `; ask now waiting on ${comment.ask_waiting_on}`;
    // A reply meant for the human that leaves the ask with the agent landed on an approval
    // request a newer version moved: say why, and name the call that hands it back.
    const moved =
      requestedTurn !== "agent" && comment.ask_waiting_on === "agent"
        ? await movedApprovalLine(client, replyToAsk)
        : undefined;
    return withWriteRecipients(
      {
        text: [
          `Replied on ask ${replyToAsk} (comment ${comment.id}${askState}). ${await followsAsk(commentOwner, input.subscriptions)}`,
          ...(moved === undefined ? [] : [moved]),
          ...adviceLines,
        ].join("\n"),
        details: {
          ...commentDetails,
          ask: replyToAsk,
          follows: { ask: replyToAsk },
          ...(comment.ask_waiting_on === undefined
            ? {}
            : { ask_waiting_on: comment.ask_waiting_on }),
          ...(comment.advice === undefined ? {} : { advice: comment.advice }),
        },
      },
      comment
    );
  }
  return withWriteRecipients(
    {
      text: [
        `Posted comment ${comment.id}${await notSubscribed(commentOwner, input.subscriptions)}`,
        ...adviceLines,
      ].join("\n"),
      details: {
        ...commentDetails,
        ...(comment.advice === undefined ? {} : { advice: comment.advice }),
      },
    },
    comment
  );
}
