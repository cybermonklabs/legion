import { describe, expect, test } from "bun:test";

import { askAnswerText } from "../ask-answer";

interface AskAnswerCase {
  readonly name: string;
  readonly selected: readonly string[] | null;
  readonly text: string | null;
  readonly line: string;
}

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
