/**
 * The newline key on nests of a thousand marks of the shapes whose deepest nests the browser Job
 * times: the text the key writes and its caret, pinned from the key's own output. The check judges
 * each respelling the split writes there with the pairing arithmetic (`changesNeeded`), so a press
 * reads three whole texts at any depth; measured at the deepest nests the box admits, a press peaks
 * within 2.5 times the memory of one GFM read of the same text.
 */

import { expect, test } from "bun:test";
import { createHash } from "node:crypto";

import { listNewlineEdit } from "./textarea-list-newline";

const letter = (level: number) => String.fromCharCode(97 + (level % 26));

/** A nest of `levels` marks whose openers `a` and `b` alternate with a word after each, and whose
 *  closers stand glued, innermost first, with the caret inside the innermost. */
function alternating(levels: number, a: string, b: string): [string, number] {
  const open = Array.from({ length: levels }, (_, i) => `${i % 2 === 0 ? a : b}w${i} `).join("");
  const close = Array.from({ length: levels }, (_, i) => (i % 2 === 0 ? a : b))
    .reverse()
    .join("");
  const head = `- a ${open}k`;
  return [`${head} m${close} b`, head.length];
}

/** `levels` worded levels alternating `*` and `_` over four emphases glued at the new item's
 *  start, whose split leaves out marks. */
function dropping(levels: number): [string, number] {
  const outer = Array.from({ length: levels }, (_, i) => `${i % 2 === 0 ? "*" : "_"}${letter(i)} `);
  const closers = Array.from(
    { length: levels },
    (_, i) => ` ${letter(i)}${i % 2 === 0 ? "*" : "_"}`
  );
  const head = `- ${outer.join("")}*k _l *m _n x`;
  return [`${head} y_*_*${closers.reverse().join("")}`, head.length];
}

// Each row: the shape and what the key writes at a thousand levels: the written text's SHA-256,
// its length and first characters of the new item's line, and the caret.
for (const [name, shape, sha256, length, newItem, caret] of [
  [
    "`*` over `__`",
    (n: number) => alternating(n, "*", "__"),
    "47f0061bbd7845940cceb3141e491f2f7b5008ba8f42ebd537d3c3c67465f9e5",
    9912,
    "-  _____*_______*****___",
    7898,
  ],
  [
    "`**` over `_`",
    (n: number) => alternating(n, "**", "_"),
    "1a1306c00f08fce87f5185e07beb377ebc30cf0fd26880e4ea4a3a07d31cdaff",
    9912,
    "-  _____*****_**********",
    7898,
  ],
  [
    "`*` glued",
    (n: number) => alternating(n, "*", "*"),
    "4237f30aa31d14437516986ca4271167d57ed55beb3f2aabaddc8b421a8597ae",
    6908,
    "-  _*_m_*_ b",
    6898,
  ],
  [
    "`**` glued",
    (n: number) => alternating(n, "**", "**"),
    "c9204b6101e8a15c6c9f818fa3ff4435fb192d1be6f64383700c3de1fa4c724c",
    12902,
    "-  *********************",
    8898,
  ],
  [
    "`*` and `_` that leaves out marks",
    dropping,
    "1458e294db6c0ecce6ba31b8e9d5810f3d371a5d54e03839f236dfebbdf6bbf7",
    8032,
    "-  *********************",
    4022,
  ],
] as const) {
  test(`the newline key writes a nest of a thousand ${name} as before`, () => {
    const [text, at] = shape(1000);
    const edit = listNewlineEdit(text, at);
    if (edit === undefined) throw new Error("The key left the newline to the browser");
    const written = `${text.slice(0, edit.start)}${edit.text}${text.slice(edit.end)}`;
    const line = written.indexOf("\n") + 1;
    expect({
      caret: edit.caret,
      length: written.length,
      newItem: written.slice(line, line + newItem.length),
      sha256: createHash("sha256").update(written).digest("hex"),
    }).toEqual({ caret, length, newItem, sha256 });
  });
}
