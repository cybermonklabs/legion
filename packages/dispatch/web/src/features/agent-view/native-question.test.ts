import { describe, expect, test } from "bun:test";

import { readNativeQuestion } from "./native-question";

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
