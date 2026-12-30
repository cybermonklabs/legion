import type { Control } from "./controls";

/** @internal Libraries that tell the host of a standstill wrongly, or give it once more what it has or has refused. */
export const TOLD_CONTROLS: readonly Control[] = [
  {
    name: "141 the host hears of a standstill after one minute",
    edits: [["standstill.ts", "const STILL_MS = 2 * 60_000;\n", "const STILL_MS = 60_000;\n"]],
    expects: /^silence: the host hears of a standstill before it has lasted two minutes/,
  },
  {
    name: "142 the host does not hear that its mail moves again",
    edits: [
      [
        "session-watch.ts",
        '    else if (kind === "moves") notices.push({ kind: "mail-answers" });\n',
        "",
      ],
    ],
    expects: /^silence: the host never hears that its mail moves again/,
    isAlone: true,
  },
  {
    name: "143 the host hears of the same standstill at each look",
    edits: [
      [
        "standstill.ts",
        "  const still = found?.what === told?.what ? told : found;\n",
        "  const still = found;\n",
      ],
      [
        "session-watch.ts",
        '    if (kind === "stands") notices.push({ kind: "mail-silent", since: of.since });\n',
        '    if (kind !== "moves") notices.push({ kind: "mail-silent", since: of.since });\n',
      ],
    ],
    expects: /^silence: the host hears twice that its mail stands still/,
  },
  {
    name: "144 a waiting change is told with a topic that has none",
    edits: [
      [
        "session-watch.ts",
        "      topics: silent.map(({ topic }) => topic),\n",
        '      topics: [...silent.map(({ topic }) => topic), "notifications.dispatch.ACME-9.>"],\n',
      ],
    ],
    expects: /^silence: the host hears that a topic waits, and no change of it is open/,
    isAlone: true,
  },
  {
    name: "145 a page brings the host what it has open",
    edits: [
      [
        "session-delivery.ts",
        '            place.kind !== "gone" &&\n            key ===',
        '            place.kind !== "gone" &&\n            place.kind !== "open" &&\n            key ===',
      ],
    ],
    expects: /^3: what the host has open is given to it once more/,
  },
  {
    name: "146 a refused copy that a page shows again goes to the host",
    edits: [
      [
        "session-delivery.ts",
        "    if (turn.state.refusals.reasons.has(mail.message_id)) {\n      reapply",
        "    if (turn.state.refusals.reasons.has(mail.message_id) && !turn.state.up) {\n      reapply",
      ],
    ],
    expects: /^3: a refused copy is given again/,
  },
  {
    name: "147 a confirmed message is forgotten while a read from before is out",
    edits: [
      [
        "mailbox.ts",
        "  if (isFromStartOwed(state) || [...state.tries.values()].some((at) => now - at < TRY_MS))\n    return state;\n",
        "  if (isFromStartOwed(state) || now < TRY_MS) return state;\n",
      ],
    ],
    expects: /^3: a confirmed copy is given again from an older page/,
  },
];
