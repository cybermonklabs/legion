import { describe, expect, test } from "bun:test";
import { AHEAD_CONTROLS } from "../../test/native/mailbox-order-ahead";
import { CONTROLS } from "../../test/native/mailbox-order-broken";
import { END_CONTROLS } from "../../test/native/mailbox-order-ends";
import type { Event } from "../../test/native/mailbox-order-events";
import { HIDDEN_PLACE_CONTROLS } from "../../test/native/mailbox-order-hidden";
import { JOINED_CONTROLS, JOINED_RUNS } from "../../test/native/mailbox-order-joined";
import { KNOWN_ORDERS } from "../../test/native/mailbox-order-known";
import { LATE_CONTROLS } from "../../test/native/mailbox-order-late";
import { LEFT_CONTROLS } from "../../test/native/mailbox-order-left";
import { LOWER, LOWER_CONTROLS, LowerNamer } from "../../test/native/mailbox-order-lower";
import { DECIDED_ORDERS, RUNS } from "../../test/native/mailbox-order-runs";
import {
  faultsOf,
  played,
  searchMailbox,
  statementOf,
} from "../../test/native/mailbox-order-search";
import { STATEMENTS, type Statement } from "../../test/native/mailbox-order-statements";
import { WAIT_CONTROLS } from "../../test/native/mailbox-order-waits";

const FOUND_BEFORE: readonly { readonly name: string; readonly order: readonly Event[] }[] = [
  {
    name: "rule 1: a message that stays open over two moves is not given again",
    order: [
      "a message is stored",
      "the read is asked",
      "the read is judged",
      "the read is answered",
      "the mailboxes are restored",
      "a lost message is copied again",
      "a heartbeat is answered",
      "the mailboxes are restored",
      "a heartbeat is answered",
      "a lost message is copied again",
      "the first message is copied again",
      "the first message is copied again",
      "a copy is hidden",
      "the read is asked",
      "the read is judged",
      "a lost list is stored again",
      "the read is answered",
      "a hidden copy comes to light",
      "the host handles the first",
    ],
  },
  {
    name: "rule 1: a message that is handled after its mailbox was left is not given again on the way back",
    order: [
      "a message is stored",
      "the mailboxes are restored",
      "a message is stored",
      "a heartbeat is answered",
      "the read is asked",
      "the read is judged",
      "the read is answered",
      "a copy of the mailbox before comes late",
      "a live copy is lost",
      "a live copy is lost",
      "a live copy arrives",
      "the host handles the last",
      "the read is asked",
      "the read is judged",
      "the read is answered",
    ],
  },
  {
    name: "rule 4: the place falls back to the end of what was finished before a copy that comes to light",
    order: [
      "a message is stored",
      "the read is asked",
      "the read is judged",
      "the read is answered",
      "the host handles the first",
      "the receipt is asked",
      "the receipt reaches the service",
      "the receipt is answered",
      "a message is stored",
      "a live copy is lost",
      "a live copy arrives",
      "the host handles the first",
      "a message is stored",
      "a copy is hidden",
      "a copy is hidden",
      "a copy is hidden",
      "a heartbeat is answered",
      "the read is asked",
      "the read is judged",
      "the read is asked once more",
      "a hidden copy comes to light",
      "a hidden copy comes to light",
      "a hidden copy comes to light",
      "the read is judged",
      "the read is answered",
      "the read is answered",
      "the receipt is asked",
    ],
  },
];

describe("random orders", () => {
  test.each([
    { seed: 1, count: 250, steps: 12 },
    { seed: 100_000, count: 120, steps: 24 },
    { seed: 200_000, count: 40, steps: 60 },
  ])("rules 1 to 5, 9 and 11: every statement holds in $count orders of $steps events", (draw) => {
    expect([...searchMailbox(draw)]).toEqual([]);
  });
});

describe("known faults", () => {
  test.each([...KNOWN_ORDERS])("$name", ({ order }) => {
    expect(played(order)).toEqual([]);
  });
});

describe("decided rules", () => {
  test.each([...DECIDED_ORDERS])("$name", ({ order }) => {
    expect(played(order)).toEqual([]);
  });
});

describe("runs of the rules", () => {
  test.each([...FOUND_BEFORE, ...RUNS, ...JOINED_RUNS])("$name", ({ order }) => {
    expect(played(order)).toEqual([]);
  });
});

test("rule 4: a library that names the lower place before that page keeps to the rules too", () => {
  expect(played(LOWER)).toEqual([]);
  expect(played([...LOWER, "the receipt is asked"])).toBeUndefined();
  const trial = { library: () => new LowerNamer() };
  expect(played([...LOWER, "the receipt is asked"], trial)).toEqual([]);
});

test("rule 4: the place of a confirmed copy stays one after its message has come again", () => {
  const order: readonly Event[] = [
    "a message is stored",
    "a message is stored",
    "the read is asked",
    "the read is judged",
    "the read is answered",
    "the host puts off the last",
    "the host is slow from now on",
    "the rights change",
    "the host handles the last",
    "another program confirms all",
    "the records are restored",
    "another program confirms all",
    "a message that is too large is stored",
    "the last message is copied again",
    "the first message is copied again",
  ];
  expect(played(order)).toEqual([]);
});

describe("judge controls", () => {
  test.each(Object.entries(CONTROLS))("%s: its broken client is found", (name, control) => {
    const { order, ...trial } = control;
    const codes = faultsOf(order, trial).map(statementOf);
    expect(codes).toContain(statementOf(STATEMENTS[name as Statement]));
  });
});

describe("control orders", () => {
  test.each(Object.entries(CONTROLS))("%s: the library itself keeps to it", (_name, { order }) => {
    expect(faultsOf(order)).toEqual([]);
  });
});

const NAMED_CONTROLS = [
  ...HIDDEN_PLACE_CONTROLS,
  ...LATE_CONTROLS,
  ...LEFT_CONTROLS,
  ...AHEAD_CONTROLS,
  ...END_CONTROLS,
  ...LOWER_CONTROLS,
  ...WAIT_CONTROLS,
  ...JOINED_CONTROLS,
];

describe("rules 4 and 9: broken clients that hold or pass a place wrongly, or end a gap", () => {
  test.each(NAMED_CONTROLS)("$name: its broken client is found", (control) => {
    const { name: _name, statement, order, ...trial } = control;
    expect(played(order, trial)?.map(statementOf)).toContain(statementOf(STATEMENTS[statement]));
  });

  test.each(NAMED_CONTROLS)("$name: the library itself keeps to it", ({ order }) => {
    expect(faultsOf(order)).toEqual([]);
  });
});
