import { BEAT, CALL, type Event, SAVE } from "./list-order-events";

export const ONWARD: readonly Event[] = [
  ...CALL,
  ...BEAT,
  ...SAVE,
  "the host gives its whole list",
];

export const WHILE_ASKED: readonly Event[] = [
  ...BEAT,
  ...SAVE,
  "the host follows t",
  "the host ends t",
  "the host follows u",
  "the host ends u",
  "the host gives its whole list",
  "the host does not know its list",
  "the host puts off its whole list",
  "the rights change",
  "another program follows t",
  "the service takes t off",
];

export const WHILE_REMOVED: readonly Event[] = [
  ...CALL,
  ...CALL,
  ...BEAT,
  ...BEAT,
  ...SAVE,
  "the save fails",
  "the host follows t",
  "the host follows u",
  "t is open again, and another program follows it",
  "another program follows t",
  "another program ends t",
  "the service takes t off",
  "the connection breaks",
];

const MARKED: readonly Event[] = [
  "the program starts with the mark of an open recovery",
  ...CALL,
  ...SAVE,
  "a page is past the gaps",
  "the log comes back under another name",
  "a live copy names another log",
  "the list is asked",
  "the list is judged",
];

const WHILE_MARKED: readonly Event[] = [
  ...CALL,
  ...SAVE,
  "the save fails",
  "a page is past the gaps",
  "the log comes back under another name",
  "a live copy names another log",
  "another program ends t",
  "the program starts again",
];

const WHILE_STOPPED: readonly Event[] = [
  ...CALL,
  ...BEAT,
  ...SAVE,
  ...SAVE,
  "the program starts again",
  "the program starts again",
  "t is open again, and another program follows it",
  "the service takes t off",
  "the host follows t",
];

const WHILE_TRIED: readonly Event[] = [
  ...CALL,
  ...BEAT,
  ...SAVE,
  "the list is asked once more",
  "the newest try is judged",
  "the newest try is answered",
  "the host follows t",
  "t is open again",
  "the service takes t off",
  "the service takes u off",
  "u is open again",
  "the log comes back under another name",
];

export interface Theme {
  readonly start: readonly Event[];
  readonly often: readonly Event[];
  readonly whileRemoved?: readonly Event[];
}

export const THEMES: readonly Theme[] = [
  { start: [], often: ONWARD },
  { start: [], often: [...ONWARD, "the service takes t off", "the host follows t"] },
  {
    start: [
      "the service takes t off",
      ...BEAT,
      "t is open again, and another program follows it",
      ...CALL,
      "another program ends t",
      ...CALL,
    ],
    often: ONWARD,
    whileRemoved: [
      ...CALL,
      ...CALL,
      ...CALL,
      ...BEAT,
      "t is open again, and another program follows it",
      "t is open again, and another program follows it",
      "another program ends t",
      "another program ends t",
      "the service takes t off",
      "the host follows t",
      "the connection breaks",
    ],
  },
  {
    start: [...CALL, "the host follows t", "the list is asked"],
    often: [
      ...CALL,
      ...BEAT,
      "the host follows t",
      "the service takes t off",
      "t is open again, and another program follows it",
      "the list is asked once more",
      "an answer is lost",
      "the connection breaks",
    ],
  },
  {
    start: [
      "another program ends t",
      ...CALL,
      "another program follows t",
      ...CALL,
      "another program ends t",
      ...CALL,
    ],
    often: [
      ...CALL,
      ...BEAT,
      "another program ends t",
      "another program follows t",
      "another program follows u",
      "another program ends u",
      "the save goes out",
      "the save fails",
    ],
  },
  {
    start: [
      "the service takes t off",
      ...BEAT,
      ...SAVE,
      "t is open again, and another program follows it",
      "the program starts again",
    ],
    often: ONWARD,
    whileRemoved: WHILE_STOPPED,
  },
  {
    start: [
      ...CALL,
      "the host follows u",
      "the list is asked",
      "the list is judged",
      "the service takes t off",
      ...BEAT,
      ...SAVE,
      ...SAVE,
      "t is open again, and another program follows it",
      "the list is answered",
      ...SAVE,
      "the program starts again",
    ],
    often: ONWARD,
    whileRemoved: WHILE_STOPPED,
  },
  {
    start: [
      ...CALL,
      "the host follows u",
      "the list is asked",
      "the list is judged",
      "the service takes t off",
      ...BEAT,
      ...SAVE,
      ...SAVE,
      "t is open again",
      "the host follows t",
      "the list is asked once more",
    ],
    often: WHILE_TRIED,
    whileRemoved: WHILE_TRIED,
  },
  {
    start: [
      "the host follows u",
      ...CALL,
      ...CALL,
      "the service takes t off",
      ...BEAT,
      ...SAVE,
      ...SAVE,
      ...SAVE,
      "t is open again",
      "the host follows t",
      "the list is asked",
      "the list is judged",
      "the service takes u off",
      ...BEAT,
      "the list is answered",
    ],
    often: WHILE_TRIED,
    whileRemoved: WHILE_TRIED,
  },
  {
    start: [
      "both stores come back under another name",
      ...BEAT,
      ...CALL,
      ...SAVE,
      "the host does not know its list",
      ...SAVE,
      "the program starts again",
    ],
    often: ONWARD,
  },
  {
    start: [
      "the list is asked",
      "the list is judged",
      "both stores come back under another name",
      "the program starts again without its saved list",
      ...CALL,
      ...SAVE,
      "the host ends t",
      "the service takes t off",
      ...BEAT,
      "the host follows t",
      "the host gives its whole list",
      "t is open again, and another program follows it",
      "the list is asked",
      "both stores come back under another name",
      "the list is judged",
      "the list is answered",
    ],
    often: WHILE_TRIED,
    whileRemoved: WHILE_TRIED,
  },
  {
    start: [
      "the list is lost",
      "the program starts again without its saved list",
      ...CALL,
      ...SAVE,
      "the host does not know its list",
      ...SAVE,
      "the list is asked",
      "another program follows t",
      "the list is judged",
      "the list is answered",
    ],
    often: [...ONWARD, "another program follows t", "the host does not know its list"],
  },
  {
    start: [...MARKED, "the save goes out", "the list is answered"],
    often: WHILE_MARKED,
  },
  {
    start: [...MARKED, "the list is answered", "the save goes out"],
    often: WHILE_MARKED,
  },
  {
    start: [...CALL, "the list is lost", "t cannot be judged", ...CALL, ...SAVE],
    often: [...ONWARD, "the list is lost", "t cannot be judged", "u cannot be judged"],
  },
];
