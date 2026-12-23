/** The texts `ask-card-quote.e2e.ts` quotes on the two views of an issue's page, each into the
 *  box that answers it: a rewritten question, a comment and a message, with what each quote puts
 *  in its box. Every word here is invented. */

/** One question's wording: its question and options. */
interface Wording {
  readonly question: string;
  readonly options: readonly { label: string; description?: string }[];
}

/** The rewritten dry-run question, two paragraphs of which Quote reply quotes (DRY_RUN_QUOTE). */
export const DRY_RUN_REWRITTEN: Wording = {
  options: [
    {
      description: "The flag ships on Monday and prints today's retries until the audit closes.",
      label: "Ship as is",
    },
    {
      description: "The flag waits for the release after the audit, about two weeks.",
      label: "Hold",
    },
  ],
  question:
    "Should the lease tool's new `--dry-run` flag ship in Monday's release, or wait until the R3 audit has closed?\n\n`--dry-run` prints what the tool would hand back and writes nothing. The R3 audit decides whether the mirror retries a refused lease or hands it back at once, so until it closes the flag prints today's retries.\n\n**Recommended: ship it as is.** It writes nothing, so the audit cannot make it wrong, only out of date for a week.",
};

/** The lease-mirror implementer's comment on PANE-5, posted as its own plain comment: the
 *  outcome of the flip audit, a sentence of which Quote reply quotes (COMMENT_QUOTE). */
export const COMMENT_REWRITTEN =
  "The flip audit is done. Of last week's 412 refused leases, 9 went through on a retry, all within 30 seconds, so a retry wins back very little. I recommend Flip in the open question: hand a refused lease back at once and ask again on the next cycle.";

/** What each quote of Quote reply puts in its box, as the demo's run checked it. Two paragraphs
 *  of the rewritten dry-run question, the recommendation's bold kept. */
export const DRY_RUN_QUOTE =
  "> The R3 audit decides whether the mirror retries a refused lease or hands it back at once, so until it closes the flag prints today's retries.\n>\n> **Recommended: ship it as is.** It writes nothing, so the audit cannot make it wrong, only out of date for a week.\n\n";
/** A sentence of the comment, in its thread's reply box. */
export const COMMENT_QUOTE =
  "> Of last week's 412 refused leases, 9 went through on a retry, all within 30 seconds, so a retry wins back very little.\n\n";
/** The rollout architect's note on PANE-3's Conversation tab, written 95 minutes before the row
 *  reads it, and its middle paragraph quoted in the tab's composer. */
export const ORDER_MESSAGE = {
  body: "The cluster team moved the window. The ledger can move on Monday only before 10:00; after that, its next slot is Thursday.\n\nThe mirror can move on any day, so if the ledger misses Monday morning, the mirror goes first and the ledger follows on Thursday.\n\nI will keep the order the open question settles on unless the ledger misses its slot.",
  minutesAgo: 95,
};
export const MESSAGE_QUOTE =
  "> The mirror can move on any day, so if the ledger misses Monday morning, the mirror goes first and the ledger follows on Thursday.\n\n";
