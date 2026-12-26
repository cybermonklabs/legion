import {
  type DispatchToolSpec,
  FOLLOWERS_TARGET_RULE,
  followersTargetValidation,
  ISSUE_REFERENCE,
  threadCommentArgument,
} from "./shared";

export const dispatch_followers = {
  name: "dispatch_followers",
  order: 1400,
  example: { comment: "01234567-0000-4000-8000-000000000001" },
  description:
    "Print the sessions that follow a comment thread, with how each follows it, or the sessions subscribed to an issue. It writes nothing. " +
    "With comment, the first line is `Thread of comment <id>: <n> followers`, where id is the comment's full id, and then one line, `<session_id> <how> <title>`, for each session a person's later reply in the thread reaches in one of four ways, which how names. " +
    "how is explicit for a session that followed the thread with dispatch follow --comment, writer for one that wrote a comment in the thread, document for one the thread's document credits, and spec for one the issue's spec credits. " +
    "A spec session is listed only while the comment's issue has no route and no session claimant, since only then does a person's comment reach it. " +
    "A session is listed once, under the first of explicit, writer, document and spec that names it. " +
    "The thread's writers come first, its first comment's then each reply's in the order they were written, then the document's credits, then the sessions that follow it and are none of these, then the spec's credits. " +
    "A session that left the thread with dispatch unfollow --comment, and wrote nothing in it since, is not listed, whichever way it followed. " +
    "Delivery applies one rule the list does not model: on an issue a session claims, a person's comment does not reach a session the thread's document alone credits, which the list still names as document. " +
    "The issue's claim holder, the session the issue is routed to and a session a reply mentions are reached by their own rules and are not listed. " +
    "A comment in an ask's thread is refused with 409 ASK_THREAD: an ask's followers are the ask's own. " +
    "With issue, the first line is `<KEY>: <n> subscribers`, and then each session whose Envoy subscriptions deliver the issue's events prints one line, `<session_id> <state> <title>`, newest heartbeat first. " +
    "state is live or unresponsive, as the Envoy listener judges the session, or - where the listener holds no record of it. " +
    "Dispatch reads that list from the Envoy listener, and answers 503 ENVOY_UNAVAILABLE or ENVOY_REFILLING when it cannot. " +
    "A field with no value prints -, and the title comes last, since it can hold spaces. " +
    `${FOLLOWERS_TARGET_RULE} ${ISSUE_REFERENCE} A Legion session may leave both out: LEGION_ISSUE names its issue.`,
  arguments: (z) => ({
    comment: threadCommentArgument(z),
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
  }),
  validation: followersTargetValidation,
  strict: true,
} as const satisfies DispatchToolSpec;
