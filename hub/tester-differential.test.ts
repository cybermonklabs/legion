import { describe, expect, test } from "bun:test";
import { inRow } from "../test/listener-stand-in";
import { compare, describeScenario, type Scenario, type Step, unexplained, useRoleDifferential } from "../test/role-differential";

const { both } = useRoleDifferential();

const report = (name: string, scenario: Scenario, head: readonly Step[], main: readonly Step[]) =>
  console.error(
    `tester-differential ${JSON.stringify({
      name,
      scenario: describeScenario(scenario),
      head: head.map(({ event, registered, unsubscribed, answered, noted, follows, frame, active, listener }) => ({ event, registered, unsubscribed, answered, noted, follows, frame, active, listener })),
      main: main.map(({ event, registered, unsubscribed, answered, noted, follows, frame, active, listener }) => ({ event, registered, unsubscribed, answered, noted, follows, frame, active, listener })),
      unexplained: unexplained(scenario, head, main),
      named: compare(scenario, head, main).named,
      refused: compare(scenario, head, main).refused,
    })}`
  );

// The reviewer's orders at #13157's 9fa77274, as far as the harness's events express them. Each names
// the reviewer's item; "approx" marks an order the events can only come near.
const ORDERS: readonly (readonly [string, Scenario])[] = [
  // `hold` holds the next registration (it starts a reconnect, whose registration is the one held).
  // A second `hold` while U's registration waits behind it holds U's own registration next, so after
  // `answer(200)` releases the first, the next answer is U's.
  [
    "first message (4a): U's own registration held, A left, 503 while away, return with the row read held, frame U now",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "U" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "switch", reason: "new" }, { kind: "answer", answer: "503" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "frame", topic: "U", stored: "now" }] },
  ],
  [
    "first message (4b): U's own registration answered 503 on A, A left, return with the row read held, frame U now",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "U" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "frame", topic: "U", stored: "now" }] },
  ],
  [
    "first message (5) clock order",
    { start: "clock", bRole: false, events: [{ kind: "removal", topic: "T" }, { kind: "switch", reason: "new" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "frame", topic: "T", stored: "between" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "first message (5) fenced-403 order",
    { start: "holds", bRole: false, events: [{ kind: "hold" }, { kind: "switch", reason: "fork" }, { kind: "switch", reason: "resume" }, { kind: "answer", answer: "403T" }, { kind: "frame", topic: "T", stored: "now" }] },
  ],
  [
    "second message (1) approx: A and B subscribe T, B claims R (names T), return to A with the row read held, reconnect, older T frame",
    { start: "plain", bRole: false, events: [{ kind: "subscribe", topic: "T" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "claim", role: "R" }, { kind: "claimed", answer: "grant" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "hold" }, { kind: "frame", topic: "T", stored: "before" }] },
  ],
  [
    "second message (2) approx, roles of A and B swapped: B's opening row read held, B subscribes T (role R's, not held), accepted, read released, B left and returned",
    { start: "plain", bRole: false, events: [{ kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "switch", reason: "resume" }] },
  ],
  [
    "second message (4): U's own registration answered 503, A left, return with the row read held, reconnect before release",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "U" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "hold" }] },
  ],
  [
    "second message (5) approx: B owns U, A's return read held, a return to B in A's wait, then the held reads fail",
    { start: "plain", bRole: false, events: [{ kind: "switch", reason: "new" }, { kind: "subscribe", topic: "U" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "unknown", holder: "known" }] },
  ],
  [
    "second message (6) approx: unheld 409-self opening, removal of T, B's read held, back to A, holder read fails",
    { start: "opened", bRole: false, events: [{ kind: "removal", topic: "T" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "new" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "unknown" }] },
  ],
  [
    "second message (7): A owns U, A left, return with the row read held, subscribe U again",
    { start: "own", bRole: false, events: [{ kind: "switch", reason: "new" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "subscribe", topic: "U" }] },
  ],
  [
    "control for (1): the same without B's claim of R",
    { start: "plain", bRole: false, events: [{ kind: "subscribe", topic: "T" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "hold" }, { kind: "frame", topic: "T", stored: "before" }] },
  ],
  [
    "control for (1): B's claim of R with the row read known on the return",
    { start: "plain", bRole: false, events: [{ kind: "subscribe", topic: "T" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "claim", role: "R" }, { kind: "claimed", answer: "grant" }, { kind: "switch", reason: "resume" }, { kind: "hold" }, { kind: "frame", topic: "T", stored: "before" }] },
  ],
  [
    "control for (2): the same with U, which no role names",
    { start: "plain", bRole: false, events: [{ kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "U" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "switch", reason: "resume" }] },
  ],
  [
    "control for (2): B subscribes T with its opening read known",
    { start: "plain", bRole: false, events: [{ kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "switch", reason: "resume" }, { kind: "switch", reason: "resume" }] },
  ],
  [
    "control for (6): the same with no removal",
    { start: "opened", bRole: false, events: [{ kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "new" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "unknown" }] },
  ],
  [
    "control for (6): removal of T with the holder read known",
    { start: "opened", bRole: false, events: [{ kind: "removal", topic: "T" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "new" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "control for (6): a granted hold of R in place of the unheld 409-self opening",
    { start: "holds", bRole: false, events: [{ kind: "removal", topic: "T" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "new" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "unknown" }] },
  ],
  [
    "rule (b) and a 503: U's own registration answered 503, A left, return with A's row read failing, then known",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "U" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "reads", interest: "unknown", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "heartbeat" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }] },
  ],
  [
    "control for rule (b) and a 503: the same with U's registration answered 200",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "U" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "200" }, { kind: "switch", reason: "new" }, { kind: "reads", interest: "unknown", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "heartbeat" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }] },
  ],
  [
    "new (5) R/K: A's unheld 409-self opening wants R; A subscribes T (R's), answered 503; A left; return with the row read failing, then known",
    { start: "opened", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "reads", interest: "unknown", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "heartbeat" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }] },
  ],
  [
    "new (5) R/K: the same with A holding R",
    { start: "holds", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "reads", interest: "unknown", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "heartbeat" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }] },
  ],
  [
    "control for new (5) R/K: the same with no role opening of A",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "reads", interest: "unknown", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "heartbeat" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }] },
  ],
  [
    "new (5) R/K held: A's unheld 409-self opening wants R; T answered 503; A left; return with the row read held, reconnect before release",
    { start: "opened", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "hold" }] },
  ],
  [
    "new (5) owed, approx: a silent move whose pass's registration is held, a subscribe of O right after, a switch away before that pass is answered, then back",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "switch", reason: "none" }, { kind: "subscribe", topic: "O" }, { kind: "switch", reason: "resume" }, { kind: "answer", answer: "200" }, { kind: "switch", reason: "resume" }] },
  ],
  [
    "control for new (5) owed: the same with no hold",
    { start: "plain", bRole: false, events: [{ kind: "switch", reason: "none" }, { kind: "subscribe", topic: "O" }, { kind: "switch", reason: "resume" }, { kind: "switch", reason: "resume" }] },
  ],
  [
    "deep review (1): A subscribes T; switch to B; B claims R (names T) without subscribing T; return to A with the row read held; reconnect; an older T frame",
    { start: "plain", bRole: false, events: [{ kind: "subscribe", topic: "T" }, { kind: "switch", reason: "new" }, { kind: "claim", role: "R" }, { kind: "claimed", answer: "grant" }, { kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "resume" }, { kind: "hold" }, { kind: "frame", topic: "T", stored: "before" }] },
  ],
  [
    "deep review (2): B's first interest read held; B subscribes U, then unsubscribes U; the read released with B's row empty",
    { start: "plain", bRole: false, events: [{ kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "U" }, { kind: "unsubscribe" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "control for deep review (2): the same with no unsubscribe",
    { start: "plain", bRole: false, events: [{ kind: "reads", interest: "held", holder: "known" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "U" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "deep review (3): in B a subscribe of U held and a second queued; a silent move to A; released; a silent move back to B; unsubscribe U; switch to A",
    { start: "plain", bRole: false, events: [{ kind: "switch", reason: "new" }, { kind: "hold" }, { kind: "subscribe", topic: "U" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "subscribe", topic: "U" }, { kind: "switch", reason: "none" }, { kind: "answer", answer: "200" }, { kind: "switch", reason: "none" }, { kind: "unsubscribe" }, { kind: "switch", reason: "resume" }] },
  ],
  [
    "control for deep review (3): the same with no silent moves",
    { start: "plain", bRole: false, events: [{ kind: "switch", reason: "new" }, { kind: "hold" }, { kind: "subscribe", topic: "U" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "subscribe", topic: "U" }, { kind: "answer", answer: "200" }, { kind: "unsubscribe" }, { kind: "switch", reason: "resume" }] },
  ],
  [
    "deep review (4): A subscribes T, answered 503; switch to B; B subscribes T (accepted) and claims R; B gets subscription.removed for T; return to A",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "claim", role: "R" }, { kind: "claimed", answer: "grant" }, { kind: "removal", topic: "T" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "control for deep review (4): the same with no removal",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "claim", role: "R" }, { kind: "claimed", answer: "grant" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
];

describe("tester's differential probes", () => {
  test.each(ORDERS)("%s", (name, scenario) =>
    inRow(async () => {
      const { head, main } = await both(scenario);
      report(name, scenario, head, main);
      expect(true).toBe(true);
    })()
  );
});
