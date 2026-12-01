import { expect, spyOn, test } from "bun:test";

import { type CaretAt, placeAt } from "../caret-place";
import { holdDrawnWords, pressInWords, rowWordsAt } from "./pressed-words";

// A press on a statement's words is read as the count of the characters its editor holds before
// it, and the word pressed with its neighbours, from the words the view drew: each inline kind the
// view draws in place of what the editor holds counts as the editor holds it. Each case reads the
// count and the word whole, so a count off by the kind's characters fails here even where the
// editor would find the word pressed again (`caret-place.ts`'s `placeAt`).

/**
 * Draws `html` as a statement's drawn words and reads a press `into` characters into its text
 * `pressed`, at the point (1, 2), where the browser's `caretPositionFromPoint` finds that place.
 */
function pressIn(html: string, pressed: string, into: number): CaretAt {
  return pressAt(html, (words) => {
    const walker = document.createTreeWalker(words, NodeFilter.SHOW_TEXT);
    let text = walker.nextNode();
    while (text !== null && text.textContent !== pressed) text = walker.nextNode();
    if (text === null) throw new Error(`the words draw no text "${pressed}"`);
    return [text, into];
  });
}

/** The end of the words' paragraph, past the last thing it draws: where a press past the end of
 *  its line falls, as the browser finds the place. */
function paragraphEnd(words: HTMLElement): readonly [Node, number] {
  const paragraph = words.firstElementChild ?? words;
  return [paragraph, paragraph.childNodes.length];
}

/** Draws `html` as a statement's drawn words and reads a press at the point `at`, (1, 2) where
 *  none is given, where the browser's `caretPositionFromPoint` finds the place `place` reads in
 *  them. */
function pressAt(
  html: string,
  place: (words: HTMLElement) => readonly [Node, number],
  [atX, atY]: readonly [number, number] = [1, 2]
): CaretAt {
  const words = document.createElement("div");
  words.setAttribute("data-node-words", "");
  words.innerHTML = html;
  document.body.append(words);
  const original = Object.getOwnPropertyDescriptor(document, "caretPositionFromPoint");
  try {
    const [offsetNode, offset] = place(words);
    Object.defineProperty(document, "caretPositionFromPoint", {
      configurable: true,
      value: (x: number, y: number) => (x === atX && y === atY ? { offsetNode, offset } : null),
    });
    return pressInWords(words, atX, atY);
  } finally {
    if (original === undefined) Reflect.deleteProperty(document, "caretPositionFromPoint");
    else Object.defineProperty(document, "caretPositionFromPoint", original);
    words.remove();
  }
}

/** What `run` answers while every element draws `boxes` as its client rects: one box or several
 *  on a line, each line's boxes left to right on the screen, as Chromium gives them. happy-dom
 *  lays nothing out and gives each element a box of no size at the page's corner, which the press
 *  at (1, 2) is past, so a case of a press inside an atom gives the atom a line that holds the
 *  press. */
function withLines<Answer>(boxes: readonly DOMRect[], run: () => Answer): Answer {
  const lines = spyOn(HTMLElement.prototype, "getClientRects").mockImplementation(
    () => boxes as unknown as DOMRectList
  );
  try {
    return run();
  } finally {
    lines.mockRestore();
  }
}

/** A line that holds the press at (1, 2). */
const AROUND_PRESS = new DOMRect(-10, -8, 60, 20);

const AFTER = " first, then the rest.";
/** Inline html the view draws as an atom: the editor holds no text of it. */
const HTML_ATOM = '<span data-row-written="" data-type="html">&lt;name&gt;</span>';
/** Words with inline html in them, and words with a hard break in them. */
const KEPT = `<p>Kept by ${HTML_ATOM}${AFTER}</p>`;
const BROKEN = "<p>Line one.<br>Line two, then the rest.</p>";

const CITED = "dispatch://CORE-2";
/** A reference drawn by its target's key and title, and words that it ends. */
const REFERENCE = `<a data-row-reference="${CITED}" data-row-written="${CITED}" href="/CORE-2"><span>CORE-2</span> The other issue</a>`;
const ENDS_IN_REFERENCE = `<p>Read ${REFERENCE}</p>`;
const MENTIONED = "dispatch://CORE-1/spec#b-r2";
/** A mention drawn as a chip by its block's words, and words that it ends. */
const MENTION = `<a data-row-chip="" data-row-reference="${MENTIONED}" data-row-written="${MENTIONED}" href="/CORE-1/spec#b-r2">The other statement</a>`;
const ENDS_IN_MENTION = `<p>Read ${MENTION}</p>`;

test("a press after a reference counts it as its text wrote it, once for all its words", () => {
  const html = `<p>Read ${REFERENCE}${AFTER}</p>`;
  expect(pressIn(html, AFTER, 3)).toEqual({
    x: 1,
    y: 2,
    offset: "Read ".length + CITED.length + 3,
    word: [`${CITED} `, "first,", " then", 2],
  });
});

test("a press after a mention counts it as its text wrote it", () => {
  const html = `<p>Read ${MENTION}${AFTER}</p>`;
  expect(pressIn(html, AFTER, 3)).toEqual({
    x: 1,
    y: 2,
    offset: "Read ".length + MENTIONED.length + 3,
    word: [`${MENTIONED} `, "first,", " then", 2],
  });
});

test("a press after inline html counts the html as nothing", () => {
  expect(pressIn(KEPT, AFTER, 3)).toEqual({
    x: 1,
    y: 2,
    offset: "Kept by ".length + 3,
    word: ["by  ", "first,", " then", 2],
  });
});

test("a press after a footnote's reference counts the reference as nothing", () => {
  const html = `<p>Read the note<sup data-row-written="" data-type="footnote_reference">1</sup>${AFTER}</p>`;
  expect(pressIn(html, AFTER, 3)).toEqual({
    x: 1,
    y: 2,
    offset: "Read the note".length + 3,
    word: ["note ", "first,", " then", 2],
  });
});

test("a press after a picture counts the picture as nothing", () => {
  const html = `<p>See <a data-row-written="" data-dispatch-picture="dispatch://CORE-1/artifact/shot-png" data-picture-caption="shot.png" href="/CORE-1/artifact/shot-png"><span>shot.png</span></a>${AFTER}</p>`;
  expect(pressIn(html, AFTER, 3)).toEqual({
    x: 1,
    y: 2,
    offset: "See ".length + 3,
    word: ["See  ", "first,", " then", 2],
  });
});

// A hard break holds no text in the view or the editor, and each reading counts it as one
// character, "\n", so the count after it is never the count before it, and the words on each side
// of it read as two words there, as they do in the editor's reading.
test("a press after a hard break counts the break as one character", () => {
  expect(pressIn(BROKEN, "Line two, then the rest.", 6)).toEqual({
    x: 1,
    y: 2,
    offset: "Line one.\n".length + 6,
    word: ["Line ", "two,", " then", 1],
  });
});

// The count at the start of the text after an atom is also the end of the text before it, so the
// press says which of the two it was at; at the start of the text after a break it says so too.
test("a press at the start of the text after a hard break or an atom says the caret goes into that text", () => {
  expect(pressIn(BROKEN, "Line two, then the rest.", 0)).toEqual({
    x: 1,
    y: 2,
    offset: "Line one.\n".length,
    word: ["one.\n", "Line", " two,", 0],
    after: "text",
  });
  expect(pressIn(KEPT, AFTER, 0)).toEqual({ x: 1, y: 2, offset: "Kept by ".length, after: "text" });
});

// An atom that opens the words holds no text, so the count at the start of the text after it is
// 0, as at the words' start and inside the atom. The atom is counted before that text all the
// same, so the press says it goes into that text, after the atom.
test("a press at the start of the text after an atom that opens the words says the caret goes into that text", () => {
  expect(pressIn(`<p>${HTML_ATOM}${AFTER}</p>`, AFTER, 0)).toEqual({
    x: 1,
    y: 2,
    offset: 0,
    after: "text",
  });
});

test("a press at the end of the text before a break, inside an atom or at the words' start goes into no next text", () => {
  const end = pressIn(BROKEN, "Line one.", "Line one.".length);
  expect(end).toEqual({ x: 1, y: 2, offset: 9, word: ["Line ", "one.", "\nLine", 4] });
  expect(end.after).not.toBe("text");
  const atom = withLines([AROUND_PRESS], () => pressIn(KEPT, "<name>", 2));
  expect(atom).toEqual({ x: 1, y: 2, offset: "Kept by ".length });
  expect(atom.after).not.toBe("text");
  const start = pressIn(BROKEN, "Line one.", 0);
  expect(start).toEqual({ x: 1, y: 2, offset: 0, word: ["", "Line", " one.", 0] });
  expect(start.after).not.toBe("text");
});

const PICTURE = `data-dispatch-picture="dispatch://CORE-1/artifact/shot-png" data-picture-caption="shot.png" href="/CORE-1/artifact/shot-png"`;
/**
 * Each atom the view draws, with a place inside it a press can fall at: inline html, a footnote's
 * reference, a picture by its caption's link, and a picture that has loaded, which draws no text.
 */
const ATOMS: readonly (readonly [
  atom: string,
  inside: (atom: Element) => readonly [Node, number],
])[] = [
  [HTML_ATOM, (atom) => [atom.firstChild ?? atom, 2]],
  [
    '<sup data-row-written="" data-type="footnote_reference">1</sup>',
    (atom) => [atom.firstChild ?? atom, 0],
  ],
  [
    `<a data-row-written="" ${PICTURE}><span>shot.png</span></a>`,
    (atom) => [atom.firstChild?.firstChild ?? atom, 3],
  ],
  [`<a data-row-written="" ${PICTURE}><img alt="shot.png"></a>`, (atom) => [atom, 1]],
];
const NOTE = "Read the note";
/** The press at the end of `NOTE`, before an atom after it. */
const AT_NOTE_END: CaretAt = { x: 1, y: 2, offset: NOTE.length, word: ["the ", "note", "", 4] };
/** `NOTE` and then inline HTML that ends the words. */
const NOTE_AND_HTML = `<p>${NOTE}${HTML_ATOM}</p>`;

/** A press at `at`, (1, 2) where none is given, that the browser answers in the last marked
 *  element `paragraph` draws, at `offset` into its last text: a place inside an atom, or inside a
 *  reference's link. */
function pressInLastMark(
  paragraph: string,
  offset: number,
  at?: readonly [number, number]
): CaretAt {
  return pressAt(
    paragraph,
    (words) => {
      const marks = words.querySelectorAll("[data-row-written]");
      const mark = marks[marks.length - 1] ?? words;
      const walker = document.createTreeWalker(mark, NodeFilter.SHOW_TEXT);
      let text: Node | null = null;
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) text = node;
      return [text ?? mark, offset];
    },
    at
  );
}

// An atom that ends the words holds no text, so the count past it is also the end of the text
// before it, as at the start of the text after one: the press says it was past the atom, for the
// editor to put the caret after it, where the block ends. The editor holds a reference as text,
// so the count past one that ends the words is past it already, and says nothing more.
test("a press past an atom that ends the words says the caret goes after it", () => {
  for (const [atom] of ATOMS) {
    expect(pressAt(`<p>${NOTE}${atom}</p>`, paragraphEnd), atom).toEqual({
      ...AT_NOTE_END,
      after: "atoms",
    });
  }
  const past = pressAt(ENDS_IN_REFERENCE, paragraphEnd);
  expect(past).toEqual({
    x: 1,
    y: 2,
    offset: "Read ".length + CITED.length,
    word: ["Read ", CITED, "", CITED.length],
  });
  expect(past.after).not.toBe("text");
});

test("a press inside an atom that ends the words goes before it", () => {
  for (const [atom, inside] of ATOMS) {
    const at = withLines([AROUND_PRESS], () =>
      pressAt(`<p>${NOTE}${atom}</p>`, (words) =>
        inside(words.firstElementChild?.lastElementChild ?? words)
      )
    );
    expect(at, atom).toEqual(AT_NOTE_END);
    expect(at.after, atom).not.toBe("text");
  }
});

// The browser can answer a point past the end of an atom's line with a place inside the atom:
// Chromium answers a press 1 to 100 px past inline HTML that ends a line with the end of the
// HTML's text. Such a place inside an atom the editor holds no text of is read by the atom's last
// line: a point past its end, on that line, goes after the atom, as a press past the end of the
// words does, or at the start of the text after it where text follows on the next line. A point on
// that line's end, inside the line or on a line of the atom before its last stays inside the atom,
// at its start. The end is the line's right edge: the view draws every statement left to right. A
// reference is text the editor holds, and a place inside one is read by its last line too: a point
// past the end of that line goes after the reference's words as the editor holds them. A place in
// the text after an atom reads no line of the atom. happy-dom lays nothing out, so each case gives
// the atom's lines, placed from the press at (1, 2).
test("a press the browser answers inside an atom, past the end of its last line, says the caret goes after it", () => {
  const after: CaretAt = { ...AT_NOTE_END, after: "atoms" };
  // A press the browser answers at the end of the text of the last atom `paragraph` draws, as
  // Chromium answers a point past inline HTML that ends a line.
  const pressPast = (paragraph: string) => pressInLastMark(paragraph, "<name>".length);
  let line = new DOMRect();
  let earlier: DOMRect | undefined;
  const lines = spyOn(HTMLElement.prototype, "getClientRects").mockImplementation(
    () => (earlier === undefined ? [line] : [earlier, line]) as unknown as DOMRectList
  );
  try {
    for (const past of [1, 10, 40, 100]) {
      line = new DOMRect(1 - past - 60, -8, 60, 20);
      for (const [atom, inside] of ATOMS) {
        const at = pressAt(`<p>${NOTE}${atom}</p>`, (words) =>
          inside(words.firstElementChild?.lastElementChild ?? words)
        );
        expect(at, `${past} px past ${atom}`).toEqual(after);
      }
      expect(pressPast(NOTE_AND_HTML), `${past} px past the end`).toEqual(after);
      expect(pressPast(KEPT), `${past} px past, before text`).toEqual({
        x: 1,
        y: 2,
        offset: "Kept by ".length,
        after: "text",
      });
    }
    // On the end of the atom's last line, inside the line, and on the atom's line before its last.
    const stays = [
      [new DOMRect(-59, -8, 60, 20), undefined],
      [new DOMRect(-30, -8, 60, 20), undefined],
      [new DOMRect(-99, 20, 60, 20), new DOMRect(-30, -8, 60, 20)],
    ] as const;
    for (const [box, before] of stays) {
      line = box;
      earlier = before;
      const at = pressPast(NOTE_AND_HTML);
      const name = `line ${box.left} to ${box.right}, ${box.top} to ${box.bottom}`;
      expect(at, name).toEqual(AT_NOTE_END);
      expect(at.after, name).not.toBe("text");
    }
    earlier = undefined;
    // A point past the end of the line a reference ends, which the browser answers inside the
    // reference's link, goes after the reference's words as the editor holds them; a place in the
    // text after an atom reads no line of the atom.
    line = new DOMRect(-60, -8, 60, 20);
    const title = " The other issue";
    expect(pressIn(ENDS_IN_REFERENCE, title, title.length)).toEqual({
      x: 1,
      y: 2,
      offset: "Read ".length + CITED.length,
      word: ["Read ", CITED, "", CITED.length],
    });
    lines.mockClear();
    expect(pressIn(KEPT, AFTER, 3)).toEqual({
      x: 1,
      y: 2,
      offset: "Kept by ".length + 3,
      word: ["by  ", "first,", " then", 2],
    });
    expect(lines, "a press off an atom laid the atom out").not.toHaveBeenCalled();
  } finally {
    lines.mockRestore();
  }
});

/** A line's last text, which ends with a space the line's end collapses. */
const LINE_END = "the second line ends with ";
/** A picture whose reference names no artifact, as the view draws it: a link with no words. */
const EMPTY_LINK = '<a data-row-written="" href="/CORE-1"></a>';

/** A press past the end of the line `LINE_END` begins, in a paragraph of `LINE_END` and then
 *  `rest`, which Chromium answers in `LINE_END`, before its last space. */
function pressBeforeLastSpace(rest: string): CaretAt {
  return pressIn(`<p>${LINE_END}${rest}</p>`, LINE_END, LINE_END.length - 1);
}

// Chromium answers a point past the end of a line whose last text ends with a space with a place
// in that text before the space, which the line's end collapses, and so before what follows the
// text on the line: a picture whose reference names no artifact, drawn as a link with no words in
// one box of no width. Such a place stands at the end of its line, so the press counts the space
// and goes past the atom, to the hard break that ends the line or to the words' end, and says it
// is past the atom. An element drawn in a box after the place keeps the press where the browser
// answered it, before that element.
test("a press the browser answers before a line's last space, with an empty atom after it, goes to the end of the line", () => {
  const empty = [new DOMRect(718, 495, 0, 19)];
  expect(withLines(empty, () => pressBeforeLastSpace(`${EMPTY_LINK}<br>Next line.`))).toEqual({
    x: 1,
    y: 2,
    offset: LINE_END.length,
    after: "atoms",
  });
});

test("a press the browser answers before the words' last space, with an empty atom that ends them, goes to their end", () => {
  const empty = [new DOMRect(718, 519, 0, 19)];
  expect(withLines(empty, () => pressBeforeLastSpace(EMPTY_LINK))).toEqual({
    x: 1,
    y: 2,
    offset: LINE_END.length,
    after: "atoms",
  });
});

test("a press the browser answers before a line's last space stays there where an element in a box follows it", () => {
  const drawn = [new DOMRect(678, 495, 58, 19)];
  expect(withLines(drawn, () => pressBeforeLastSpace(`${HTML_ATOM}<br>Next line.`))).toEqual({
    x: 1,
    y: 2,
    offset: LINE_END.length - 1,
    word: ["ends ", "with", " \nNext", 4],
  });
});

// The end of a paragraph ends the line the press was on, as a hard break does: a statement holds
// one paragraph or more (`pmdoc/schema/blocks.json`'s `requirement`), and the view draws each as a
// `p`. A press the browser answers before the last space of a paragraph that a picture naming no
// artifact ends goes to the end of that paragraph, past the picture, and says it is past the atom,
// and not into the next paragraph.
test("a press past a picture that names no artifact, which ends a paragraph, goes to the end of that paragraph", () => {
  const empty = [new DOMRect(718, 495, 0, 19)];
  const html = `<p>${LINE_END}${EMPTY_LINK}</p><p>Second paragraph.</p>`;
  expect(withLines(empty, () => pressIn(html, LINE_END, LINE_END.length - 1))).toEqual({
    x: 1,
    y: 2,
    offset: LINE_END.length,
    after: "atoms",
  });
});

// A line can end with an atom or a reference and then a picture that names no artifact, which
// draws no box. Chromium answers a point past the end of that line with a place inside the atom or
// the reference, which reads as right after it; nothing after that place on the line draws a box,
// so it stands at the end of the line too, and the press goes past the picture, to the hard break
// that ends the line or to the words' end, and says it is past the atom, as a press past a line
// that ends with the picture alone does. happy-dom lays nothing out, so the case gives the atom or
// the reference one box, placed from the press at (1, 2), and the picture a box of no width.
test("a press past an atom or a reference and then a picture that names no artifact goes after the picture", () => {
  const line = new DOMRect(-60, -8, 60, 20);
  const picture = new DOMRect(0, -8, 0, 20);
  const boxes = spyOn(HTMLElement.prototype, "getClientRects").mockImplementation(function (
    this: HTMLElement
  ) {
    return [this.hasChildNodes() ? line : picture] as unknown as DOMRectList;
  });
  try {
    const html = `<p>Read ${HTML_ATOM}${EMPTY_LINK}<br>Next line.</p>`;
    expect(pressIn(html, "<name>", "<name>".length), "past inline HTML").toEqual({
      x: 1,
      y: 2,
      offset: "Read ".length,
      after: "atoms",
    });
    const title = " The other issue";
    const reference = `<p>Read ${REFERENCE}${EMPTY_LINK}</p>`;
    expect(pressIn(reference, title, title.length), "past a reference").toEqual({
      ...afterWritten(CITED, 1, 2),
      after: "atoms",
    });
  } finally {
    boxes.mockRestore();
  }
});

/** The press at the end of `NOTE` at the point (`x`, `y`): it stays inside the atom after the
 *  note, at its start, or, `past` it, goes after it (`after: "atoms"`). */
function noteEnd(x: number, y: number, past?: true): CaretAt {
  return past === undefined ? { ...AT_NOTE_END, x, y } : { ...AT_NOTE_END, after: "atoms", x, y };
}

/** A press past a reference or a mention that ends the words: after its words as written. */
function afterWritten(written: string, x: number, y: number): CaretAt {
  return {
    x,
    y,
    offset: "Read ".length + written.length,
    word: ["Read ", written, "", written.length],
  };
}

// The boxes the real Spec view draws for each inline kind, one row each, as the row "a press on
// each inline kind of a Spec statement, at each place" of `e2e/issue-page-j.e2e.ts` measured them
// in Chromium (its `E2E-BOXES` lines) at 1440 and 390 px, pressed where that row presses, with the
// place the caret goes. A rule that reads one of them right and another wrong fails here. An atom
// stands on one line as one box as tall as its font, 19 px on a 24 px line, and a picture's caption
// 25 px. A footnote's reference is the schema's `sup`, raised in a box 14 px tall, as the row's
// "footnote reference" cells measured it inside the first line at 390 px and ending the words at
// 1440 px: a press past the end of the words 4.6 px below that box still stands on its 24 px line
// and goes after it, as the press beside the box does, so neither the last box's top nor its foot
// bounds its line. Inline HTML that wraps draws one box on each of two lines at 390 px, as the
// row's "inline HTML that wraps" cell inside it measured it, the first box ending right of the
// last: a press in the band below the first line's box, right of the last line's end, stands on
// the first line, since the two lines meet half way between the two boxes and not at the first
// box's foot, and stays at the atom's start. A reference is drawn in two boxes on one line at
// 1440 px, its key and its title, and its link wraps at 390 px into boxes 25 px tall on 24 px
// lines, which overlap the line above by 1 px: so a box's line is read from its middle.
test("a press around each inline kind is read by the line it is on, in the boxes the Spec view draws", () => {
  const end = "<name>".length;
  const html = NOTE_AND_HTML;
  const picture = `<p>${NOTE}<a data-row-written="" ${PICTURE}><span>shot.png</span></a></p>`;
  const note = `<p>${NOTE}<sup data-row-written="" data-type="footnote_reference">k5</sup></p>`;
  const rows: readonly (readonly [
    name: string,
    boxes: readonly DOMRect[],
    press: () => CaretAt,
    caret: CaretAt,
  ])[] = [
    [
      "inline HTML, inside it, at 1440 px",
      [new DOMRect(578, 447, 58, 19)],
      () => pressInLastMark(html, 2, [607, 457]),
      noteEnd(607, 457),
    ],
    [
      "inline HTML, past the end of the words, at 1440 px",
      [new DOMRect(678, 495, 58, 19)],
      () => pressInLastMark(html, end, [756, 505]),
      noteEnd(756, 505, true),
    ],
    [
      "inline HTML, past the end of the words, at 390 px",
      [new DOMRect(170, 489, 58, 19)],
      () => pressInLastMark(html, end, [248, 499]),
      noteEnd(248, 499, true),
    ],
    [
      "inline HTML that wraps, in the band below its first line's box, right of its last line's end, at 390 px",
      [new DOMRect(75, 369.21875, 271, 19), new DOMRect(26, 393.21875, 291, 19)],
      () => pressInLastMark(html, 2, [330, 389.5]),
      noteEnd(330, 389.5),
    ],
    [
      "a picture's caption, past the end of the words, at 390 px",
      [new DOMRect(170, 486, 60, 25)],
      () => pressInLastMark(picture, "shot.png".length, [250, 499]),
      noteEnd(250, 499, true),
    ],
    [
      "a footnote's reference, inside it, at 390 px",
      [new DOMRect(70, 439.375, 13, 14)],
      () => pressInLastMark(note, 1, [76, 446]),
      noteEnd(76, 446),
    ],
    [
      "a footnote's reference, past the end of the words, at 1440 px",
      [new DOMRect(678, 493.375, 13, 14)],
      () => pressInLastMark(note, "k5".length, [711, 500]),
      noteEnd(711, 500, true),
    ],
    [
      "a footnote's reference, below its raised box, past the end of the words, at 1440 px",
      [new DOMRect(678, 493.375, 13, 14)],
      () => pressInLastMark(note, "k5".length, [711, 512]),
      noteEnd(711, 512, true),
    ],
    [
      "a reference in two boxes on one line, past the end of the words, at 1440 px",
      [new DOMRect(673, 507, 45, 19), new DOMRect(718, 507, 462, 19)],
      () => pressInLastMark(ENDS_IN_REFERENCE, " The other issue".length, [1200, 517]),
      afterWritten(CITED, 1200, 517),
    ],
    [
      "a reference wrapped in three overlapping boxes, past the end of the words, at 390 px",
      [new DOMRect(165, 510, 128, 25), new DOMRect(26, 534, 297, 25), new DOMRect(26, 558, 74, 25)],
      () => pressInLastMark(ENDS_IN_REFERENCE, " The other issue".length, [120, 571]),
      afterWritten(CITED, 120, 571),
    ],
    [
      "a mention, past the end of the words, at 390 px",
      [new DOMRect(169, 512.203125, 174, 24.59375)],
      () => pressInLastMark(ENDS_IN_MENTION, "The other statement".length, [363, 525]),
      afterWritten(MENTIONED, 363, 525),
    ],
    [
      "a mention wrapped onto two lines, past the end of the line it ends, at 390 px",
      [new DOMRect(213, 462.203125, 128, 24.59375), new DOMRect(26, 487.203125, 43, 24.59375)],
      () => pressInLastMark(ENDS_IN_MENTION, "The other statement".length, [89, 500]),
      afterWritten(MENTIONED, 89, 500),
    ],
  ];
  for (const [name, boxes, press, caret] of rows) {
    const at = withLines(boxes, press);
    expect(at, name).toEqual(caret);
    expect(at.after, name).toBe(caret.after);
  }
});

// A row's words can hold blocks other than paragraphs - a callout holds any block - and the end
// of a paragraph ends the line the press was on whatever block follows it, as it does where a
// paragraph follows. A press past the end of a paragraph that a code block or a heading follows
// counts to that end, and says nothing of going on into the next text, which would put the caret
// at the start of the code or the heading.
test("a press past the end of a paragraph that a code block or a heading follows stays in that paragraph", () => {
  const words = "First words.";
  expect(pressIn(`<p>${words}</p><pre><code>bun run build</code></pre>`, words, 12)).toEqual({
    x: 1,
    y: 2,
    offset: 12,
    word: ["First ", "words.bun", " run", 6],
  });
  expect(pressIn(`<p>${words}</p><h3>Next part</h3>`, words, 12)).toEqual({
    x: 1,
    y: 2,
    offset: 12,
    word: ["First ", "words.Next", " part", 6],
  });
});

// The same press where the paragraph ends with an atom goes after the atom, at the paragraph's
// end, and not into the code block after it.
test("a press past an atom that ends a paragraph a code block follows goes after the atom", () => {
  const html = `<p>Kept by ${HTML_ATOM}</p><pre><code>bun run build</code></pre>`;
  expect(pressAt(html, paragraphEnd)).toEqual({
    x: 1,
    y: 2,
    offset: "Kept by ".length,
    word: ["by ", "bun", " run", 0],
    after: "atoms",
  });
});

// A row can draw more than the block its editor edits: a decision's row draws its heading and the
// section under it, and its editor edits the heading alone. A press on the section counts past
// the end of the block's text, and the caret goes to that end, the block's place nearest the
// press, even where the section repeats the words around the pressed word that the block holds.
test("a count past the end of the block's text puts the caret at its end, though the block holds the pressed word", () => {
  const section = "We chose Postgres for storage since it keeps writes.";
  const at = pressIn(
    `<h2>Use Postgres for storage</h2><p>${section}</p>`,
    section,
    "We chose Postgres f".length
  );
  expect(at.word).toEqual(["Postgres ", "for", " storage", 1]);
  const block = document.createElement("div");
  block.contentEditable = "true";
  block.innerHTML = "<h2>Use Postgres for storage</h2>";
  document.body.append(block);
  try {
    const heading = block.querySelector("h2")?.firstChild;
    if (heading == null) throw new Error("the block draws no heading's text");
    expect(placeAt(block, at)).toEqual([heading, "Use Postgres for storage".length]);
  } finally {
    block.remove();
  }
});

/** Draws `html` as a block of a row's editor, its atoms `contenteditable="false"` as the editor
 *  draws them, and answers where the press `at` puts the caret in it (`placeAt`), as `[the text
 *  of the node it lands in, or the node's tag, offset]`. */
function placedIn(html: string, at: CaretAt): readonly [string, number] {
  const block = document.createElement("div");
  block.contentEditable = "true";
  block.innerHTML = html;
  document.body.append(block);
  try {
    const [node, offset] = placeAt(block, at);
    return [node instanceof Text ? node.data : (node as Element).localName, offset];
  } finally {
    block.remove();
  }
}

// A heading ends its line as a paragraph does: a press past the end of a heading that ends with
// an atom or a reference, a paragraph after it, counts to the heading's end and goes past at most
// the atom, and not into the paragraph's text. A callout's row can open with a heading.
test("a press past the end of a heading that ends with an atom or a reference stays in that heading", () => {
  const atAtom = pressAt(`<h3>Title ${HTML_ATOM}</h3><p>Body words</p>`, paragraphEnd);
  expect(atAtom).toEqual({
    x: 1,
    y: 2,
    offset: "Title ".length,
    word: ["Title ", "Body", " words", 0],
    after: "atoms",
  });
  const editorAtom = '<span contenteditable="false" data-type="html">&lt;name&gt;</span>';
  expect(placedIn(`<h3>Title ${editorAtom}</h3><p>Body words</p>`, atAtom)).toEqual(["h3", 2]);
  const atReference = pressAt(`<h3>Read ${REFERENCE}</h3><p>Body words</p>`, paragraphEnd);
  expect(atReference).toEqual({
    x: 1,
    y: 2,
    offset: `Read ${CITED}`.length,
    word: ["Read ", `${CITED}Body`, " words", CITED.length],
  });
  expect(atReference.after).toBeUndefined();
});

// The block's end, where a count past its text lands, is past the atoms that end it: a letter
// typed at a press on a decision's section goes after the heading's footnote reference or inline
// HTML, and not between the heading's last word and its atom.
test("a count past the end of the block's text puts the caret after the atoms that end the block", () => {
  const section = "We chose Postgres for storage.";
  for (const [drawn, held] of [
    [
      '<sup data-row-written="" data-type="footnote_reference">1</sup>',
      '<sup contenteditable="false" data-type="footnote_reference">1</sup>',
    ],
    [HTML_ATOM, '<span contenteditable="false" data-type="html">&lt;name&gt;</span>'],
  ] as const) {
    const at = pressIn(`<h2>Use Postgres${drawn}</h2><p>${section}</p>`, section, 12);
    expect(at.offset).toBe("Use Postgres".length + 12);
    expect(placedIn(`<h2>Use Postgres${held}</h2>`, at), drawn).toEqual(["h2", 2]);
  }
});

// A drawn diagram puts a summary for the disclosure that holds its source in the row's words, and
// one that failed puts a line that says why, neither of which the editor holds as its text: the
// editor draws its own `contenteditable="false"`. A press after a diagram counts neither, so it
// lands in the word pressed, and not 14 characters later, past the block's end.
test("a press after a drawn or a failed diagram counts none of the words the view adds to it", () => {
  const source =
    '<details class="dispatch-mermaid-source"><summary>Mermaid source</summary><pre><code>graph TD</code></pre></details>';
  const drawn = `<figure class="dispatch-mermaid"><div class="dispatch-mermaid-preview"></div>${source}</figure>`;
  const failed = `<figure class="dispatch-mermaid"><p role="status">Parse error on line 1</p>${source}</figure>`;
  const after = "See above.";
  for (const figure of [drawn, failed]) {
    const at = pressIn(`<p>Intro</p>${figure}<p>${after}</p>`, after, 1);
    expect(at.offset, figure).toBe("Intro".length + "graph TD".length + 2);
    expect(at.word, figure).toEqual(["TD\n", "See", " above.", 1]);
    const editorBlock =
      '<div class="proof-code-block"><div class="proof-mermaid-preview" contenteditable="false"></div>' +
      '<div class="proof-mermaid-status" contenteditable="false"></div><details class="proof-mermaid-source">' +
      '<summary contenteditable="false">Mermaid source</summary><pre><code>graph TD</code></pre></details></div>';
    expect(placedIn(`<p>Intro</p>${editorBlock}<p>${after}</p>`, at), figure).toEqual([after, 1]);
  }
});

// A row's code block and its table scroll sideways, and each takes a tab stop for the keys that
// scroll it (`RowText.tsx`'s `useOutOfTabOrder`), but their words are the row's text: a press on
// them is a press on the row's words. A link in them is a link still.
test("a press on the words of a code block or a table is a press on the row's words, and one on a link in them is not", () => {
  const row = document.createElement("div");
  row.setAttribute("data-pressed-row", "");
  row.innerHTML =
    '<div data-node-words=""><pre tabindex="-1"><code>bun run build</code></pre>' +
    '<table tabindex="-1"><tbody><tr><td>cell words <a href="/CORE-2">CORE-2</a></td></tr></tbody></table></div>';
  document.body.append(row);
  try {
    const words = row.querySelector<HTMLElement>("[data-node-words]");
    const rows = "[data-pressed-row]";
    expect(rowWordsAt(row.querySelector("code"), rows)).toBe(words);
    expect(rowWordsAt(row.querySelector("td"), rows)).toBe(words);
    expect(rowWordsAt(row.querySelector("a"), rows)).toBeNull();
  } finally {
    row.remove();
  }
});

/** A turn of the mutation observers, which the hold reads the row's commits at. */
const observed = () => new Promise<void>((resolve) => setTimeout(resolve, 0));

/** A row of the outline as `NodeRow.tsx` draws it: its card, and in it its words. */
function outlineRow(): {
  readonly card: HTMLElement;
  readonly row: HTMLElement;
  readonly words: HTMLElement;
} {
  const row = document.createElement("div");
  row.setAttribute("data-node-row", "");
  row.innerHTML =
    '<div data-node-card="" style="color: red"><div data-node-words=""><p id="w">The pressed words.</p></div></div>';
  document.body.append(row);
  const card = row.querySelector<HTMLElement>("[data-node-card]");
  const words = row.querySelector<HTMLElement>("[data-node-words]");
  if (card === null || words === null) throw new Error("the row draws no card or no words");
  return { card, row, words };
}

/** The copy the hold draws in `row`: the element after the row's card, which the card stands
 *  before. */
function copyIn(row: HTMLElement): Element | undefined {
  return row.children[1];
}

// R10: from the press until the editor has drawn the node's block, the row stays drawn as it
// stood: a copy of its card, which nothing reaches and which holds no id of the card's, stands
// where the card stood, and the card is drawn unseen over it, as the row's editor box, while the
// commit draws the host for the editor in the words' place. The copy goes, and the card's own
// style comes back, once the editor draws the node's block.
test("a row is drawn as it stood until its editor draws the node's block", async () => {
  const { card, row, words } = outlineRow();
  try {
    holdDrawnWords(row, "r1");
    const copy = copyIn(row);
    expect(copy?.textContent).toBe("The pressed words.");
    expect(copy instanceof HTMLElement && copy.inert).toBe(true);
    expect(copy?.getAttribute("aria-hidden")).toBe("true");
    expect(copy?.querySelector("[id]")).toBeNull();
    expect(row.querySelector("[data-node-words]"), "the row's own words are not found first").toBe(
      words
    );
    expect(card.style.opacity).toBe("0");
    expect(card.style.position).toBe("absolute");
    expect(card.hasAttribute("data-editor-box")).toBe(true);
    // The commit that opens the editing, and an editor that has drawn another block.
    const host = document.createElement("div");
    words.replaceChildren(host);
    await observed();
    host.innerHTML = '<div contenteditable="true"><p data-block-id="r0">Above.</p></div>';
    await observed();
    expect(copyIn(row), "the copy went before the node's block was drawn").toBe(copy);
    host
      .querySelector("[contenteditable]")
      ?.insertAdjacentHTML("beforeend", '<p data-block-id="r1">The pressed words.</p>');
    await observed();
    expect(copyIn(row), "the copy stayed after the node's block was drawn").toBeUndefined();
    expect(card.style.cssText).toBe("color: red;");
    expect(card.hasAttribute("data-editor-box")).toBe(false);
  } finally {
    row.remove();
  }
});

// The copy goes too where the editor never draws the node's block: the editing ends - Escape, a
// press on another row, a room that refuses - and the row takes down the host it drew for the
// editor and draws its words again.
test("a row's copy goes as its editing ends before the editor has drawn", async () => {
  const { card, row, words } = outlineRow();
  try {
    holdDrawnWords(row, "r1");
    const host = document.createElement("div");
    words.replaceChildren(host);
    await observed();
    expect(copyIn(row)).toBeDefined();
    words.innerHTML = "<p>The pressed words.</p>";
    await observed();
    expect(copyIn(row), "the copy stayed after the editing ended").toBeUndefined();
    expect(row.textContent).toBe("The pressed words.");
    expect(card.style.cssText).toBe("color: red;");
  } finally {
    row.remove();
  }
});

// A row of the Spec view that the commit draws the host in place of: the words are held, and then
// the host in their place, which goes as the editing ends.
test("a row whose words the commit takes down holds the host drawn in their place", async () => {
  const row = document.createElement("div");
  row.innerHTML = '<div><div data-node-words=""><p>Kept words.</p></div><p>Report.</p></div>';
  document.body.append(row);
  try {
    const column = row.firstElementChild;
    const words = row.querySelector("[data-node-words]");
    if (column === null || words === null) throw new Error("the row draws no words");
    holdDrawnWords(row, "r1");
    const host = document.createElement("div");
    words.replaceWith(host);
    await observed();
    expect(host.style.opacity).toBe("0");
    expect(host.hasAttribute("data-editor-box")).toBe(true);
    expect(column.textContent).toBe("Kept words.Report.");
    host.remove();
    await observed();
    expect(column.textContent).toBe("Report.");
  } finally {
    row.remove();
  }
});
