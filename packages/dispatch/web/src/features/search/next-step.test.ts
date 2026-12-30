import { expect, test } from "bun:test";

import { type NextStep, nextStep } from "./next-step";

const cases: readonly (readonly [string, boolean, NextStep])[] = [
  ["csv export", false, "search"],
  ["export", false, "search"],
  ["board drag handle", false, "search"],
  ["DEMO-12", true, "search"],
  ["Export: CSV and PDF", true, "search"],
  ["what is the state of this issue's open children", false, "ask"],
  ["who owns DEMO-7", false, "ask"],
  ["What’s left on the export work", false, "ask"],
  ["is DEMO-7 blocked?", false, "ask"],
  ["csv export?", false, "ask"],
  ["list the open issues in DEMO", false, "ask"],
  ["show me what changed this week", false, "ask"],
  ["summarise the comments on DEMO-12", false, "ask"],
  ["give me the open issues by assignee", false, "ask"],
  ["chart the issues closed each week in DEMO", false, "ask"],
  ["table of open issues by assignee", false, "ask"],
  ["split this into parser and writer", false, "do"],
  ["close DEMO-13", false, "do"],
  ["can you close this", false, "do"],
  ["please set this to P1", false, "do"],
  ["DEMO-7 is blocked by DEMO-8", false, "do"],
  ["file ten issues: parser, writer, renderer", false, "do"],
  ["file 10 issues: parser, writer, renderer", false, "do"],
  ["create twelve issues for the parser", false, "do"],
  ["close one issue in DEMO", false, "do"],
  ["release 2", false, "search"],
  ["file ten", false, "search"],
  ["  ", false, "search"],
  ["what", false, "search"],
];

test.each(cases)("%p (a key or title: %p) marks %p", (words, keyOrTitle, step) => {
  expect(nextStep(words, keyOrTitle)).toBe(step);
});
