import type { Control } from "./controls";
import { SECOND_ANSWER } from "./list-controls";

export const REVIEW_CONTROLS: readonly Control[] = [
  {
    name: "61 a start with the mark and no base takes the list in and tells of no restored topic",
    edits: [
      [
        "list-answer.ts",
        "isOther && start && !whole && state.listWasAsked;",
        "isOther && start && !whole && state.listWasAsked && base !== null;",
      ],
    ],
    expects: /^follows: a restored topic's notice is not saved before the sign-in/,
  },
  {
    name: "25 a sign-in does not wait for the save of a restored topic",
    edits: [
      ["list-answer.ts", '    holds: isAddedBack ? "list" : "host",\n', '    holds: "host",\n'],
    ],
    expects: /^follows: a restored topic's notice is not saved before the sign-in/,
  },
  {
    name: "62 a notice holds back the sign-in until each later list is saved too",
    edits: [
      [
        "follows.ts",
        '  state.hostQuestion !== undefined ||\n  state.news.some(({ holds }) => holds === "list") ||\n  [',
        '  state.hostQuestion !== undefined ||\n  state.news.some(({ holds, news }) => holds === "list" || news.list !== undefined) ||\n  [',
      ],
      [
        "follows.ts",
        '    state.hostQuestion !== undefined ||\n    state.news.some(({ holds }) => holds === "list") ||\n',
        '    state.hostQuestion !== undefined ||\n    state.news.some(({ holds, news }) => holds === "list" || news.list !== undefined) ||\n',
      ],
    ],
    expects: /^follows: an owed sign-in waits for an unrelated save/,
  },
  {
    name: "63 the second answer to a list counts too",
    edits: SECOND_ANSWER,
    expects: /^removals: the saved list is not that of an answer/,
  },
  {
    name: "153 a topic keeps its mark after the host has heard that it is back",
    edits: [
      ["session-news.ts", "    ? left.map(({ id, kind }) => ({ id, kind }))\n", "    ? left\n"],
    ],
    expects: /^follows: a restored topic is told again/,
  },
  {
    name: "64 a lower list takes the threshold by which live copies go on",
    edits: [
      [
        "list-answer.ts",
        "firstList === undefined ? {} : { firstList }",
        "firstList === undefined || !isStored ? {} : { firstList }",
      ],
    ],
    expects: /^1: a message that the session may see never comes to its end/,
  },
  {
    name: "65 a receipt's answer ends each copy up to its place, handled or not",
    edits: [
      [
        "mailbox.ts",
        "const settled = own.seq > answered.seq ? answered : own;",
        "const settled = answered;",
      ],
    ],
    expects: /^4: the library's own check stops a receipt/,
  },
  {
    name: "66 a new connection forgets the copies that it drops",
    edits: [["mailbox.ts", "    reach: higher(state.reach, lastCopy(state)),\n", ""]],
    expects: /^calls: a new reading omits the highest dropped copy from reach/,
  },
  {
    name: "67 a copy that is not taken raises no number of a handled message",
    edits: [
      [
        "mailbox.ts",
        'const observed = "message_id" in copy ? drop(state, store, [copy]) : state;',
        'const observed =\n    "message_id" in copy && !isComplete(state, copy.message_id)\n      ? drop(state, store, [copy])\n      : state;',
      ],
    ],
    expects: /^3: a handled copy above the place is given again/,
  },
  {
    name: "68 the first page of another mailbox than the one heard since is taken",
    edits: [
      [
        "mailbox.ts",
        "    (after.mailbox_id !== undefined && after.mailbox_id !== page.mailbox_id) ||\n    (isOther && after.isFirst === true);\n",
        "    (after.mailbox_id !== undefined && after.mailbox_id !== page.mailbox_id);\n",
      ],
    ],
    expects: /^calls: disagreeing first-page and live mailboxes have no fresh unnumbered read/,
  },
  {
    name: "69 own direct addresses bypass delivery capabilities",
    edits: [
      [
        "read-session-copy.ts",
        '((address === session || taskSubagentOwner(address) === session) &&\n      (subject === legacyAgentSubject(address) ||\n        subject === agentSubject(project === "" ? NO_PROJECT : project, address)))',
        "(subject === legacyAgentSubject(session) || subject === agentSubject(project, session))",
      ],
    ],
    expects: /^boundary: own direct mail bypasses/,
  },
  {
    name: "70 the random part is added after the one-day bound",
    edits: [
      [
        "wait.ts",
        "Math.min(longer(Math.max(ms, NAMED_MIN_MS), random), NAMED_MAX_MS)",
        "longer(Math.min(Math.max(ms, NAMED_MIN_MS), NAMED_MAX_MS), random)",
      ],
    ],
    expects: /^boundary: a service-named wait exceeds/,
  },
];
