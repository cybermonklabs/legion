import {
  type Artifact,
  type Comment,
  type CreateCommentInput,
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  type MessageDelivery,
  type MessageDeliveryMode,
} from "@legion/contracts";
import { commandLine, commandName } from "../dispatch-command";
import type { AsOfRead, DispatchClient } from "../dispatch-http";
import {
  dispatchChildRef,
  dispatchIssueRef,
  issueTopic,
  parseDispatchRef,
} from "../dispatch-owner";
import { LONE_SURROGATE } from "../frame-json";
import { ToolInputError } from "../tool-input-errors";
import { legionRunsPostedIssue, renderAdvice } from "./advice";
import { movedApprovalLine, resolveReplyToAsk, setAskFollow } from "./asks";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalString,
  optionalStringArray,
  stringArg,
} from "./context";
import { anchor, readRefOwner, resolveArtifact } from "./document-targets";
import {
  dispatchAnswered,
  refusalWithCode,
  refuseMissingOfRef,
  refuseMissingPost,
  throughPostCorrections,
} from "./failures";
import {
  itemReplyTo,
  messageArgumentId,
  messageArgumentProblem,
  messageInReplyTo,
  normalizeUUID,
  refOwnerName,
  refuseItemOffRef,
  resolveIdPrefix,
} from "./refs";
import {
  commentOwnerResult,
  followsAsk,
  notSubscribed,
  resolvedTopic,
  withWriteRecipients,
  writeResultDetails,
} from "./results";
import { orDash } from "./steps";

/**
 * The comment a `comment` argument names: its full id, and the project document it is on where
 * the reference named one. A bare id is read as it is; a reference resolves a prefix against
 * its owner's comments and then holds the comment read to that owner, so a full id under the
 * wrong owner is refused rather than written to. `argumentProblems` refused any dispatch://
 * value that is not a comment reference.
 */
export async function resolveCommentArgument(
  tool: string,
  reference: string,
  client: DispatchClient
): Promise<{ readonly id: string; readonly document?: Artifact }> {
  const ref = reference.startsWith("dispatch://") ? parseDispatchRef(reference) : null;
  if (ref === null) return { id: reference };
  let id = reference;
  let document: Artifact | undefined;
  if (ref.owner.kind === "issue") {
    const issueKey = ref.owner.issue;
    id = await resolveIdPrefix(tool, "comment", ref.id, refOwnerName(ref), () =>
      client.getComments(issueKey)
    );
  } else {
    // The document is read once, here: the prefix match, the check that the comment read is on
    // it, and the owner read of a failing comment read below all use this one read.
    const artifact = (await resolveArtifact(client, ref.owner, ref.artifact, { canonical: true }))
      .artifact;
    document = artifact;
    id = await resolveIdPrefix(tool, "comment", ref.id, refOwnerName(ref), () =>
      client.getArtifactComments(artifact.id)
    );
  }
  const read = await client.getComment(id).catch(async (error: unknown) => {
    throw await refuseMissingOfRef(
      error,
      "comment",
      id,
      ref.owner,
      refOwnerName(ref),
      readRefOwner(client, ref.owner, async () => document)
    );
  });
  await refuseItemOffRef(tool, "comment", ref, reference, read.comment, async () =>
    document === undefined ? "" : document.id
  );
  return { id, ...(document === undefined ? {} : { document }) };
}

/**
 * The message a `message` argument of an edit or a delete, or the `ref` of a `dispatch read`
 * history read, names: the full uuid it carries, or the id a reference's prefix matches among
 * its issue's messages, replies included. A bare id is the message itself; a reference holds the
 * message to the issue it names, as `resolveCommentArgument` holds a comment to its owner, so a
 * full uuid under the wrong issue is refused rather than written to. `argument` is the argument
 * the caller took the value from, which the refusal of a value naming no message names:
 * `argumentProblems` refuses a correction's `message` before the call, while a history read's
 * `ref` is checked there for its kind alone and reaches this refusal. `session` is the host
 * session the thread is read as, empty or undefined for a caller with none. A history read at a
 * cut resolves the message among the messages that stood at that cut (`read`).
 */
export async function resolveMessageArgument(
  tool: string,
  argument: "message" | "ref",
  reference: string,
  client: DispatchClient,
  session: string | undefined,
  read: AsOfRead = {}
): Promise<string> {
  const named = messageArgumentId(reference);
  if (named === undefined) throw new ToolInputError(tool, [messageArgumentProblem(argument)]);
  const ref = named.ref;
  if (ref === undefined) return named.id;
  const issueKey = ref.owner.issue;
  const id = await resolveIdPrefix(tool, "message", named.id, issueKey, async () =>
    (await client.issueMessages(issueKey, read)).flatMap((thread) => [
      thread.message,
      ...(thread.replies ?? []),
    ])
  );
  // The thread the message belongs to, read by its id alone, names the issue it is really on:
  // the listing above resolves a prefix among this issue's messages, but a full uuid names a
  // message of any issue. A message is on an issue or on none, so no document is read for it.
  const thread = await client
    .getMessageThread(id, session === "" ? undefined : session, read)
    .catch(async (error: unknown) => {
      throw await refuseMissingOfRef(error, "message", id, ref.owner, issueKey, () =>
        client.getIssue(issueKey, read)
      );
    });
  await refuseItemOffRef(
    tool,
    "message",
    ref,
    reference,
    { id, issue_key: thread.message.issue_key },
    async () => ""
  );
  return id;
}

/** The issue a corrected message sits on. Only a message on an issue is edited or deleted, a
 *  rule the server holds every such write to (409 NOT_AN_ISSUE_MESSAGE), so an answer carrying
 *  no issue is a server that does not keep it. */
function messageIssueKey(message: { readonly issue_key: string | null }): string {
  if (message.issue_key === null) throw new Error("the corrected message names no issue");
  return message.issue_key;
}

/**
 * The write `write` makes of the comment the call's `comment` argument names, resolved as every
 * comment argument is (`resolveCommentArgument`), with the label and the details of the comment's
 * owner. A Dispatch `404 NOT_FOUND` of the write names the comment (`refuseMissingPost`).
 */
async function writeOnComment<T extends Pick<Comment, "id" | "issue_key" | "artifact_id">>(
  context: CommandContext,
  write: (id: string) => Promise<T>
): Promise<{
  readonly comment: T;
  readonly label: string;
  readonly details: Record<string, unknown>;
}> {
  const { args, client, input } = context;
  const reference = stringArg(args, "comment");
  const { id, document } = await resolveCommentArgument(input.tool, reference, client);
  const comment = await write(id).catch((error: unknown) => {
    throw refuseMissingPost(error, { kind: "comment", id });
  });
  return { comment, ...(await commentOwnerResult(client, comment, document)) };
}

/** `dispatch resolve-comment`: close a comment thread on an issue or a document. */
export async function resolveCommentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { client, actor } = context;
  const { comment, label, details } = await writeOnComment(context, (id) =>
    client.resolveComment(id, actor)
  );
  return withWriteRecipients(
    { text: `Resolved comment ${comment.id} on ${label}.`, details },
    comment
  );
}

/** `dispatch reopen-comment`: open a resolved comment thread again. */
export async function reopenCommentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { client, actor } = context;
  const { comment, label, details } = await writeOnComment(context, (id) =>
    client.reopenComment(id, actor)
  );
  return withWriteRecipients(
    { text: `Reopened comment ${comment.id} on ${label}.`, details },
    comment
  );
}

/** What an accept says of the live document after its answer's `lost`: nothing where the live
 *  document holds the accepted text, or where an answer names no `lost`; otherwise that the
 *  caller should read the document again. `null` is a check that reached no verdict, as an
 *  edit's `lost_ops` reads it (`docEditCommand`). */
function acceptedTextLine(lost: boolean | null | undefined): string {
  if (lost === true) {
    return " A change made at the same time has already taken the accepted text out of the live document: read it again.";
  }
  if (lost === null) {
    return " Dispatch could not confirm that the live document still holds the accepted text, because the document is being reloaded or holds a tree too deep to read: read it again.";
  }
  return "";
}

/** `dispatch accept-suggestion`: write a suggestion's replacement into its document. */
export async function acceptSuggestionCommand(
  context: CommandContext
): Promise<DispatchToolResult> {
  const { client, actor } = context;
  const { comment, label, details } = await writeOnComment(context, (id) =>
    client.acceptSuggestion(id, actor)
  );
  return withWriteRecipients(
    {
      text: `Accepted suggestion ${comment.id} on ${label}: its replacement is in the document, as a new version, and its thread is resolved.${acceptedTextLine(comment.lost)}`,
      details,
    },
    comment
  );
}

/** `dispatch reject-suggestion`: take a suggestion out of its document. */
export async function rejectSuggestionCommand(
  context: CommandContext
): Promise<DispatchToolResult> {
  const { client, actor } = context;
  const { comment, label, details } = await writeOnComment(context, (id) =>
    client.rejectSuggestion(id, actor)
  );
  return withWriteRecipients(
    {
      text: `Rejected suggestion ${comment.id} on ${label}: it is out of the document, and its thread is resolved.`,
      details,
    },
    comment
  );
}

/**
 * The full id of the comment `reference` names for a follow or a leave of its thread, or for the
 * read of the thread's followers (`followersCommand`). A reference resolves as every comment
 * argument does (`resolveCommentArgument`); a bare whole uuid is that comment; a bare 8+ hex
 * prefix is read from Dispatch, whose prefix layer resolves it as the follower routes do, so the
 * request names the comment's full id and the result can print it. `argumentProblems` refused a
 * value that is none of these.
 */
async function threadCommentId(
  tool: string,
  reference: string,
  client: DispatchClient
): Promise<string> {
  if (reference.startsWith("dispatch://")) {
    return (await resolveCommentArgument(tool, reference, client)).id;
  }
  const whole = normalizeUUID(reference);
  if (whole !== undefined) return whole;
  const read = await client.getComment(reference).catch((error: unknown) => {
    throw refuseMissingPost(error, { kind: "comment", id: reference });
  });
  return read.comment.id;
}

/**
 * `dispatch follow` and `dispatch unfollow`: with `ask`, `setAskFollow`; with `comment`, have the
 * later replies of the thread that comment is in reach this session, or stop them. Any comment of
 * the thread names it, and Dispatch records the choice on the thread's root. After a leave, a
 * reply that mentions the session still reaches it, the session's next comment in the thread
 * rejoins it, the issue's claim holder keeps getting every reply until it releases the claim, and
 * a session the issue is routed to keeps getting them while the route names it. The
 * contract refused a call that names both or neither, and `argumentProblems` a comment value that
 * is no comment id or comment reference.
 */
async function setFollow(context: CommandContext, follow: boolean): Promise<DispatchToolResult> {
  const { args, client, actor, input, hostSession: sessionId } = context;
  if (!sessionId) {
    throw new Error(`host session id is required for dispatch ${commandName(input.tool)}`);
  }
  const reference = optionalString(args, "comment");
  if (reference === undefined) return setAskFollow(context, sessionId, follow);
  const id = await threadCommentId(input.tool, reference, client);
  const missing = (error: unknown): never => {
    throw refuseMissingPost(error, { kind: "comment", id });
  };
  if (!follow) {
    const answer = await client.unfollowCommentThread(id, sessionId, actor).catch(missing);
    return withWriteRecipients(
      {
        text: `Left the thread of comment ${id}: its replies no longer reach this session; a reply that mentions it still does, the session that holds the issue's claim keeps getting every reply until it releases the claim (dispatch claim --release), and a session the issue is routed to keeps getting them while the route names it.`,
        details: { comment: id },
      },
      answer
    );
  }
  const answer = await client.followCommentThread(id, sessionId, actor).catch(missing);
  return withWriteRecipients(
    {
      text: `Following the thread of comment ${id}: its replies reach this session directly.`,
      details: { comment: id },
    },
    answer
  );
}

/** `dispatch follow`: follow an ask or a comment thread (`setFollow`). */
export function followCommand(context: CommandContext): Promise<DispatchToolResult> {
  return setFollow(context, true);
}

/** `dispatch unfollow`: unfollow an ask or leave a comment thread (`setFollow`). */
export function unfollowCommand(context: CommandContext): Promise<DispatchToolResult> {
  return setFollow(context, false);
}

/**
 * `dispatch followers`: with `comment`, the sessions Dispatch lists as reached by a person's later
 * reply in the thread that comment is in, each with how (explicit, writer, document or spec); with
 * `issue`, the sessions whose Envoy subscriptions deliver the issue's events, each with the state
 * the listener holds for it. Each prints a summary line, then one line per session, the title last
 * since it can hold spaces and a field with no value as `-`. Any comment of the thread names it,
 * resolved to its whole id first (`threadCommentId`), so the line names the id the read used. The
 * read's refusal of a comment it does not hold, `404 COMMENT_NOT_FOUND`, names that id itself, so
 * it passes as it came. The contract refused a call that names both or neither,
 * `resolveOwnerArguments` left a call by comment without an issue, and `argumentProblems` refused
 * a comment value that is no comment id or comment reference.
 */
export async function followersCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, input, issue } = context;
  const reference = optionalString(args, "comment");
  if (reference === undefined) {
    const key = await client.resolveIssue(issue());
    const subscribers = await client.listIssueSubscribers(key);
    return {
      text: [
        `${key}: ${subscribers.length} subscribers`,
        ...subscribers.map(
          (subscriber) =>
            `${subscriber.session_id} ${orDash(subscriber.state)} ${orDash(subscriber.title)}`
        ),
      ].join("\n"),
      details: { issue: key, subscribers },
    };
  }
  const id = await threadCommentId(input.tool, reference, client);
  const { followers } = await client.listCommentThreadFollowers(id);
  return {
    text: [
      `Thread of comment ${id}: ${followers.length} followers`,
      ...followers.map(
        (follower) => `${follower.session_id} ${follower.how} ${orDash(follower.title)}`
      ),
    ].join("\n"),
    details: { comment: id, followers },
  };
}

/** `dispatch edit-comment`: the author replaces the body of their own comment. */
export async function editCommentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, configUrl } = context;
  const reference = stringArg(args, "comment");
  const { id, document } = await resolveCommentArgument(input.tool, reference, client);
  const comment = await throughPostCorrections(
    input.tool,
    configUrl,
    client.editComment(id, { body: stringArg(args, "body"), actor }),
    { kind: "comment", id }
  );
  const { label, details } = await commentOwnerResult(client, comment, document);
  // The answer proves the edit landed and nothing else. A build that takes the edit and keeps no
  // earlier body answers the same way, so a sentence here about the kept body would be this
  // command telling a person something its own answer does not show.
  return withWriteRecipients(
    { text: `Edited comment ${comment.id} on ${label}.`, details },
    comment
  );
}

/** What each delete command says the delete leaves readable: no read of the post gives its body
 *  again, and the event log keeps what its events already wrote. The events of a reply that
 *  quote the post - the reply's creation, and each edit of the reply written before the delete -
 *  keep the preview of it they carried (`reply_block.text` of a reply naming a block,
 *  `reply_body` of a message reply, which holds one whether or not the reply named a block): the
 *  creation's is the post as it read when the reply was written, and an edit's the post as it
 *  read when the edit was written. A reply's own delete event carries no text of the post it
 *  answers, so it keeps none. Of a comment, the document's events written before the delete also
 *  keep the name an accepted suggestion gave its version, which was the comment's body: the
 *  accept's `artifact.version`, and an `artifact.renamed`, which carries every version. The
 *  version itself is renamed by the delete. */
const DELETED_MESSAGE_READS =
  "No read of it gives its body again; the events of a reply's creation and of each edit of the " +
  "reply written before the delete keep the preview of it they carried.";
const DELETED_COMMENT_READS =
  "No read of it gives its body again; the events of a reply's creation and of each edit of the " +
  "reply written before the delete keep the preview of it they carried, and the document's " +
  "events written before the delete keep the name an accepted suggestion gave its version.";

/**
 * The delete `call` makes of `post`, through `throughPostCorrections`, with Dispatch's
 * `409 DELETE_CONTENDED` reported under its code and with what to do. It is the one refusal of
 * either delete that asks for nothing but the same call again: a send of the post moved while the
 * delete was being written, so nothing was written and the next call reads the post's sends as
 * they stand then. Every other refusal (403 NOT_AUTHOR, 409 POST_DELETED, 409
 * NOT_AN_ISSUE_MESSAGE) asks the caller to change something first and reaches them as
 * `throughPostCorrections` leaves it, which rewrites Dispatch's `404 NOT_FOUND` of the post to name
 * it and a router's no-route 404 to say this Dispatch predates post corrections. Untouched, this
 * one reaches them as prose with its code hidden, which reads as a failure to work out rather than
 * a write to repeat, as `dispatch result`'s CHECK_CONTENDED would.
 */
async function throughDelete<T>(
  context: CommandContext,
  call: Promise<T>,
  post: { readonly kind: "comment" | "message"; readonly id: string }
): Promise<T> {
  try {
    return await throughPostCorrections(context.input.tool, context.configUrl, call, post);
  } catch (error) {
    if (dispatchAnswered(error, 409) && error.code === "DELETE_CONTENDED") {
      // Dispatch's own words already say nothing was written, so the clause says only what that
      // leaves and what to do.
      throw refusalWithCode(
        error,
        `${post.kind} ${post.id} stands: run the same dispatch delete-${post.kind} command again`
      );
    }
    throw error;
  }
}

/** `dispatch delete-comment`: the author withdraws their own comment. */
export async function deleteCommentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input } = context;
  const reference = stringArg(args, "comment");
  const { id, document } = await resolveCommentArgument(input.tool, reference, client);
  const comment = await throughDelete(context, client.deleteComment(id, actor), {
    kind: "comment",
    id,
  });
  const { label, details } = await commentOwnerResult(client, comment, document);
  return withWriteRecipients(
    {
      text: `Deleted comment ${comment.id} on ${label}. ${DELETED_COMMENT_READS}`,
      details,
    },
    comment
  );
}

/** `dispatch edit-message`: the author replaces the body of their own issue message. */
export async function editMessageCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, configUrl, hostSession } = context;
  const id = await resolveMessageArgument(
    input.tool,
    "message",
    stringArg(args, "message"),
    client,
    hostSession
  );
  const message = await throughPostCorrections(
    input.tool,
    configUrl,
    client.editMessage(id, { body: stringArg(args, "body"), actor }),
    { kind: "message", id }
  );
  const issue = messageIssueKey(message);
  // The answer proves the edit landed; what became of the body it replaced is the history read's
  // to answer, as the comment edit above says.
  return withWriteRecipients(
    {
      text: `Edited message ${message.id} on ${issue}.`,
      details: { issue, message: message.id },
    },
    message
  );
}

/** `dispatch delete-message`: the author withdraws their own issue message. */
export async function deleteMessageCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, hostSession } = context;
  const id = await resolveMessageArgument(
    input.tool,
    "message",
    stringArg(args, "message"),
    client,
    hostSession
  );
  const message = await throughDelete(context, client.deleteMessage(id, actor), {
    kind: "message",
    id,
  });
  const issue = messageIssueKey(message);
  return withWriteRecipients(
    {
      text: `Deleted message ${message.id} on ${issue}. ${DELETED_MESSAGE_READS}`,
      details: { issue, message: message.id },
    },
    message
  );
}

/** `dispatch comment`: post a comment, a reply in a thread, or a reply under an ask. */
export async function commentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, documentOwner, resolveDocument, writePictures, issue } =
    context;
  const artifactReference = optionalString(args, "artifact");
  const owner = documentOwner();
  const resolved =
    owner.kind === "project" || artifactReference === undefined
      ? owner.kind === "project"
        ? await resolveDocument(owner, artifactReference)
        : undefined
      : await resolveDocument(owner, artifactReference);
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
  // The schema already refused more mentions than Dispatch takes and any target that is neither
  // role:<name> nor session:<id>, in the server's own words, so each value is sent as it came.
  const mentions = optionalStringArray(args, "mentions");
  const body = await writePictures(resolved, stringArg(args, "body"));
  const commentInput: CreateCommentInput = {
    body,
    ...(anchored === undefined ? {} : { anchor: anchored }),
    ...(replyTo === undefined ? {} : { reply_to: replyTo.id }),
    ...(replyToBlock === undefined ? {} : { reply_to_block: replyToBlock }),
    ...(replyToAsk === undefined ? {} : { ask_id: replyToAsk }),
    ...(requestedTurn === undefined ? {} : { turn: requestedTurn }),
    ...(mentions === undefined ? {} : { mentions: mentions.map((target) => ({ target })) }),
    actor,
  };
  const comment =
    resolved?.owner.kind === "project"
      ? await client.artifactComment(resolved.artifact.id, commentInput)
      : await client.comment(issue(), commentInput);
  const commentOwner = resolved === undefined ? issueTopic(issue()) : resolvedTopic(resolved);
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

/** `dispatch suggest`: propose a replacement for a passage of a document. */
export async function suggestCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, documentOwner, resolveDocument, issue } = context;
  const resolved = await resolveDocument(documentOwner(), stringArg(args, "artifact"));
  const anchored = anchor(resolved.artifact, args);
  if (anchored === undefined) throw new Error("quote is required");
  const body = optionalString(args, "body");
  const suggestionInput = {
    ...(body === undefined ? {} : { body }),
    anchor: anchored,
    replace_with: stringArg(args, "replace_with"),
    actor,
  };
  const comment =
    resolved.owner.kind === "project"
      ? await client.artifactSuggest(resolved.artifact.id, suggestionInput)
      : await client.suggest(issue(), suggestionInput);
  return withWriteRecipients(
    {
      text: `Posted suggestion ${comment.id}${await notSubscribed(resolvedTopic(resolved), input.subscriptions)}`,
      details: writeResultDetails(resolved, { comment: comment.id }),
    },
    comment
  );
}

/** How a posted message points the agent at the conversation it was written into. The two
 *  writes that post one - a reply on an issue, a message to a session - say the same sentence,
 *  and say it of their own message. */
function conversationReadBack(messageId: string): string {
  return `${commandLine("dispatch_read", { message: messageId })} reads the conversation back.`;
}

/** `dispatch message`: post on the issue's conversation, or answer a direct message. */
export async function messageCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, owner, pictures, postWithPictures, issue, hostSession } =
    context;
  const target = messageInReplyTo(args);
  const inReplyTo = target?.id;
  const written = stringArg(args, "body");
  if (owner === null && inReplyTo !== undefined) {
    // A direct message's conversation belongs to no issue, so its pictures belong to this
    // session's own conversation, where the person reads the reply.
    let body = written;
    if (pictures.length > 0) {
      if (!hostSession) {
        throw new Error("host session id is required to send pictures in a direct-message reply");
      }
      body = await postWithPictures(written, `agent/${hostSession}`, (upload) =>
        client.agentArtifact(hostSession, upload)
      );
    }
    // No owner beside an `in_reply_to`: `resolveOwnerArguments` left it that way because the
    // caller named only the message it answers, which is a human's direct message to this
    // session - a conversation with no issue to post into. `POST /messages/{id}/reply` is
    // the route for it, and it names this session's attempt of the message: the one it accepted
    // that no Stop withdrew, which is its turn; else its latest that no Stop withdrew, such as a
    // retry after a Stop; else its latest. A later attempt that is a card or that a Stop withdrew
    // is not the one the session answers. The thread read carries each message's own deliveries.
    let accepted: number | undefined;
    let open: number | undefined;
    let latest: number | undefined;
    if (actor.kind === "session") {
      const thread = await client.getMessageThread(inReplyTo, actor.id).catch(() => undefined);
      // The read checks no shape, so an answer with no `message` member names no attempt through
      // it; where its replies name none either, the reply names attempt 1, as for a failed read.
      const message =
        thread?.message?.id === inReplyTo
          ? thread.message
          : thread?.replies?.find((reply) => reply.id === inReplyTo);
      for (const delivery of message?.deliveries ?? []) {
        if (delivery.session_id !== actor.id) continue;
        const withdrawn = delivery.withdrawn_at != null;
        if (!withdrawn && delivery.accepted_at != null) accepted = delivery.attempt;
        if (!withdrawn && (open === undefined || delivery.attempt > open)) open = delivery.attempt;
        if (latest === undefined || delivery.attempt > latest) latest = delivery.attempt;
      }
    }
    // If the read gives no attempt, 1 still works: Dispatch answers a follow-up body naming
    // attempt 1, where a Stop withdrew attempt 1 or it is another session's that this session may
    // not answer, on this session's later attempt where it has one, chosen by the same rule.
    const attempt = accepted ?? open ?? latest ?? 1;
    // A model calling dispatch_message means to post, so it asks to follow up: once the
    // attempt is answered, Dispatch posts new text as this session's follow-up, threaded
    // under its first reply. The host's automatic BTW answer never asks (delivery.ts), so a
    // frame handed to the session twice cannot post a second answer.
    const reply = await client.messageReply(
      inReplyTo,
      { body, attempt, actor },
      { followUp: true }
    );
    // An attempt a Stop withdrew before this reply takes none: Dispatch stores nothing and
    // answers the attempt as it stands, which is no message. So the session is told nothing was
    // posted, and that a Stop withdrew the message where the attempt says so.
    if ("message_id" in reply) {
      const withdrawnAt = reply.withdrawn_at;
      if (withdrawnAt == null) {
        return withWriteRecipients(
          {
            text:
              `Dispatch posted nothing in reply to message ${inReplyTo}: it answered with the ` +
              "message's delivery attempt as it stands, not a reply. " +
              conversationReadBack(inReplyTo),
            details: { in_reply_to: inReplyTo, posted: false },
          },
          reply
        );
      }
      return withWriteRecipients(
        {
          text:
            `A Stop withdrew message ${inReplyTo} before Dispatch took this reply, so Dispatch ` +
            "posted nothing. Wait for their next message rather than answering this one.",
          details: { in_reply_to: inReplyTo, posted: false, withdrawn_at: withdrawnAt },
        },
        reply
      );
    }
    // Dispatch answers with the reply it stored, so its body and the sent text are compared in
    // the form Dispatch stores: each CR LF and lone CR a line feed, as a newer Dispatch stores
    // them, and each unpaired UTF-16 surrogate U+FFFD, as Go's JSON decoder reads the escape
    // JSON.stringify sends for one. An older Dispatch answers with the CRs it was sent, so its
    // answer is read in that form too.
    const storedForm = (text: string) =>
      text.replace(/\r\n?/g, "\n").replace(LONE_SURROGATE, "\uFFFD");
    const matchesSentText = storedForm(reply.body) === storedForm(body);
    // Text this session already posted in the conversation (its first reply or an earlier
    // follow-up) posts nothing, and Dispatch says so, so the session is not told it sent
    // something new.
    if (reply.duplicate === true && matchesSentText) {
      return withWriteRecipients(
        {
          text:
            `Dispatch already has this exact text in the conversation (message ${reply.id}); ` +
            "nothing new was posted. Send different text if you have more to say.",
          details: { message: reply.id, in_reply_to: inReplyTo, posted: false, duplicate: true },
        },
        reply
      );
    }
    // A Dispatch that predates follow-ups ignores `?follow_up=true` and keeps one reply per
    // attempt: it answers any second call with the stored reply - often the host's own
    // automatic BTW answer, sent before the model got here - and posts nothing. The stored
    // body is how that reads apart from a send, so this says what happened instead of reporting
    // a send that did not occur.
    if (!matchesSentText) {
      return withWriteRecipients(
        {
          text:
            `Message ${inReplyTo} was already answered by message ${reply.id}; Dispatch kept ` +
            "that reply and posted nothing. Wait for their next message rather than answering " +
            "this one again.",
          details: { message: reply.id, in_reply_to: inReplyTo, posted: false },
        },
        reply
      );
    }
    const readBack = conversationReadBack(inReplyTo);
    const parent = reply.in_reply_to ?? undefined;
    const follows = parent === inReplyTo ? undefined : parent;
    return withWriteRecipients(
      {
        text:
          follows === undefined
            ? `Replied to message ${inReplyTo} with message ${reply.id}. ${readBack}`
            : `Replied to message ${inReplyTo} with message ${reply.id}, a follow-up threaded ` +
              `under your reply ${follows}. ${readBack}`,
        details: {
          message: reply.id,
          in_reply_to: inReplyTo,
          posted: true,
          ...(follows === undefined ? {} : { follows }),
        },
      },
      reply
    );
  }
  const issueKey = issue();
  const body = await postWithPictures(written, issueKey, (upload) =>
    client.artifact(issueKey, upload)
  );
  const message = await client.message(issueKey, {
    body,
    ...(inReplyTo === undefined ? {} : { in_reply_to: inReplyTo }),
    ...(target?.block === undefined ? {} : { in_reply_to_block: target.block }),
    actor,
  });
  const messageRef = dispatchChildRef(dispatchIssueRef(issueKey), "message", message.id);
  const adviceLines = renderAdvice(input.tool, issueKey, message.advice, {
    legionRunsIssue: await legionRunsPostedIssue(client, input.tool, issueKey, message.advice),
  });
  return withWriteRecipients(
    {
      text: [
        `Posted message ${message.id} (${messageRef})${await notSubscribed(issueTopic(issueKey), input.subscriptions)}`,
        ...adviceLines,
      ].join("\n"),
      details: {
        issue: issueKey,
        message: message.id,
        ...(message.advice === undefined ? {} : { advice: message.advice }),
      },
    },
    message
  );
}

/** What `dispatch send-to-agent` says of the message's latest delivery attempt. A queued attempt
 *  is with a session that is not running, so it never reads as reached. */
function arrivalText(attempt: MessageDelivery | undefined): string {
  if (attempt === undefined) return "Dispatch recorded no delivery attempt for it";
  if (attempt.state === "failed") {
    return `its delivery failed: ${attempt.error ?? "the listener gave no reason"}`;
  }
  if (attempt.state === "pending") return "its delivery is still on its way";
  if (attempt.state === "queued") {
    return `that session is stopped, so its delivery is queued: it gets the message if it runs again within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`;
  }
  return `it reached that session as ${attempt.delivery}`;
}

/** `dispatch send-to-agent`: one message into a session's own conversation, which stands on no
 *  issue, so the call names the session rather than an owner. */
export async function sendToAgentCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const session = stringArg(args, "session");
  const inReplyTo = optionalString(args, "in_reply_to");
  // The route answers once the first attempt has settled, so its state is what says whether
  // the session has the words or whether Dispatch is still trying.
  const message = await client.agentMessage(session, {
    body: stringArg(args, "body"),
    delivery: stringArg(args, "delivery") as MessageDeliveryMode,
    ...(inReplyTo === undefined ? {} : { in_reply_to: inReplyTo }),
  });
  // Go marshals an empty delivery slice as `null`, so the route table's type is nullable;
  // either way there is no attempt to read, which `arrivalText` already says.
  const attempt = message.deliveries?.at(-1);
  const readBack = conversationReadBack(message.id);
  const arrival = arrivalText(attempt);
  return withWriteRecipients(
    {
      text: `Sent message ${message.id} to session ${session}; ${arrival}. ${readBack}`,
      details: {
        session,
        message: message.id,
        ...(attempt === undefined ? {} : { delivery: attempt.state }),
        ...(inReplyTo === undefined ? {} : { in_reply_to: inReplyTo }),
      },
    },
    message
  );
}
