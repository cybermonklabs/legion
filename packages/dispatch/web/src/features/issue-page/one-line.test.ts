import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import type { Actor, Agent } from "../../api/types";
import { POST_MARK_WORDS, type PostDeletion } from "../refs/post-marks";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { drawnLine, firstLineOf } from "./first-line";
import {
  headingLineCut,
  type LineNames,
  type OneLineBox,
  oneLineCut,
  referenceStandIns,
  statedLine,
  statedLineCut,
  useIssueNames,
  widestLead,
} from "./one-line";
import { NODE_TYPE_NAMES } from "./page-words";
import { lineNamesOf, Publisher, publishedNames } from "./projection-fixture";

/** A face that draws every character 7 px wide, so each budget below is a sum a reader can
 *  check by hand. */
const widthOf = (text: string) => text.length * 7;

/** The line a row `room` px wide draws of `text`, with nothing beside it. */
function alone(text: string, room: number) {
  return oneLineCut({ after: 0, before: 0, room, text, widthOf });
}

/** What a page on the issue `KEY-1` that published `named` names a plain line's references by
 *  (`lineNamesOf`). */
const published = (named?: Parameters<typeof lineNamesOf>[1]) => lineNamesOf("KEY-1", named);

/**
 * R1, R14: a Contents entry draws its node's first line on one line, at every width the pane is
 * drawn at. The cut is made in pixels, against the room the entry's own box leaves the line, so
 * the ellipsis is part of what has to fit.
 */
test("a one-line row cuts its first line at a word to the pixels it has", () => {
  // Short enough: the whole line, and no ellipsis, since nothing was cut.
  expect(alone("Short enough.", 200)).toEqual({
    cut: false,
    line: "Short enough.",
    sentence: true,
  });

  // A sentence that ends inside the room ends the line, as it does on a row that wraps, and
  // says the text carries on.
  expect(alone("One sentence. And another.", 200)).toEqual({
    cut: true,
    line: "One sentence.",
    sentence: true,
  });

  // A whole sentence is drawn with no ellipsis after its own mark (`drawnLine`), so none is
  // counted: the sentence fits a room its 13 characters fill, where its ellipsis would not.
  expect(alone("One sentence. And another.", 13 * 7 + 1).line).toBe("One sentence.");

  // Longer than the room: the line ends at the last word end whose run and ellipsis fit, so the
  // stored text carries on at a word break. 169 px less the pixel kept for rounding is 24
  // characters: "The page draws the" and its ellipsis are 19, "The page draws the whole" and
  // its are 25.
  const long = "The page draws the whole issue in one reading, with nothing lost.";
  const cut = alone(long, 169);
  expect(cut).toEqual({ cut: true, line: "The page draws the", sentence: false });
  expect(long.charAt(cut.line.length)).toBe(" ");

  // The ellipsis is counted: a run that fits only without it is one word too long.
  expect(alone(long, 8 * 7 + 1).line).toBe("The");
  expect(alone(long, 9 * 7 + 1).line).toBe("The page");

  // An empty text draws an empty line.
  expect(alone("", 100)).toEqual({ cut: false, line: "", sentence: false });
});

/**
 * The architect's ruling 4 (INFRA-6968): an entry is one line at every width. The parts beside
 * the line take from it, what stands before it (`before`) and after it (`after`), and the line is
 * cut to what they leave it, on its own line still: where they leave it no word, it is cut at the
 * room's end, and where they leave it no character, it is its ellipsis alone.
 */
test("a one-line row's first line stays on its one line however little room its parts leave", () => {
  const long = "Does the fold open to the frontier on a phone too?";
  // 300 px, 200 before and 60 after: 39 px beside them, the pixel for rounding kept, and
  // "Does…" is 35.
  expect(oneLineCut({ after: 60, before: 200, room: 300, text: long, widthOf })).toEqual({
    cut: true,
    line: "Does",
    sentence: false,
  });
  // 220 before leaves 19 px, two characters: no word end fits, so the line is cut at the room's
  // end, "D…".
  expect(oneLineCut({ after: 60, before: 220, room: 300, text: long, widthOf })).toEqual({
    cut: true,
    line: "D",
    sentence: false,
  });
  // Parts as wide as the row leave it its ellipsis alone.
  expect(oneLineCut({ after: 0, before: 400, room: 400, text: long, widthOf })).toEqual({
    cut: true,
    line: "",
    sentence: false,
  });
});

/**
 * The architect's ruling 4 (INFRA-6968): the cut falls at a word end as `Intl.Segmenter`'s word
 * granularity gives it (UAX #29), so a first word that holds word ends is cut between them, as
 * "theorem-labs/agent-infra#4693 adds…" is cut "theorem-labs/agent-…"; a first word that holds
 * none - a commit hash, which UAX #29 reads as one word of letters and digits - is cut at the
 * room's end, with "…".
 */
test("a first word wider than the room is cut at a word end inside it, else at the room's end", () => {
  // 141 px less the pixel for rounding is 20 characters: "theorem-labs/agent-" and its
  // ellipsis.
  expect(alone("theorem-labs/agent-infra#4693 adds a cut at a word.", 141)).toEqual({
    cut: true,
    line: "theorem-labs/agent-",
    sentence: false,
  });
  // 101 px is 14 characters: 13 of the hash and the ellipsis.
  expect(alone("3f1c9a7be2d84f6a0c5b1e9d7a2f4c8b6e0d3a91 is the commit.", 101)).toEqual({
    cut: true,
    line: "3f1c9a7be2d84",
    sentence: false,
  });
  // A path's slashes and dots are word ends too.
  const path = `${"a".repeat(60)}/b.ts and the words after it.`;
  expect(oneLineCut({ after: 0, before: 100, room: 200, text: path, widthOf }).line).toBe(
    "a".repeat(13)
  );
  expect(oneLineCut({ after: 0, before: 0, room: 500, text: path, widthOf }).line).toBe(
    `${"a".repeat(60)}/b.ts and`
  );
});

/**
 * The preview at 76aa3845: a cut at a word end that leaves an opening bracket or a separator as
 * its last character drops it before the ellipsis, since it opens or joins what the cut took
 * away. Each room below holds the run with the mark and its ellipsis, one pixel kept for rounding;
 * the line ends at the word before the mark instead.
 */
test("a cut leaves no opening bracket and no separator hanging before its ellipsis", () => {
  expect(
    alone("cybermonklabs/legion#4034 (this issue's own words) carries on.", 28 * 7 + 1)
  ).toEqual({ cut: true, line: "cybermonklabs/legion#4034", sentence: false });
  expect(alone("One step of theorem-labs/agent-infra#4693 is done.", 38 * 7 + 1).line).toBe(
    "One step of theorem-labs/agent-infra"
  );
  expect(alone("Four Dispatch tests in cybermonklabs/legion fail.", 38 * 7 + 1).line).toBe(
    "Four Dispatch tests in cybermonklabs"
  );
  // A hyphen ends a part of a word, and stays.
  expect(alone("theorem-labs/agent-infra#4693 adds a cut at a word.", 141).line).toBe(
    "theorem-labs/agent-"
  );
  // A comma and a semicolon part a word from what follows it: each goes with the space before
  // the next word, "Sami,…" and "Keep the page;…" in rooms that hold them.
  expect(alone("Sami, may the work go on now?", 6 * 7 + 1).line).toBe("Sami");
  expect(alone("Keep the page; drop the old one.", 15 * 7 + 1).line).toBe("Keep the page");
  // A straight quote that starts a word opens it, and goes; one that ends a word closes it, and
  // stays: 'Press the "…' and 'Press "Ready"…' fit their rooms.
  expect(alone('Press the "Ready" control on the card.', 11 * 7 + 1).line).toBe("Press the");
  expect(alone('Press "Ready" now and then again.', 14 * 7 + 1).line).toBe('Press "Ready"');
});

/** The line a one-line entry `room` px wide draws of `text`, as a Contents entry draws it
 *  (`IssueContents.tsx`): cut with each reference stood in for, measured and drawn with each
 *  named. */
function entryLine(text: string, room: number, names: LineNames): string {
  const references = referenceStandIns(names);
  const cut = oneLineCut({
    after: 0,
    before: 0,
    room,
    text: references.standIn(text),
    widthOf: (line) => widthOf(references.named(line)),
  });
  return references.named(drawnLine(cut));
}

/**
 * The preview's third use at dae86557 (its item 12): a cut stood the marks a reference's name
 * ends a word with in its token, so a cut after that word left the mark before the ellipsis -
 * "Sami, may the INFRA-2639 model-gateway/…", "…ask INFRA-481 ·…" and "May INFRA-5707 Press
 * part of INFRA-1196:…". Each room below holds the run with the mark and its ellipsis, one pixel
 * kept for rounding; the line ends at the word before the mark, with the space before it. A plain
 * line writes an issue by its key alone (`plainReferenceWords`), so the names that end a word
 * with a mark are a block's, whose chip names it by its first words, and a post's citation.
 */
test("a cut leaves no mark that ends a word of a name hanging before its ellipsis", () => {
  const names = published({
    names: new Map([
      ["dispatch://KEY-7/spec#b-gateway", "model-gateway/ joins the tailnet"],
      ["dispatch://KEY-4/ask/ask-1", "KEY-4 · question by Legion architect"],
      ["dispatch://KEY-5/spec#b-press", "Press part of KEY-1: a phase"],
    ]),
  });
  // "Sami, may the model-gateway/…" is 29 characters.
  expect(entryLine("Sami, may the dispatch://KEY-7/spec#b-gateway go on?", 29 * 7 + 1, names)).toBe(
    "Sami, may the model-gateway…"
  );
  // "Sami, a correction to my ask KEY-4 ·…" is 37.
  expect(
    entryLine("Sami, a correction to my ask dispatch://KEY-4/ask/ask-1 holds.", 37 * 7 + 1, names)
  ).toBe("Sami, a correction to my ask KEY-4…");
  // "May Press part of KEY-1:…" is 25.
  expect(entryLine("May dispatch://KEY-5/spec#b-press go first?", 25 * 7 + 1, names)).toBe(
    "May Press part of KEY-1…"
  );
  // A wider room cuts after the words that follow each mark, with the mark drawn inside.
  expect(entryLine("Sami, may the dispatch://KEY-7/spec#b-gateway go on?", 35 * 7 + 1, names)).toBe(
    "Sami, may the model-gateway/ joins…"
  );
});

/**
 * The preview's third use at dae86557: a first line that ends on a mark of its own text - its
 * first block's end, or the 100-character limit's cut at a word - draws it at every width where
 * the whole line fits, since its text ends there and no width cut it.
 */
test("a first line that ends on a mark of its own keeps it", () => {
  expect(alone("Please approve the root job of this run:", 400)).toEqual({
    cut: false,
    line: "Please approve the root job of this run:",
    sentence: false,
  });
  // 80 characters, then "or by an identifier:", which ends at the 100th, with a space after it.
  const limited = `${"word ".repeat(16)}or by an identifier: then the words after it carry on.`;
  expect(alone(limited, 1000)).toEqual({
    cut: true,
    line: `${"word ".repeat(16)}or by an identifier:`,
    sentence: false,
  });
  // A reference's name that ends the line keeps its mark too: a block's, by its first words.
  expect(
    entryLine(
      "Ask dispatch://KEY-5/spec#b-run",
      400,
      published({ names: new Map([["dispatch://KEY-5/spec#b-run", "The run waits on:"]]) })
    )
  ).toBe("Ask The run waits on:");
});

/** A heading's box `width` px wide, in a face that draws every character 7 px wide at every size
 *  and weight. */
function headingBox(width: number): OneLineBox {
  return { family: "test", rem: 16, width, widthOf };
}

/**
 * Design part 5: a heading line's counts give way first where they do not fit beside the whole
 * of what it names, and what it names is cut last; no heading repeats the Filter's words (the
 * architect's ruling 8). The name is 434 px, the counts 244 px with the 6 px before them, and the
 * number 13 px with its gap.
 */
test("a heading's counts give way, and what it names is cut last", () => {
  const name = "R1. The body of the page is the conversation the reader reads.";
  const heading = (width: number) =>
    headingLineCut({
      box: headingBox(width),
      lead: "1",
      lineNames: published(),
      marked: false,
      padding: 8,
      pageWords: false,
      parts: ["1 cannot tell · 17 in child issues"],
      words: name,
    });
  // 800 px holds the whole name beside its counts.
  expect(heading(800)).toEqual({ after: true, line: name });
  // 500 px holds the whole name alone: the counts give way and the name stands whole.
  expect(heading(500)).toEqual({ after: false, line: name });
  // 300 px holds it neither way: the name is cut at a word, alone on the line.
  expect(heading(300)).toEqual({ after: false, line: "R1. The body of the page is the…" });
});

/**
 * The architect's rulings 2 and 3: on a line that says a state, the number and the parts stand
 * whole before the first line, which takes the room left and keeps at least a third of the
 * line's room; where the parts do not fit beside that third, they give way one at a time from the
 * end, so the first stays longest. Here the number takes 13 px, the parts 61, 61 and 100 px with
 * what parts each from the one before, and the ellipsis after the last drawn 13 px.
 */
test("a line that says a state keeps its parts whole and a third of its room for its first line", () => {
  const name = "R1. The body of the page is the conversation the reader reads.";
  const stated = (room: number, text = name) =>
    statedLineCut({ before: 13, more: 13, parts: [61, 61, 100], room, text, widthOf });
  // 600 px: every part stands, and the first line takes the 364 px left, cut at a word.
  expect(stated(600)).toEqual({
    cut: {
      cut: true,
      line: "R1. The body of the page is the conversation the",
      sentence: false,
    },
    parts: 3,
  });
  // 300 px: the last part gives way, which leaves the first line its third and more, 151 px.
  expect(stated(300)).toEqual({
    cut: { cut: true, line: "R1. The body of the", sentence: false },
    parts: 2,
  });
  // 200 px: two give way, and the first stays.
  expect(stated(200).parts).toBe(1);
  // A first line narrower than a third of the room keeps its own width alone: 70 px of 306.
  expect(stated(306, "R5. Short.")).toEqual({
    cut: { cut: false, line: "R5. Short.", sentence: true },
    parts: 3,
  });
});

/**
 * The architect's rulings 2 and 3, row A27: the first line keeps at least a third of the line as
 * a reader sees it, its padding counted. On INFRA-1196 at 1440 px an index line is 332 px wide
 * with 20 px of padding, so its parts and words share 312, and a third of those 312 px left
 * "R3. A…" 105.8 px: 31.9 % of the line. Here the line is 380 px wide, 20 px of it padding, so
 * the parts and words share 360 px; the number takes 13 px, the parts 61, 61 and 100 px, and the
 * ellipsis 13 px.
 */
test("a line that says a state keeps a third of the whole line for its first line, its padding counted", () => {
  const name = "R1. The body of the page is the conversation the reader reads.";
  const stated = (whole?: number) =>
    statedLineCut({
      before: 13,
      more: 13,
      parts: [61, 61, 100],
      room: 360,
      text: name,
      ...(whole === undefined ? {} : { whole }),
      widthOf,
    });
  // A third of the 360 px room is 120 px: the three parts stand and leave the first line 124 px,
  // 32.6 % of the 380 px line.
  expect(stated().parts).toBe(3);
  // A third of the 380 px line is 126.7 px, which the three parts do not leave: the last gives way.
  expect(stated(380).parts).toBe(2);
  // At every width the first line's room, what the line leaves it beside the parts that stand
  // (their gaps and the ellipsis included), is a third of the line's whole width, unless no part
  // stands.
  for (let room = 120; room <= 700; room += 10) {
    const whole = room + 20;
    const { parts: drawn } = statedLineCut({
      before: 13,
      more: 13,
      parts: [61, 61, 100],
      room,
      text: name,
      whole,
      widthOf,
    });
    const beside =
      13 +
      [61, 61, 100].slice(0, drawn).reduce((sum, part) => sum + part, 0) +
      (drawn < 3 ? 13 : 0);
    const kept = room - beside;
    const third = Math.min(whole / 3, widthOf(drawnLine(firstLineOf(name))));
    expect(
      drawn === 0 || kept >= third,
      `a ${whole} px line keeps ${kept} px for its first line beside ${drawn} parts`
    ).toBe(true);
  }
});

/**
 * Design part 3.2, rule 6 (row A27): every first line of Spec's index starts at one x, so each
 * number stands in a box as wide as the index's widest as it is drawn. The page's face draws its
 * figures at widths of their own, and a box as wide as the first two-digit number left R20 to
 * R44 2 to 4 px right of R1 to R19 on the preview. Here "1" is 4 px, "4" 9 px and every other
 * figure 8 px.
 */
test("a list's numbers stand in boxes as wide as its widest number as drawn, not its longest", () => {
  const figures: OneLineBox = {
    family: "test",
    rem: 16,
    width: 400,
    widthOf: (text) =>
      [...text].reduce(
        (sum, character) => sum + (character === "1" ? 4 : character === "4" ? 9 : 8),
        0
      ),
  };
  const leads = ["1", "9", "10", "19", "20", "44"];
  const widest = widestLead(figures, leads);
  expect(widest, "the widest number is read by its length").toBe("44");
  const boxes = leads.map(
    (lead) =>
      statedLine({
        box: figures,
        lead,
        ...(widest === undefined ? {} : { leastLead: widest }),
        lineNames: published(),
        padding: 0,
        pageWords: false,
        parts: [{ least: "No check", words: "Met" }],
        words: "R1. The body of the page.",
      }).least
  );
  expect(new Set(boxes.map((box) => JSON.stringify(box))).size, "two numbers' boxes differ").toBe(
    1
  );
  expect(widestLead(undefined, leads), "a list with no box measured a number").toBeUndefined();
});

/**
 * The tester's F20: a plain line the page draws is no link, so it names each reference in plain
 * words, as the node's row in the outline names it - a block as its chip names it, an issue by
 * its key alone, and a whole document by the page's word for one - and drops a typed block's source
 * line, which is markup and no word of the text. No address, block id or fence is left.
 */
test("a plain line names each reference and drops a typed block's source line", () => {
  const block = "dispatch://KEY-1/spec#b-r1";
  const text = [
    ":::requirement{#r1}",
    `The page cites ${block}, dispatch://KEY-1 and dispatch://KEY-1/artifact/notes.`,
  ].join("\n");
  const references = referenceStandIns(
    published({
      lines: new Map([[block, "the whole issue"]]),
      names: new Map([["dispatch://KEY-1", "The first issue"]]),
    })
  );
  const line = references.named(references.standIn(text));
  expect(line).toBe(`The page cites the whole issue, KEY-1 and ${NODE_TYPE_NAMES.document}.`);
  for (const mark of [":::", "#b-", "dispatch://"]) {
    expect(line).not.toContain(mark);
  }
});

// A plain line holds no markup, so it writes an issue the page published a name for by its key
// alone, with no status mark and no title, where the node's row in the outline draws the mark
// before the key (`rowReferenceWords`): by its own address, a tab of its page, which reads as the
// issue, and a bare key alike. One the page published no name for - it has not answered, or is
// gone - reads as the words its author wrote, as the row draws it.
test("a plain line writes a named issue by its key alone, with no title, and an unnamed one as written", () => {
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-7", "The new issue page"]]) })
  );
  const line = references.named(
    references.standIn(
      "See dispatch://KEY-7, dispatch://KEY-7/plan, KEY-7 and dispatch://KEY-9 first."
    )
  );
  expect(line).toBe("See KEY-7, KEY-7, KEY-7 and dispatch://KEY-9 first.");
  expect(line, "the line writes the issue's title").not.toContain("The new issue page");
});

// R8: a reference the page published no name for - another issue's comment it has not answered
// for, or answered is gone - reads as the words its author wrote, as the row draws it, and never
// as its short form ("OTHER-1 comment"), which names no one comment.
test("a reference the page published no name for reads as written, never as its short form", () => {
  const gone = "dispatch://OTHER-1/comment/0f8e2c3a-6b1d-4e5f-9a7c-2d3e4f5a6b7c";
  const references = referenceStandIns(published());
  const line = references.named(
    drawnLine(firstLineOf(references.standIn(`It follows ${gone} closely. Then more.`)))
  );
  expect(line).toBe(`It follows ${gone} closely.`);
  expect(line).not.toContain("OTHER-1 comment");
});

// A bare key is a reference where the page named an issue for it (`knownIssueKeys`), as the row
// links one, and reads as its key alone; a key the page named nothing for is the words it is.
test("a bare key the page named an issue for reads as its key alone", () => {
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-7", "The new issue page"]]) })
  );
  expect(references.named(references.standIn("Ask KEY-7 first, not KEY-9."))).toBe(
    "Ask KEY-7 first, not KEY-9."
  );
});

// A block reads as its chip names it in the row (`chipName`): its line, cut at a word to a chip's
// 32 characters with its ellipsis.
test("a plain line names a block as its chip names it", () => {
  const block = "dispatch://KEY-1/spec#b-r3";
  const references = referenceStandIns(
    published({ lines: new Map([[block, "Every address in a node's words is drawn by its name"]]) })
  );
  expect(references.named(references.standIn(`Keep ${block} as it is.`))).toBe(
    "Keep Every address in a node's words… as it is."
  );
});

// R1: a plain line writes no issue's title, so a title however long takes none of `firstLineOf`'s
// 100 characters: the line is its author's sentence whole, with the key alone in the reference's
// place, where the key and this title would pass the limit inside the title.
test("a long title takes no part in a plain line, which keeps its sentence whole", () => {
  const title = `The new issue page ${"draws a line ".repeat(8)}whole`;
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-7", title]]) })
  );
  const line = references.named(
    drawnLine(firstLineOf(references.standIn("Read dispatch://KEY-7 before the rest.")))
  );
  expect(line).toBe("Read KEY-7 before the rest.");
  expect(line, "the line is cut").not.toContain("…");
});

/**
 * The tester's F20 on a line the page cuts: a reference is named only after the cut, so its
 * name's marks take no part in it. A statement's name opens with its label ("R2."), which read as
 * a sentence end would end the line inside the name; the limit falls at a space and never inside
 * a word of the name; and a reference counts against `firstLineOf`'s 100 characters as its
 * name's characters, which are what the line draws, not its address's.
 */
test("a line is cut with each reference still unnamed, and each is named after the cut", () => {
  const block = "dispatch://KEY-1/spec#b-r2";
  const names = published({
    lines: new Map([[block, "R2. Every address"]]),
    names: new Map([
      ["dispatch://KEY-2", "Two"],
      ["dispatch://KEY-3", "Three"],
    ]),
  });
  const lineOf = (text: string) => {
    const references = referenceStandIns(names);
    return references.named(drawnLine(firstLineOf(references.standIn(text))));
  };

  // The name's label ends no sentence: the line ends where its author's sentence does.
  expect(lineOf(`Keep ${block} and dispatch://KEY-2 whole. Then more.`)).toBe(
    "Keep R2. Every address and KEY-2 whole."
  );
  // 73 characters, the name's 17 and " says." are 96, so the sentence is the line; its address's
  // 26 characters would make it 105, and cut it inside the sentence.
  const before = `${"word ".repeat(14)}as `;
  expect(lineOf(`${before}${block} says. Then more.`)).toBe(`${before}R2. Every address says.`);
  // 88 characters and the name pass the limit inside the name. Each word of a name is its own
  // token, so the limit cuts at the last of the name's own spaces inside it, after "Every", and
  // never inside a word: the line keeps the words of the name that fit, with its ellipsis, rather
  // than end before the whole name.
  const long = `${"word ".repeat(17)}as`;
  expect(lineOf(`${long} ${block} says, and more words follow.`)).toBe(`${long} R2. Every…`);

  // One holder stands in for the references of several texts, each by tokens of its own.
  const references = referenceStandIns(names);
  const first = references.standIn(`See ${block}.`);
  const second = references.standIn("Ask dispatch://KEY-3 first.");
  expect(references.named(`${first} ${second}`)).toBe("See R2. Every address. Ask KEY-3 first.");
});

// R1 and R5: a plain line draws its author's words as they wrote them, with each reference named.
// A reference stands in by a private-use character while the line is cut, and a text may hold
// that character of its own: an icon a reader pasted from a terminal or an icon font is one
// (U+E000 to U+F8FF). Found by the tester on a running build at 0058727e, where a comment that
// read "<U+E000> dispatch://ACME-7 then" drew its Contents entry as "ACME-7 ACME-7…":
// the author's own character was drawn as the reference's name.
test("a private-use character the author wrote is drawn as written, never as a reference's name", () => {
  const references = referenceStandIns(
    published({ names: new Map([["dispatch://KEY-2", "Two"]]) })
  );
  const text = "\ue000 marks dispatch://KEY-2 here, and \ue001 is the next icon.";
  expect(references.named(references.standIn(text))).toBe(
    "\ue000 marks KEY-2 here, and \ue001 is the next icon."
  );
});

// R1 and R3: a line cut inside its sentence draws one ellipsis. A name the page gives a statement
// is cut by `chipWords` and so can end with its own ellipsis, and a cut that falls at the space
// right after the name drew a second one. Found by the tester on a running build at
// 0058727e, where a comment that read "Does it hold, as dispatch://ACME-1/spec#b-r-home
// says? I think so." drew its entry in the Outline sheet as "Does it hold, as R5. A spec node
// shows the……".
test("a line cut right after a name that ends with an ellipsis draws one ellipsis", () => {
  const block = "dispatch://KEY-1/spec#b-r2";
  const references = referenceStandIns(
    published({ lines: new Map([[block, "R2. Every address…"]]) })
  );
  // 78 characters, then the name's 18: the space after it is the last one inside the limit.
  const before = `${"word ".repeat(15)}as `;
  const text = `${before}${block} says the rest of it, and more words follow on.`;
  const line = references.named(drawnLine(firstLineOf(references.standIn(text))));
  expect(line.startsWith(`${before}R2. Every address`), `the line is ${line}`).toBe(true);
  expect(line, "the line draws two ellipses").not.toContain("……");
});

// R1: a line cut inside its sentence draws its ellipsis whatever its last character, so a cut
// right after a name that ends with a full stop - the last word of a sentence the name quotes -
// still says the author's sentence carries on. Only a name that ends with an ellipsis of its own
// draws no second one.
test("a line cut right after a name that ends with a full stop still draws its ellipsis", () => {
  const block = "dispatch://KEY-1/spec#b-r2";
  const references = referenceStandIns(
    published({ lines: new Map([[block, "R2. Every address."]]) })
  );
  // 78 characters, then the name's 18: the space after it is the last one inside the limit.
  const before = `${"word ".repeat(15)}as `;
  const text = `${before}${block} says the rest of it, and more words follow on.`;
  expect(references.named(drawnLine(firstLineOf(references.standIn(text))))).toBe(
    `${before}R2. Every address.…`
  );
});

// R1 and R3: a run cut at a word inside the line is measured as it is drawn. Where the author's
// own ellipsis ends it, it is drawn with no second, so it fits the pixels it takes with one:
// "Hold on, wait…" is 14 characters, 98 px, inside the 99 px a 100 px row leaves it, where
// "Hold on, wait……" would be 105 px and the line would end a word sooner.
test("a run that ends with the author's own ellipsis is measured with that one alone", () => {
  expect(alone("Hold on, wait… then the rest of the line runs on and on.", 100)).toEqual({
    cut: true,
    line: "Hold on, wait…",
    sentence: false,
  });
});

/** One session the agent registry lists as live under `title`, which the listener last heard at
 *  `lastSeen`, as `GET /api/v1/agents` lists it. */
function listed(sessionId: string, title: string, lastSeen: number): Agent {
  return {
    capabilities: [],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: lastSeen,
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title,
  };
}

// A plain line's names are read once for every Contents entry, every sentence of the summary
// and every group of the Spec view, and each is built again where they change. The page's rule
// for an author is made anew at every poll of the agent registry, while a plain line reads it
// only for a post's author, which its citation names, and the actor of a deleted post
// (`rowReferenceNames`), so a poll that names every such actor as the last one did - a live agent
// heard again, nothing renamed - hands on the same names, and one that renames such an actor
// hands on new names, which name it anew.
test("a plain line's names are kept while a registry poll names the deleted posts' actors alike", () => {
  const writer = "writer-session";
  const helper = "helper-session";
  const comment = "dispatch://KEY-1/comment/c-deleted";
  const by: Actor = { id: writer, kind: "session" };
  const deleted = new Map<string, PostDeletion>([[comment, { at: "2026-11-05T10:00:00Z", by }]]);
  // The page publishes the deleted comment with its author and its delete, as its batched read
  // does.
  const cited = new Map([[comment, { author: { id: helper, kind: "session" } }]]);
  const published = publishedNames(new Map([[comment, ""]]), { cited, deleted });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["agents"], [listed(writer, "Planner", 1), listed(helper, "Helper", 1)]);
  const names = renderHook(() => useIssueNames("KEY-1"), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(
        QueryClientProvider,
        { client },
        createElement(
          ReferenceNamesProvider,
          null,
          createElement(Publisher, { published }),
          children
        )
      ),
  });
  const line = (lineNames: LineNames): string => {
    const references = referenceStandIns(lineNames);
    return references.named(references.standIn(`See ${comment}.`));
  };
  try {
    const first = names.result.current;
    expect(line(first)).toBe(
      `See KEY-1 · comment by Helper · ${POST_MARK_WORDS.deleted_by} Planner.`
    );
    // A poll that answers the registry anew: the helper, still live, was heard again.
    act(() => {
      client.setQueryData(["agents"], [listed(writer, "Planner", 1), listed(helper, "Helper", 2)]);
    });
    expect(names.result.current).toBe(first);
    // A poll that renames the deleted comment's actor.
    act(() => {
      client.setQueryData(["agents"], [listed(writer, "Reviewer", 1), listed(helper, "Helper", 2)]);
    });
    expect(names.result.current).not.toBe(first);
    expect(line(names.result.current)).toBe(
      `See KEY-1 · comment by Helper · ${POST_MARK_WORDS.deleted_by} Reviewer.`
    );
  } finally {
    names.unmount();
  }
});
