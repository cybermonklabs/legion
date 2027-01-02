import { type DispatchToolSpec, MERGE_BOT_STOP_REASON_MAX, mergeBotStopValidation } from "./shared";

export function dispatch_merge_bot_stop() {
  return {
    name: "dispatch_merge_bot_stop",
    order: 3625,
    example: { repo: "acme/widgets", reason: "main is red" },
    description:
      "Stop the merge bot's landings in one repository that the merge window serves, and say why, until dispatch merge-bot-resume starts them again. " +
      "Use a person's credential: a person's sign-in or personal token, or the owner proxy's session token, which acts for a person; Dispatch refuses an agent token that acts for no person, and a restricted member. " +
      "While the stop stands, the bot posts no new merge-bot success and sends no new merge call in the repository: a landing under way stops before its next merge call, a merge call already sent is not taken back, the bot still posts the merge-bot failure that takes back each success that no merge holds, and stagings stay in place. " +
      "The stop wakes the bot. A post or merge call that read the stop's state before the stop was saved can still begin while the command waits, and the command answers only after that call returned, or once Dispatch has read the records again for 65 seconds after its first read of them (a reconnect of its listener can add up to ten seconds), and then has read the registry of processes and removed the records it reports, each within ten seconds. It waits so for each such call also where it finds a send that was cut off or whose process went away, and then answers with all of them. Where Dispatch cannot read the records, or cannot read them again, it answers MERGE_BOT_STOP_UNCONFIRMED sooner. " +
      "The command succeeds only with proof that no post or merge call whose record the stop read can still begin: each one returned before its own deadline or sent nothing, each registered Dispatch process runs a release that obeys the stop, and no other stop removed records of the repository in the meantime. It prints the state that the stop made. " +
      "Otherwise it fails with MERGE_BOT_STOP_UNCONFIRMED, which names each reason, with a count for the sends and the processes: a send still open at Dispatch's last read, 65 seconds after its first read; a send whose call a deadline or its process's stop cut off, or whose forwarding the broker's proxy could not confirm, so its request may still reach GitHub; a send whose process went away; a registered Dispatch process of an earlier release, as during a rolling release or a rollback below this release; records of the sends or of the processes that Dispatch could not read in time, or that another stop removed before this stop's last read of the processes; or a request that ended before the wait did. The stop is saved all the same. " +
      "Dispatch keeps that answer under the request's key. Read the state with dispatch api --path '/api/v2/settings?include=merge_bot', check the sends in the merge bot's journal and on GitHub, and then run the command again, which sends a new stop under a new key. A new stop does not wait for a send that an earlier stop reported as cut off or gone. " +
      "Sending the state that already stands changes nothing, and the command still waits for the sends as above.",
    arguments: (z) => ({
      repo: z.string().describe("The repository, owner/name."),
      reason: z
        .string()
        .describe(
          `Why the landings stop, in your words, 1 to ${MERGE_BOT_STOP_REASON_MAX} characters.`
        ),
      json: z.boolean().describe("Print the full response as JSON.").optional(),
    }),
    validation: mergeBotStopValidation,
    strict: true,
  } as const satisfies DispatchToolSpec;
}
