import { describe, expect, test } from "bun:test";

import { draftMarkdown, revealRate, revealStep } from "./draft-reveal";

const FRAME =
  "May a new sub-agent start while the identity service is down? I propose no, unless some agent must start sub-agents during an outage.";

function revealed(target: string, everyMs: number, forMs: number): string[] {
  const rate = revealRate(target.length);
  const shown: string[] = [];
  let drawn = "";
  let credit = 0;
  for (let elapsed = everyMs; elapsed <= forMs; elapsed += everyMs) {
    credit += (rate * everyMs) / 1000;
    if (credit >= 1) {
      const next = revealStep(drawn, target, credit, true);
      credit -= next.length - drawn.length;
      drawn = next;
    }
    shown.push(drawn);
  }
  return shown;
}

describe("revealRate and revealStep", () => {
  test("a new frame's words come over about two frames' time, a few words a paint", () => {
    const shown = revealed(FRAME, 16, 900);
    const reachedAt = (shown.indexOf(FRAME) + 1) * 16;
    expect(reachedAt).toBeGreaterThan(320);
    expect(reachedAt).toBeLessThan(500);
    const steps = shown.map((drawn, i) => drawn.length - (shown[i - 1]?.length ?? 0));
    expect(Math.max(...steps)).toBeLessThan(FRAME.length / 8);
  });

  test("a long text that comes at once reveals no faster than the ceiling", () => {
    const long = `${FRAME} `.repeat(15).trim();
    const reachedAt = (revealed(long, 16, 5_000).indexOf(long) + 1) * 16;
    expect(reachedAt).toBeGreaterThan(1_200);
    expect(reachedAt).toBeLessThan(1_600);
  });

  test("it shows whole words, and a growing draft's last word waits for its space", () => {
    const growing = "May a new sub-ag";
    expect(revealStep("", growing, 100, false)).toBe("May a new ");
    expect(revealStep("May a new ", growing, 100, true)).toBe(growing);
    expect(revealStep("May a ne", FRAME, 1, true)).toBe("May a new");
  });

  test("text with no space for a long way shows in pieces, not all at once", () => {
    const unspaced = "受付は月曜から金曜の九時から五時までで、週末と祝日は休みです。".repeat(3);
    expect(revealStep("", unspaced, 1, false)).toBe(unspaced.slice(0, 25));
  });

  test("a draft that changed below what is shown is shown again from where the two part", () => {
    expect(revealStep("May a new idea", FRAME, 10_000, true)).toBe(FRAME);
    expect(revealStep("May a new idea", FRAME, 1, true)).toBe("May a new sub-agent");
  });
});

describe("draftMarkdown", () => {
  test.each([
    ["an open bold span is closed", "keep **the lease", "keep **the lease**"],
    ["an open italic span is closed", "keep *the lease", "keep *the lease*"],
    ["an open code span is closed", "run `bun test", "run `bun test`"],
    ["a closed span stays as written", "keep **the** lease", "keep **the** lease"],
    [
      "a link without its whole address shows its words",
      "see [the spec](https://exa",
      "see the spec",
    ],
    ["an unclosed link text shows its words", "see [the sp", "see the sp"],
    ["a mark with no words after it waits", "keep the **", "keep the"],
    ["a list mark alone waits for its words", "Two things:\n- ", "Two things:"],
    ["a heading mark alone waits for its words", "Intro\n## ", "Intro"],
    ["a snake_case word is no emphasis", "set dispatch_draft_period", "set dispatch_draft_period"],
    ["an open fence stays open", "```go\nfunc main() {", "```go\nfunc main() {"],
  ])("%s", (_name, prefix, drawn) => {
    expect(draftMarkdown(prefix)).toBe(drawn);
  });

  test("whole Markdown passes as it is", () => {
    const whole = "Two things:\n\n- **First**, keep `a`.\n- [Second](https://example.test/x).";
    expect(draftMarkdown(whole)).toBe(whole);
  });
});
