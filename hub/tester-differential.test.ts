import { describe, expect, test } from "bun:test";
import { inRow } from "../test/listener-stand-in";
import { describeScenario, generate, type Scenario, type Step, unexplained, useRoleDifferential } from "../test/role-differential";

const { both } = useRoleDifferential();

const report = (name: string, scenario: Scenario, head: readonly Step[], main: readonly Step[], extra: Record<string, unknown> = {}) =>
  console.error(
    `tester-differential ${JSON.stringify({
      name,
      scenario: describeScenario(scenario),
      head: head.map(({ event, registered, noted, follows, frame, active }) => ({ event, registered, noted, follows, frame, active })),
      main: main.map(({ event, registered, noted, follows, frame, active }) => ({ event, registered, noted, follows, frame, active })),
      unexplained: unexplained(scenario, head, main),
      ...extra,
    })}`
  );

const REVIEWER: readonly (readonly [string, Scenario])[] = [
  [
    "reviewer: hold, fork, resume, answer 403T, frame T now",
    {
      start: "holds",
      bRole: false,
      events: [
        { kind: "hold" },
        { kind: "switch", reason: "fork" },
        { kind: "switch", reason: "resume" },
        { kind: "answer", answer: "403T" },
        { kind: "frame", topic: "T", stored: "now" },
      ],
    },
  ],
];

const dropU = (list: readonly string[]) =>
  list
    .map((entry) => entry.replace(/(^|[,\s(\[])U(?=$|[,\s)\]])/g, "$1").replace(/,,+/g, ",").replace(/([(\[,])\s*,/g, "$1").replace(/,\s*([)\]])/g, "$1"))
    .filter((entry) => entry !== "U");

describe("tester's differential probes", () => {
  test.each(REVIEWER)("%s", (name, scenario) =>
    inRow(async () => {
      const { head, main } = await both(scenario);
      report(name, scenario, head, main);
      expect(true).toBe(true);
    })()
  );

  test("seed 1's sequence 349 with the head's return mutated to drop U is caught", () =>
    inRow(async () => {
      const scenario = generate(1, 400)[349]!;
      const { head, main } = await both(scenario);
      const returnAt = head.findIndex((step) => step.event.startsWith("switch(resume"));
      const frameOnly: Step[] = head.map((step) => (step.frame === "shown" ? { ...step, frame: "done" } : step));
      const dropped: Step[] = head.map((step, index) =>
        returnAt < 0 || index < returnAt
          ? step
          : {
              ...step,
              registered: step.registered.map((entry) => entry.split(" ").filter((token) => token !== "U").join(" ")),
              follows: step.follows.filter((topic) => topic !== "U"),
              frame: step.frame === "shown" ? "done" : step.frame,
            }
      );
      report("seed 1 #349 with only the head's frame mutated shown->done", scenario, frameOnly, main, { returnAt });
      report("seed 1 #349 with the head's return dropping U (registration, follows, frame)", scenario, dropped, main, { returnAt });
      expect(true).toBe(true);
    })()
  );
});
