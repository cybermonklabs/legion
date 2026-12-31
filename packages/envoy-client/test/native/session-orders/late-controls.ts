import type { Control } from "./controls";

/** @internal Libraries that go wrong with what comes late: a page from before a sign-in or a restore, an old word on the
 * mailbox, or a follow that is made after its list was taken in. */
export const LATE_CONTROLS: readonly Control[] = [
  {
    name: "112 a page from before the sign-in of a recovery moves the place",
    edits: [
      [
        "mailbox.ts",
        "after.moment <= state.readsFrom || (isOther",
        "(after.moment <= state.readsFrom && !state.isReadOwed) || (isOther",
      ],
    ],
    expects: /^calls: (beyond_reading|before_page) \(receipt\)/,
  },
  {
    name: "113 a doubt about the mailbox ends the wait that its page has named",
    edits: [
      [
        "mailbox.ts",
        "  if (isWaiting(state, options.now)) return undefined;\n",
        "  if (isWaiting(state, options.now) && state.otherStores === undefined) return undefined;\n",
      ],
    ],
    expects: /^calls: before_wait \(mail\)/,
    isAlone: true,
  },
  {
    name: "114 two tries of the first page that name two mailboxes start no new read",
    edits: [
      [
        "mailbox.ts",
        "    if (isOther && !state.leftStores.has(page.mailbox_id)) next = hearOther(next, page.mailbox_id);\n",
        "",
      ],
    ],
    expects: /^calls: disagreeing first-page and live mailboxes/,
    isAlone: true,
  },
  {
    name: "116 the end waits for a receipt only while it is out",
    edits: [
      [
        "session-calls.ts",
        '((!isHeld && (goes(lanes.receipt) || (lanes.receipt.hold === "repair" && hasNews(state)))) ||\n        isOut("receipt"))',
        '(isOut("receipt"))',
      ],
    ],
    expects: /^end: the end goes out before a receipt or a refusal/,
    isAlone: true,
  },
  {
    name: "117 the end does not wait for the first page that a receipt needs",
    edits: [
      [
        "session-calls.ts",
        "  if (confirmable(state).length > 0) return true;\n",
        "  return confirmable(state).length > 0;\n",
      ],
    ],
    expects: /^end: the end goes out before a receipt or a refusal/,
    isAlone: true,
  },
  {
    name: "283 the end waits for the first page of a connection though each receipt has its answer",
    edits: [
      [
        "session-calls.ts",
        "      [...numbers].some(([name, seq]) => name !== store || seq > (answered?.seq ?? -1n))\n  );",
        "      [...numbers].some(([name, seq]) => name !== store || seq > (answered?.seq ?? -1n))\n  ) || answered !== undefined;",
      ],
    ],
    expects: /^end: the end of the list waits for something else than a sign-in that is out/,
  },
];
