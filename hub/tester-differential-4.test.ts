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
// The control of deep review (4) at #13157's d15801bf and variants that take one part away at a time:
// B's subscribe of T, B's claim of R (whose role topics name T), both, and A's 503 (answered 200).
const ORDERS: readonly (readonly [string, Scenario])[] = [
  [
    "control for deep review (4): A's T answered 503; B subscribes T and claims R (names T); return to A",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "claim", role: "R" }, { kind: "claimed", answer: "grant" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "variant (4a): A's T answered 503; B claims R (names T) and does not subscribe T; return to A",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "claim", role: "R" }, { kind: "claimed", answer: "grant" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "variant (4b): A's T answered 503; B subscribes T and claims nothing; return to A",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "variant (4c): A's T answered 503; B does nothing; return to A",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "variant (4d): A's T answered 200; B subscribes T and claims R; return to A",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "200" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "claim", role: "R" }, { kind: "claimed", answer: "grant" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }] },
  ],
  [
    "variant (4e): A's T answered 503; B subscribes T and claims R; return to A, then a heartbeat",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "claim", role: "R" }, { kind: "claimed", answer: "grant" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }] },
  ],
  [
    "variant (4f): A's T answered 503; B does nothing; return to A, then a heartbeat",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }] },
  ],
  [
    "variant (4g): A's T answered 503; no switch; a heartbeat",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "heartbeat" }] },
  ],
  [
    "variant (4h): A's T answered 503; B subscribes T; return to A, then a heartbeat",
    { start: "plain", bRole: false, events: [{ kind: "hold" }, { kind: "subscribe", topic: "T" }, { kind: "hold" }, { kind: "answer", answer: "200" }, { kind: "answer", answer: "503" }, { kind: "switch", reason: "new" }, { kind: "subscribe", topic: "T" }, { kind: "switch", reason: "resume" }, { kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }] },
  ],
];

describe("tester's differential probes for deep review (4)", () => {
  test.each(ORDERS)("%s", (name, scenario) =>
    inRow(async () => {
      const { head, main } = await both(scenario);
      report(name, scenario, head, main);
      expect(true).toBe(true);
    })()
  );
});
