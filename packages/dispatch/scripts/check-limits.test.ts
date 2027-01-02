import { expect, test } from "bun:test";
import { breaches, type Finding } from "../web/scripts/check-limits";

const long = (path: string, lines: number): Finding => ({
  category: "lint/style/noExcessiveLinesPerFile",
  message: `This file has too many lines (${lines}). Maximum allowed is 400.`,
  location: { path },
});
const complex = (path: string, score: number): Finding => ({
  category: "lint/complexity/noExcessiveCognitiveComplexity",
  message: `Excessive complexity of ${score} detected (max: 15).`,
  location: { path },
});

test("a new long file and a new complex function are refused, each by its name", () => {
  expect(
    breaches([
      long("base/a.ts", 500),
      complex("base/a.ts", 20),
      long("head/a.ts", 500),
      long("head/b.ts", 401),
      complex("head/a.ts", 20),
      complex("head/a.ts", 16),
    ])
  ).toEqual([
    "the changed files hold 2 function(s) over the complexity limit, and held 1:",
    "  a.ts: Excessive complexity of 20 detected (max: 15).",
    "  a.ts: Excessive complexity of 16 detected (max: 15).",
    "the changed files hold 2 file(s) over the length limit, and held 1:",
    "  b.ts: This file has too many lines (401). Maximum allowed is 400.",
  ]);
});

test("a long file may move and grow, and may be cut into parts that are still long", () => {
  const before = [long("base/a.ts", 2000), complex("base/a.ts", 90)];
  const moved = [long("head/moved/a.ts", 2100), complex("head/moved/a.ts", 95)];
  const cut = [
    long("head/a.ts", 1100),
    long("head/b.ts", 950),
    complex("head/a.ts", 50),
    complex("head/b.ts", 50),
  ];
  expect(breaches([...before, ...moved])).toEqual([]);
  expect(breaches([...before, ...cut])).toEqual([]);
});

test("a message without its two numbers stops the check", () => {
  const unread = { ...long("head/a.ts", 401), message: "too many lines" };
  expect(() => breaches([unread])).toThrow("names no value and limit");
});
