import { expect, test } from "bun:test";
import { MENTION_SIGN, mentionName } from "./dispatch-mention-sign";
import {
  HARD_BREAK_PIECE,
  isMentionWords,
  mentionDrawn,
  referenceReading,
  type WordsFormatting,
  wordsFormatting,
  wordsPieceUnder,
} from "./dispatch-mentions";

const AGENT = "dispatch://agent/s1";

test("an address on its own and a link whose words are its address read as the name", () => {
  expect(referenceReading({ address: AGENT, party: true })).toBe("name");
  expect(referenceReading({ address: AGENT, party: true, words: AGENT })).toBe("name");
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

test("a mention draws the party's name, its short form where it has none, and nothing unanswered", () => {
  expect(mentionDrawn({ known: false, title: "Planner now" }, "agent/s1")).toBe("@Planner now");
  expect(mentionDrawn({ known: true, title: undefined }, "agent/s1")).toBe("@agent/s1");
  expect(mentionDrawn({ known: false, title: undefined }, "agent/s1")).toBe(undefined);
});
