import { expect, test } from "bun:test";
import { Actor, type Step, type TimeEvent } from "../native/actor";

class Counter extends Actor<number, "start" | "inside", string> {
  readonly seen: string[] = [];

  constructor() {
    super(
      {
        now: () => 10,
        setTimer: () => {
          throw new Error("no timer is due");
        },
      },
      0
    );
  }

  get count(): number {
    return this.known;
  }

  protected step(state: number, event: "start" | "inside" | TimeEvent): Step<number, string> {
    const name = typeof event === "string" ? event : event.kind;
    this.seen.push(`heard ${name} ${state}`);
    return event === "start"
      ? { state: state + 1, acts: ["first", "second"], at: 10 }
      : event === "inside"
        ? { state: state + 10, acts: ["inside"], at: 10 }
        : { state: state + 100, acts: ["time"] };
  }

  protected openCalls(): ReadonlySet<number> {
    return new Set();
  }

  protected carryOut(act: string): void {
    this.seen.push(`act ${act} ${this.known} ${this.isResting}`);
    if (act === "first") this.on("inside");
  }

  protected moved(): void {
    this.seen.push("rested");
  }
}

test("an actor with its own state hears a callback before its next timed step", () => {
  const actor = new Counter();
  actor.hear("start");
  expect(actor.isResting).toBe(false);
  expect(actor.seen).toEqual(["heard start 0"]);
  actor.act();
  expect(actor.seen).toEqual([
    "heard start 0",
    "act first 1 false",
    "heard inside 1",
    "act second 11 false",
    "act inside 11 false",
    "heard time 11",
    "act time 111 false",
    "rested",
  ]);
  expect(actor.count).toBe(111);
  expect(actor.isResting).toBe(true);
  actor.end();
  actor.on("inside");
  expect(actor.count).toBe(111);
});
