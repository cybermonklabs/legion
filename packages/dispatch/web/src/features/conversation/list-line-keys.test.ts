import { expect, test } from "bun:test";

import { listLineNewline } from "./list-line-keys";

function marked(text: string): {
  readonly text: string;
  readonly start: number;
  readonly end: number;
} {
  const caret = text.indexOf("|");
  if (caret >= 0) return { end: caret, start: caret, text: text.replace("|", "") };
  const start = text.indexOf("{");
  const end = text.indexOf("}") - 1;
  return { end, start, text: text.replace("{", "").replace("}", "") };
}

function mark(text: string, start: number, end: number): string {
  if (start === end) return `${text.slice(0, start)}|${text.slice(start)}`;
  return `${text.slice(0, start)}{${text.slice(start, end)}}${text.slice(end)}`;
}

const ABOVE = ["", "```\n", "Words\n", "    code\n\n", "7. x\n8. y\n"] as const;

const BELOW = ["", "\n2. x\n3. y"] as const;

const AROUND = ABOVE.flatMap((above) => BELOW.map((below) => [above, below] as const));

function newline(before: string): string | undefined {
  const { text, start, end } = marked(before);
  const edit = listLineNewline(text, start, end);
  if (edit === undefined) return undefined;
  const after = text.slice(0, edit.start) + edit.text + text.slice(edit.end);
  return mark(after, edit.caret, edit.caret);
}

const CONTINUES: readonly (readonly [string, string])[] = [
  ["- One|", "- One\n- |"],
  ["* One|", "* One\n* |"],
  ["+ One|", "+ One\n+ |"],
  ["1. One|", "1. One\n2. |"],
  ["2. b|", "2. b\n3. |"],
  ["9) One|", "9) One\n10) |"],
  ["99. One|", "99. One\n100. |"],
  ["007. One|", "007. One\n008. |"],
  ["12345678. One|", "12345678. One\n12345679. |"],
  ["123456789. One|", "123456789. One\n123456790. |"],
  ["123456789) One|", "123456789) One\n123456790) |"],
  ["- [x] One|", "- [x] One\n- [ ] |"],
  ["- [X] One|", "- [X] One\n- [ ] |"],
  ["- [ ] One|", "- [ ] One\n- [ ] |"],
  ["1. [x] One|", "1. [x] One\n2. [ ] |"],
  ["  - One|", "  - One\n  - |"],
  ["> - One|", "> - One\n> - |"],
  ["> > 1. One|", "> > 1. One\n> > 2. |"],
  ["> > - a|", "> > - a\n> > - |"],
  [">- One|", ">- One\n>- |"],
  [">\t- One|", ">\t- One\n>\t- |"],
  ["   > - One|", "   > - One\n   > - |"],
  ["09. One|", "09. One\n10. |"],
  ["\t- One|", "\t- One\n\t- |"],
  [" \t1) One|", " \t1) One\n \t2) |"],
  ["-\tOne|", "-\tOne\n-\t|"],
  ["- [x]\tOne|", "- [x]\tOne\n- [ ]\t|"],
  ["```\n- b|", "```\n- b\n- |"],
  ["-   One|", "-   One\n-   |"],
  ["- Al|pha", "- Al\n- |pha"],
  ["- |Alpha", "- \n- |Alpha"],
  ["- [x] |Alpha", "- [x] \n- [ ] |Alpha"],
  ["- Alpha |beta", "- Alpha \n- |beta"],
  ["x\n- One|\ny", "x\n- One\n- |\ny"],
  ["- - One|", "- - One\n  - |"],
  ["1. - One|", "1. - One\n   - |"],
  ["- 1. One|", "- 1. One\n  2. |"],
  ["- * * *|", "- * * *\n- |"],
  ["> 10. - [x] One|", "> 10. - [x] One\n>     - [ ] |"],
];

for (const [before, after] of CONTINUES) {
  test(`the newline key continues ${JSON.stringify(before)} under any text around it`, () => {
    for (const [above, below] of AROUND) {
      expect(newline(above + before + below)).toBe(above + after + below);
    }
  });
}

const ENDS: readonly (readonly [string, string])[] = [
  ["- |", "\n|"],
  ["-|", "\n|"],
  ["  - |", "\n|"],
  ["1. |", "\n|"],
  ["10) |", "\n|"],
  ["- [ ] |", "\n|"],
  ["- [x]|", "\n|"],
  ["- - |", "\n|"],
  ["-   |", "\n|"],
  ["\t- |", "\n|"],
  ["> - |", "> \n> |"],
  [">- |", ">\n>|"],
  ["> > 1. |", "> > \n> > |"],
  ["- One\n- |\nTwo", "- One\n\n|\nTwo"],
];

for (const [before, after] of ENDS) {
  test(`the newline key ends the list on ${JSON.stringify(before)} under any text around it`, () => {
    for (const [above, below] of AROUND) {
      expect(newline(above + before + below)).toBe(above + after + below);
    }
  });
}

const LEFT_TO_THE_BROWSER: readonly string[] = [
  "One|",
  "|",
  "|- One",
  "-| One",
  "  |- One",
  "> |- One",
  "- [|x] One",
  "- [x]| One",
  "1|. One",
  "-One|",
  "1.One|",
  "1234567890. One|",
  "999999999. One|",
  "999999999) One|",
  "- - -|",
  "* * *|",
  "_ _ _|",
  "***|",
  "> * * *|",
  "> - - -|",
  "    * * *|",
  "    code|",
  "    > - One|",
  "-|   One",
  "{- One}",
  "- {One}",
];

for (const before of LEFT_TO_THE_BROWSER) {
  test(`the newline key is the browser's on ${JSON.stringify(before)} under any text around it`, () => {
    for (const [above, below] of AROUND) expect(newline(above + before + below)).toBeUndefined();
  });
}

test("the newline key acts from the start of the words, at each place of the line", () => {
  const text = "  > 1. [x] Alpha";
  const words = text.indexOf("Alpha");
  for (let caret = 0; caret <= text.length; caret++) {
    const edit = listLineNewline(text, caret, caret);
    if (caret < words) {
      expect({ caret, edit }).toEqual({ caret, edit: undefined });
    } else {
      expect({ caret, text: edit?.text }).toEqual({ caret, text: "\n  > 2. [ ] " });
    }
  }
});

test("the newline key on the last line of a long made-up text reads that line alone", () => {
  const block = "\n  *\n   > - -\n\ta\n\t1)";
  const blocks = block.repeat(Math.floor((31_990 - "* a".length) / block.length));
  const text = `* ${"a".repeat(31_990 - "* ".length - blocks.length)}${blocks}`;
  expect(text.length).toBe(31_990);
  const edit = listLineNewline(text, text.length, text.length);
  expect(edit).toEqual({
    caret: text.length - 2,
    end: text.length,
    start: text.length - 3,
    text: "\n",
  });
});

for (const [marker, width] of [
  ["- ", 2],
  ["* ", 2],
  ["-\t", 4],
] as const) {
  test(`ten presses after a line of ${JSON.stringify(marker)} markers at the box's limit continue it in under a second`, () => {
    const markers = Math.floor((31_990 - "x".length) / marker.length);
    const text = `${marker.repeat(markers)}x`;
    const inserted = `\n${" ".repeat(width * (markers - 1))}${marker}`;
    const started = performance.now();
    for (let press = 0; press < 10; press++) {
      expect(listLineNewline(text, text.length, text.length)).toEqual({
        caret: text.length + inserted.length,
        end: text.length,
        start: text.length,
        text: inserted,
      });
    }
    expect(performance.now() - started).toBeLessThan(1_000);
  });
}
