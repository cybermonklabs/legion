import {
  type DispatchToolSpec,
  followersTargetValidation,
  ISSUE_REFERENCE,
  threadCommentArgument,
} from "./shared";

export function dispatch_followers() {
  return {
    name: "dispatch_followers",
    order: 1400,
    example: { comment: "01234567-0000-4000-8000-000000000001" },
    description:
      "List comment thread followers with --comment or issue subscribers with --issue. Choose one. " +
      "After a count, each comment follower row gives the session ID, reason, and title. " +
      "It gives the first reason that applies: explicit (followed), writer (commented), document (credited), or spec (credited). " +
      "Spec credit applies only to issues with no route or session claim. A session that left the thread stays out until it rejoins. " +
      "This list excludes delivery through a claim, route, or mention. " +
      "With a session claim, a person's reply skips sessions listed only for document credit. " +
      "The command refuses comments under asks. Read the ask's followers with the API path in the refusal. " +
      "For an issue, each row gives the session ID, state, and title, most recently seen first. " +
      "The state is live, unresponsive, stopped, or - if unknown. A missing title prints as -. " +
      "The mark (unsubscribe requested) after the title shows an open request to end that session's subscription. " +
      'Where Envoy could not read what every agent follows, the count reads "N or more" and a last line says that an agent may be missing. ' +
      "Omit both flags in a Legion session to use its issue.",
    arguments: (z) => ({
      comment: threadCommentArgument(z),
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
    }),
    validation: followersTargetValidation,
    strict: true,
  } as const satisfies DispatchToolSpec;
}
