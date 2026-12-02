import { describe, expect, test } from "bun:test";

import { askAnswerText } from "../ask-answer";

/** A row of the Dispatch server's shared answer cases: an answer's labels and text, and its line. */
interface AskAnswerCase {
  readonly name: string;
  readonly selected: readonly string[] | null;
  readonly text: string | null;
  readonly line: string;
}

// The table the server's one renderer of an answer reads (`model.AskAnswer.Line`, through
// TestAnAnswerReadsAsOneLineByTheSharedCases), and with it an ask's answer part, an ask.answered
// event's summary and the Inbox's reply row of an answer. This client renders its own copy, held to
// the same line here.
const cases: AskAnswerCase[] = JSON.parse(
  await Bun.file(
    new URL(
      "../../../envoy/internal/dispatch/model/testdata/cases/ask-answer-lines.json",
      import.meta.url
    )
  ).text()
);

describe("the shared answer cases", () => {
  test("askAnswerText gives each shared answer case its line", () => {
    expect(cases.length).toBeGreaterThan(0);
    for (const answerCase of cases) {
      expect({
        name: answerCase.name,
        line: askAnswerText({ selected: answerCase.selected, text: answerCase.text }),
      }).toEqual({ name: answerCase.name, line: answerCase.line });
    }
  });
});
