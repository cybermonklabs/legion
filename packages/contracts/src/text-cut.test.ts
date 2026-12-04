import { expect, test } from "bun:test";
import { characterStart, cutText, firstGrapheme, stepCharacters } from "./text-cut";

const cuts = [
  ["lone high surrogate at the cut", "ab\uD800cd", 3, "ab"],
  ["lone low surrogate at the cut", "ab\uDC00cd", 3, "ab"],
  ["pair across the cut", "ab\uD83D\uDE00c", 3, "ab"],
  ["pair before the cut", "a\uD83D\uDE00c", 3, "a\uD83D\uDE00"],
  ["ASCII", "abcdef", 3, "abc"],
  ["lone high surrogate at the exact limit", "ab\uD83D", 3, "ab"],
  ["lone low surrogate at the exact limit", "ab\uDE00", 3, "ab"],
  ["pair ending at the exact limit", "a\uD83D\uDE00", 3, "a\uD83D\uDE00"],
  ["ASCII at the exact limit", "abc", 3, "abc"],
  ["lone high surrogate ending a text under the limit", "ab\uD800", 5, "ab"],
  ["lone low surrogate ending a text under the limit", "ab\uDC00", 5, "ab"],
  ["pair ending a text under the limit", "a\uD83D\uDE00", 5, "a\uD83D\uDE00"],
  // A cut never ends in an unmatched surrogate (the changelog's words), also where the text
  // ends in more than one: dropping one unit leaves the next unmatched one last, which
  // `URLSearchParams` writes as U+FFFD.
  ["two lone high surrogates ending a text under the limit", "ab\uD800\uD800", 10, "ab"],
  ["two lone low surrogates ending a text under the limit", "ab\uDC00\uDC00", 10, "ab"],
  ["a lone low then a lone high ending a text under the limit", "a\uDC00\uD800", 10, "a"],
  ["two lone high surrogates at the cut", "ab\uD800\uD800cd", 4, "ab"],
  ["zero limit", "abc", 0, ""],
  ["negative limit", "abc", -1, ""],
] as const;

test.each(cuts)("cutText: %s", (_label, text, limit, expected) => {
  expect(cutText(text, limit)).toBe(expected);
});

const boundaries = [
  ["inside a pair", "a\uD83D\uDE00c", 2, 1],
  ["at a pair's start", "a\uD83D\uDE00c", 1, 1],
  ["after a lone high surrogate", "a\uD800c", 2, 2],
  ["at the start of the string", "\uD83D\uDE00c", 0, 0],
  ["at the end of the string", "a\uD83D\uDE00", 3, 3],
] as const;

test.each(boundaries)("characterStart: %s", (_label, text, at, expected) => {
  expect(characterStart(text, at)).toBe(expected);
});

const steps = [
  ["forward over a pair", "a\uD83D\uDE00c", 1, 1, 3],
  ["backward over a pair", "a\uD83D\uDE00c", 3, -1, 1],
  ["forward over a lone high surrogate", "a\uD800c", 1, 1, 2],
  ["backward over a lone high surrogate", "a\uD800c", 2, -1, 1],
  ["forward over a lone low surrogate", "a\uDC00c", 1, 1, 2],
  ["backward over a lone low surrogate", "a\uDC00c", 2, -1, 1],
  ["clamp at the end", "a\uD83D\uDE00", 0, 3, 3],
  ["clamp at the start", "a\uD83D\uDE00", 3, -3, 0],
] as const;

test.each(steps)("stepCharacters: %s", (_label, text, from, count, expected) => {
  expect(stepCharacters(text, from, count)).toBe(expected);
});

const graphemeStarts = [
  ["flag", "🇫🇷 Paris ops", "🇫🇷"],
  ["skin-tone emoji", "👍🏽 Go team", "👍🏽"],
  ["empty text", "", ""],
] as const;

test.each(graphemeStarts)("firstGrapheme: %s", (_label, text, expected) => {
  expect(firstGrapheme(text)).toBe(expected);
});
