export const DRY_RUN_REWRITTEN = {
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

export const COMMENT_REWRITTEN =
  "The flip audit is done. Of last week's 412 refused leases, 9 went through on a retry, all within 30 seconds, so a retry wins back very little. I recommend Flip in the open question: hand a refused lease back at once and ask again on the next cycle.";

export const DRY_RUN_QUOTE =
  "> The R3 audit decides whether the mirror retries a refused lease or hands it back at once, so until it closes the flag prints today's retries.\n>\n> **Recommended: ship it as is.** It writes nothing, so the audit cannot make it wrong, only out of date for a week.\n\n";

export const COMMENT_QUOTE =
  "> Of last week's 412 refused leases, 9 went through on a retry, all within 30 seconds, so a retry wins back very little.\n\n";

export const ORDER_MESSAGE = {
  body: "The cluster team moved the window. The ledger can move on Monday only before 10:00; after that, its next slot is Thursday.\n\nThe mirror can move on any day, so if the ledger misses Monday morning, the mirror goes first and the ledger follows on Thursday.\n\nI will keep the order the open question settles on unless the ledger misses its slot.",
};

export const MESSAGE_QUOTE =
  "> The mirror can move on any day, so if the ledger misses Monday morning, the mirror goes first and the ledger follows on Thursday.\n\n";
