import { describe, expect, test } from "bun:test";

import { callQuestions, readNativeQuestion } from "./native-question";

// What Oh My Pi's terminal draws for an `ask` form is what the live view must show: its parser
// (packages/tui/src/html-form/parse.ts at the `.omp-pin` tag) skips only some elements by tag
// (`button`, `script`, `style`, `template`, …) and reads no `style`, `hidden` or `aria-hidden`
// attribute, so a form or block that carries one is still drawn in the terminal, words and all.
const args = (html: string) => JSON.stringify({ html }, null, 2);
const fields = `<fieldset><legend>Which lemma order should we use?</legend>
<label><input type="radio" name="order" value="a">Size first</label>
<label><input type="radio" name="order" value="b">Depth first</label>
</fieldset>`;
const drawn = [
  "Two lemma orders remain.",
  "Which lemma order should we use?",
  "Size first",
  "Depth first",
];

describe("readNativeQuestion shows the words the terminal draws", () => {
  test("a plain form", () => {
    expect(
      readNativeQuestion(args(`<form><p>Two lemma orders remain.</p>${fields}</form>`))?.split("\n")
    ).toEqual(drawn);
  });

  test("a form that carries a style attribute", () => {
    expect(
      readNativeQuestion(
        args(`<form style="max-width: 40em"><p>Two lemma orders remain.</p>${fields}</form>`)
      )?.split("\n")
    ).toEqual(drawn);
  });

  test("a context block that carries a style attribute", () => {
    expect(
      readNativeQuestion(
        args(`<form><p style="color: gray">Two lemma orders remain.</p>${fields}</form>`)
      )?.split("\n")
    ).toEqual(drawn);
  });
});

// A call's form comes from its `question` view, every question of it in order; only an older Oh My
// Pi plugin's `ask` (`byName`, which `toThreadMessages` sets) is read from its arguments, and no
// other call's arguments are read at all.
describe("callQuestions", () => {
  const form = args(`<form><p>Two lemma orders remain.</p>${fields}</form>`);

  test("a question call's view is its form: its first question, the later ones and the count left out", () => {
    const question = { choices: ["Size first", "Depth first"], question: "Which order?" };
    const later = { choices: ["Yes", "No"], omitted: 3, question: "Keep the old proofs?" };
    expect(
      callQuestions({
        argsText: form,
        byName: false,
        view: { kind: "question", more: [later], omitted: 2, question },
      })
    ).toEqual({ omitted: 2, questions: [question, later] });
  });

  test("an older plugin's ask call is read from its form, choices among its words", () => {
    expect(callQuestions({ argsText: form, byName: true, view: undefined })).toEqual({
      questions: [{ choices: [], question: drawn.join("\n") }],
    });
  });

  test("a call with no question view that is no older ask has none", () => {
    expect(callQuestions({ argsText: form, byName: false, view: undefined })).toBe(undefined);
  });
});
