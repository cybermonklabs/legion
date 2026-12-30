import { BEAT, CALL } from "./list-order-events";
import type { KnownOrder } from "./list-order-known";

/** The shortest order for each repair of a sign-in, a base, a threshold or a call that is too long. */
export const REPAIRED_CALLS: readonly KnownOrder[] = [
  {
    name: "a lower stored under the same log",
    order: ["the list is asked", "the list is judged", "the log goes far back"],
  },
  {
    name: "a live copy of another log while the host is asked",
    order: [
      "the program starts with the mark of an open recovery",
      ...CALL,
      "the host ends u",
      "both stores come back under another name",
      ...CALL,
      "the log comes back under another name",
      "the rights change",
      "another program ends t",
      "the list is asked",
      "a live copy names the log before",
    ],
  },
  {
    name: "a heartbeat with another log, and then the log before",
    order: [
      ...CALL,
      "the log comes back under another name",
      ...BEAT,
      "the log comes back under its old name",
    ],
  },
  {
    name: "two ends that are too long together",
    order: [
      "the host ends u",
      "the list is asked",
      "the host ends t",
      "the list is judged",
      "a call has room for one end",
      "the list is answered",
      "the list is asked",
      "the list is judged",
    ],
  },
  {
    name: "a changed of another log",
    order: ["the list is asked", "the list is judged", "the log comes back under another name"],
  },
  {
    name: "a start whose log has another name",
    order: ["the log comes back under another name", ...BEAT],
  },
  {
    name: "a first list under a log that a heartbeat has named",
    order: [
      "a heartbeat goes out",
      "the log comes back under another name",
      "the list is asked",
      "the heartbeat is answered",
    ],
  },
  {
    name: "a lost list while a heartbeat names another log",
    order: ["both stores come back under another name", "the list is asked", ...BEAT],
  },
  {
    name: "a marked start while a heartbeat names another log",
    order: [
      "the program starts with the mark of an open recovery",
      "the log comes back under another name",
      "a heartbeat goes out",
      "the list is asked",
      "the newest heartbeat is answered",
    ],
  },
  {
    name: "a marked start whose log and records are new",
    order: [
      "the program starts with the mark of an open recovery",
      "both stores come back under another name",
      "the list is asked",
      ...BEAT,
    ],
  },
  {
    name: "a heartbeat without a number before the first answer",
    order: ["the list is asked", "the list is judged", "a move adds t", ...BEAT],
  },
  {
    name: "a heartbeat with another log before the first answer",
    order: [
      "the list is asked",
      "the list is judged",
      "the log comes back under another name",
      ...BEAT,
    ],
  },
];
