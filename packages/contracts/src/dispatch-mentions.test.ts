import { expect, test } from "bun:test";
import { MENTION_SIGN, mentionName } from "./dispatch-mention-sign";
import {
  type BlockInlinePiece,
  blockReferenceCandidates,
  HARD_BREAK_PIECE,
  isMentionWords,
  mentionDrawn,
  referenceReading,
  type ScannedReference,
  type WordsFormatting,
  wordsFormatting,
  wordsPieceUnder,
} from "./dispatch-mentions";

const AGENT = "dispatch://agent/s1";

test("an address on its own and a link whose words are its address read as the name", () => {
  expect(referenceReading({ address: AGENT, party: true })).toBe("name");
  expect(referenceReading({ address: AGENT, party: true, words: AGENT })).toBe("name");
  // A Markdown autolink of a bare `www.` address gives its link an `http://` destination.
  const page = "http://www.dispatch.test/issues/CORE-1";
  expect(
    referenceReading({ address: page, party: false, words: "www.dispatch.test/issues/CORE-1" })
  ).toBe("name");
  expect(referenceReading({ address: page, party: false, words: "the issue" })).toBe("words");
});

test("a party's link whose words open with the mention sign is a mention", () => {
  expect(referenceReading({ address: AGENT, party: true, words: "@Old name" })).toBe("mention");
  expect(referenceReading({ address: AGENT, party: true, words: "Old name" })).toBe("words");
  expect(referenceReading({ address: AGENT, party: true, words: " @Old name" })).toBe("words");
  expect(referenceReading({ address: "dispatch://CORE-1", party: false, words: "@the fix" })).toBe(
    "words"
  );
});

/** A mark of Proof's schema, as far as `wordsPieceUnder` reads one. */
function mark(name: string): { type: { name: string; spec: { code?: boolean } } } {
  return { type: { name, spec: name === "inlineCode" ? { code: true } : {} } };
}

function mentionReads(formatting: WordsFormatting): string {
  return referenceReading({
    address: AGENT,
    party: true,
    words: "@x",
    wordsFormatting: formatting,
  });
}

// The formatting rule's first case: a code span's `@` is the code's characters, never a sign
// its writer wrote, so code anywhere in the words keeps them.
test("code anywhere in a link's words keeps the words", () => {
  const code = wordsPieceUnder([mark("inlineCode"), mark("link")]);
  const plain = wordsPieceUnder([mark("link")]);
  expect(wordsFormatting([code])).toBe("code");
  expect(wordsFormatting([code, plain])).toBe("mixed");
  expect(isMentionWords("@x", "code")).toBe(false);
  expect(mentionReads("code")).toBe("words");
  expect(mentionReads("mixed")).toBe("words");
  expect(
    referenceReading({ address: AGENT, party: true, words: AGENT, wordsFormatting: "code" })
  ).toBe("name");
});

// Its second case: in the parsed document `[**@x**](…)` and `**[@x](…)**` are one text, so a
// mark over all of the words is formatting around the link, and the link is still a mention. A
// mark that is no formatting of the author's - a comment's anchor, a search hit - changes
// nothing.
test("formatting over all of a link's words is still a mention", () => {
  const bold = wordsPieceUnder([mark("strong"), mark("link")]);
  const commented = wordsPieceUnder([mark("strong"), mark("link"), mark("proofComment")]);
  const marked = wordsPieceUnder([mark("strong"), mark("link"), mark("searchHighlight")]);
  expect(wordsFormatting([bold])).toBe("plain");
  expect(wordsFormatting([bold, commented, marked])).toBe("plain");
  expect(isMentionWords("@x")).toBe(true);
  expect(mentionReads("plain")).toBe("mention");
});

test("formatting over some of a link's words makes them the author's words", () => {
  const bold = wordsPieceUnder([mark("strong"), mark("link")]);
  const plain = wordsPieceUnder([mark("link")]);
  const struck = wordsPieceUnder([mark("link"), mark("strike_through")]);
  expect(wordsFormatting([plain, bold])).toBe("mixed");
  expect(wordsFormatting([bold, struck])).toBe("mixed");
  expect(mentionReads("mixed")).toBe("words");
  expect(
    referenceReading({ address: AGENT, party: true, words: AGENT, wordsFormatting: "mixed" })
  ).toBe("words");
});

test("a hard break among a link's words makes them the author's words", () => {
  const plain = wordsPieceUnder([mark("link")]);
  const bold = wordsPieceUnder([mark("strong"), mark("link")]);
  expect(wordsFormatting([plain, HARD_BREAK_PIECE, plain])).toBe("mixed");
  expect(wordsFormatting([bold, HARD_BREAK_PIECE, bold])).toBe("mixed");
  expect(wordsFormatting([plain, plain])).toBe("plain");
});

test("a mention draws the sign and the name", () => {
  expect(MENTION_SIGN).toBe("@");
  expect(mentionName("Planner now")).toBe("@Planner now");
});

// A party that exists with no name of its own reads as the sign and its short form, so the
// words its writer chose never pass for a current name; one that has not answered keeps them.
test("a mention draws the party's name, its short form where it has none, and nothing unanswered", () => {
  expect(mentionDrawn({ known: false, title: "Planner now" }, "agent/s1")).toBe("@Planner now");
  expect(mentionDrawn({ known: true, title: undefined }, "agent/s1")).toBe("@agent/s1");
  expect(mentionDrawn({ known: false, title: undefined }, "agent/s1")).toBe(undefined);
});

/** Stand-in reader for `blockReferenceCandidates` tests: matches `dispatch://...` addresses and
 *  issue keys like `CORE-1` anywhere they stand outside masked runs. */
function scanReferences(text: string): ScannedReference[] {
  const found: ScannedReference[] = [];
  for (const match of text.matchAll(/dispatch:\/\/[^\s<>`]+|\b[A-Z]+-\d+\b/g)) {
    const key = match[0];
    const start = match.index ?? 0;
    found.push({ end: start + key.length, key, start });
  }
  return found;
}

test("blockReferenceCandidates masks code spans while keeping surrounding offsets", () => {
  const seen: string[] = [];
  const pieces: BlockInlinePiece[] = [
    { code: false, kind: "text", text: "See " },
    { code: true, kind: "text", text: "CORE-1" },
    { code: false, kind: "text", text: " and CORE-2" },
  ];
  const found = blockReferenceCandidates(pieces, (text) => {
    seen.push(text);
    return scanReferences(text);
  });
  expect(seen).toEqual(["See `````` and CORE-2"]);
  expect(found).toEqual([{ end: 21, key: "CORE-2", mention: false, start: 15 }]);
});

test("blockReferenceCandidates reads a link whose words are its address and ignores worded links", () => {
  const issue = "dispatch://CORE-1";
  const seen: string[] = [];
  const pieces: BlockInlinePiece[] = [
    { code: false, kind: "text", text: "Open " },
    { code: false, kind: "text", link: { href: issue, title: null }, text: issue },
    { code: false, kind: "text", text: " or " },
    { code: false, kind: "text", link: { href: issue, title: null }, text: "CORE-2" },
    { code: false, kind: "text", text: " or " },
    {
      code: false,
      kind: "text",
      link: { href: "not-a-ref", title: null },
      text: "not-a-ref",
    },
  ];
  const found = blockReferenceCandidates(pieces, (text) => {
    seen.push(text);
    return scanReferences(text);
  });
  expect(seen[0]).toBe(`Open ${"<".repeat(issue.length)} or <<<<<< or <<<<<<<<<`);
  expect(found).toEqual([{ end: 5 + issue.length, key: issue, mention: false, start: 5 }]);
});

test("blockReferenceCandidates offers a mention link and merges adjacent runs of one link", () => {
  const bold = wordsPieceUnder([mark("strong"), mark("link")]);
  const plain = wordsPieceUnder([mark("link")]);
  const pieces: BlockInlinePiece[] = [
    { code: false, kind: "text", text: "Ask " },
    {
      code: false,
      kind: "text",
      link: { href: AGENT, title: null },
      text: "@Old",
      wordsPiece: bold,
    },
    {
      code: false,
      kind: "text",
      link: { href: AGENT, title: null },
      text: " name",
      wordsPiece: bold,
    },
    { code: false, kind: "text", text: " and " },
    {
      code: false,
      kind: "text",
      link: { href: AGENT, title: "one" },
      text: "@Two",
      wordsPiece: plain,
    },
    {
      code: false,
      kind: "text",
      link: { href: AGENT, title: "two" },
      text: "@Three",
      wordsPiece: plain,
    },
  ];
  const found = blockReferenceCandidates(pieces, scanReferences);
  expect(found).toEqual([
    { end: 13, key: AGENT, mention: true, start: 4 },
    { end: 22, key: AGENT, mention: true, start: 18 },
    { end: 28, key: AGENT, mention: true, start: 22 },
  ]);
});

test("blockReferenceCandidates joins a link cut by a hard break so it stays words and preserves offsets", () => {
  const plain = wordsPieceUnder([mark("link")]);
  const seen: string[] = [];
  const pieces: BlockInlinePiece[] = [
    {
      code: false,
      kind: "text",
      link: { href: AGENT, title: null },
      text: "@Old",
      wordsPiece: plain,
    },
    { kind: "hardbreak" },
    {
      code: false,
      kind: "text",
      link: { href: AGENT, title: null },
      text: "name",
      wordsPiece: plain,
    },
    { kind: "inline", length: 2 },
    { code: false, kind: "text", text: " CORE-3" },
  ];
  const found = blockReferenceCandidates(pieces, (text) => {
    seen.push(text);
    return scanReferences(text);
  });
  // 4 ("@Old") + 1 ("\n") + 4 ("name") + 2 (inline leaf) + 1 (" ") = 12
  expect(seen).toEqual(["<<<<\n<<<<<< CORE-3"]);
  expect(found).toEqual([{ end: 18, key: "CORE-3", mention: false, start: 12 }]);
});

test("blockReferenceCandidates drops overlapping, empty and out-of-bounds scan candidates", () => {
  const pieces: BlockInlinePiece[] = [{ code: false, kind: "text", text: "CORE-1 CORE-2" }];
  const found = blockReferenceCandidates(pieces, () => [
    { end: 6, key: "CORE-1", start: 0 },
    { end: 9, key: "OVERLAP", start: 3 },
    { end: 7, key: "EMPTY", start: 7 },
    { end: 13, key: "CORE-2", start: 7 },
    { end: 20, key: "PAST-END", start: 13 },
  ]);
  expect(found).toEqual([
    { end: 6, key: "CORE-1", mention: false, start: 0 },
    { end: 13, key: "CORE-2", mention: false, start: 7 },
  ]);
});
