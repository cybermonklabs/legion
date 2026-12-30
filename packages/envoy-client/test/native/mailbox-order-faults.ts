import type { Event } from "./mailbox-order-events";
import type { Statement } from "./mailbox-order-statements";

export interface KnownFault {
  readonly name: string;
  readonly statements: readonly Statement[];
  readonly marks: readonly (readonly Event[])[];
  readonly without: readonly Event[];
}

const COPIED: readonly Event[] = [
  "the last message is copied again",
  "the first message is copied again",
  "a lost message is copied again",
];
const MOVED: readonly Event[] = [
  "the mailboxes are restored",
  "the mailbox before comes back",
  "a copy of the mailbox before comes late",
];
const AGAIN: Event = "the read is asked once more";
const RESTORED: Event = "the records are restored";

export const KNOWN_FAULTS: readonly KnownFault[] = [
  {
    name: "1: the highest number is lost with the mailbox",
    statements: ["twice"],
    marks: [MOVED, COPIED],
    without: [],
  },
  {
    name: "2: only a dropped page shows the higher number",
    statements: ["twice"],
    marks: [COPIED, [AGAIN, "a lost list is stored again", "the list is lost"]],
    without: [...MOVED, RESTORED],
  },
  {
    name: "3: the older try is answered after the newer one",
    statements: ["read", "number", "wait", "early"],
    marks: [[AGAIN], ["the newer read is answered"]],
    without: [],
  },
  {
    name: "4: a copy comes to light below the own place",
    statements: ["told", "passed", "fresh", "again"],
    marks: [["a hidden copy comes to light"]],
    without: [RESTORED],
  },
  {
    name: "5: an old receipt's answer counts after the page that shows the lower place",
    statements: ["again", "fresh", "told"],
    marks: [[RESTORED]],
    without: [AGAIN],
  },
  {
    name: "6: only a dropped page shows the lower place",
    statements: ["again", "fresh", "told", "twice"],
    marks: [[RESTORED], [AGAIN]],
    without: [],
  },
  {
    name: "7: the old receipt is answered while a read from the start is owed",
    statements: ["twice"],
    marks: [[RESTORED]],
    without: [AGAIN],
  },
  {
    name: "8: the read after a recovery waits for the row",
    statements: ["owed"],
    marks: [],
    without: [],
  },
  {
    name: "9: a page names a gap while its receipt is out",
    statements: ["gapAgain"],
    marks: [],
    without: [],
  },
];
