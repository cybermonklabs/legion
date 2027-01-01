import { describe, expect, test } from "bun:test";
import type { WriteAdvice } from "@legion/contracts";
import { renderAdvice } from "../dispatch-commands/advice";

function advice(overrides: Partial<WriteAdvice> = {}): WriteAdvice {
  return {
    decision_blocks: 1,
    decision_blocks_added: 0,
    issue_status: "in_progress",
    session_writes_since_human: 0,
    your_open_asks: [],
    ...overrides,
  };
}

const astral = String.fromCodePoint(0x1f600);

describe("open ask question does not split a surrogate pair at the 80-unit limit", () => {
  test("a question whose supplementary character crosses the limit is truncated before it", () => {
    const prefix = "A".repeat(79);
    const question = `${prefix}${astral} and more`;
    const lines = renderAdvice(
      "dispatch_message",
      "DSP-1",
      advice({ your_open_asks: [{ id: "ask-1", question }] }),
      {}
    );
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain(`"${prefix}"`);
    expect(lines[0]).not.toMatch(/[\uD800-\uDFFF]/u);
    expect(lines[0]).toStartWith("You still have an open ask on DSP-1:");
    expect(lines[0]).toEndWith("(ask-1). Still needed? See the `using-dispatch` skill.");
  });

  test("a question that fits exactly within 80 units is shown whole", () => {
    const question = "B".repeat(80);
    const lines = renderAdvice(
      "dispatch_message",
      "DSP-1",
      advice({ your_open_asks: [{ id: "ask-2", question }] }),
      {}
    );
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain(`"${question}"`);
  });

  test("a short question is shown whole", () => {
    const question = "Choose the format?";
    const lines = renderAdvice(
      "dispatch_message",
      "DSP-1",
      advice({ your_open_asks: [{ id: "ask-3", question }] }),
      {}
    );
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain(`"${question}"`);
    expect(lines[0]).toContain("(ask-3)");
  });
});

describe("answered ask reverting question does not split a surrogate pair at the 80-unit limit", () => {
  test("a question whose supplementary character crosses the limit is truncated before it", () => {
    const prefix = "C".repeat(79);
    const question = `${prefix}${astral} trailing`;
    const lines = renderAdvice(
      "dispatch_doc_edit",
      "DSP-2",
      advice({ answered_asks_reverting: [{ id: "ask-4", question }] }),
      {}
    );
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain(`"${prefix}"`);
    expect(lines[0]).not.toMatch(/[\uD800-\uDFFF]/u);
    expect(lines[0]).toStartWith("This edit changed what the answered ask ask-4 asks:");
    expect(lines[0]).toEndWith("A different question needs a new ask.");
  });

  test("a question that fits exactly within 80 units is shown whole", () => {
    const question = "D".repeat(80);
    const lines = renderAdvice(
      "dispatch_doc_edit",
      "DSP-2",
      advice({ answered_asks_reverting: [{ id: "ask-5", question }] }),
      {}
    );
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain(`"${question}"`);
  });

  test("a short question is shown whole", () => {
    const question = "Which train carries the parcels?";
    const lines = renderAdvice(
      "dispatch_doc_edit",
      "DSP-2",
      advice({ answered_asks_reverting: [{ id: "ask-6", question }] }),
      {}
    );
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain(`"${question}"`);
    expect(lines[0]).toContain("ask-6");
  });
});
