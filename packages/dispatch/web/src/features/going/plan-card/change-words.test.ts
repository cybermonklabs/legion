import { expect, test } from "bun:test";

import { readsAsChange } from "./change-words";

test("words that start with a change verb and say more read as a change", () => {
  for (const words of [
    "set this to P1 and assign it to Jason",
    "Move DEMO-4 under DEMO-1",
    "assign it to ana",
    "unassign DEMO-3",
    "close DEMO-2",
    "reopen the export bug",
    "file a bug about the board",
    "create two issues for the parser",
    "add the label ux",
    "remove the label ux",
    "label it ux",
    "tag it ux",
    "rename this to Footnotes",
    "split this into a parser issue and a renderer issue",
    "block DEMO-3 on DEMO-2",
    "unblock DEMO-3",
    "claim this",
    "release this",
    "mark it done",
    "make this a P1",
    "put DEMO-4 under DEMO-1",
    "start DEMO-5",
    "finish DEMO-5",
    "give this to Jason",
    "change the title to Footnotes",
    "clear the due date",
    "raise its priority",
    "lower its priority",
    "open a bug about the board",
    "open an issue for the parser",
    "file ten issues: parser, writer, renderer",
    "file 10 issues: parser, writer, renderer",
    "create twelve issues for the parser",
    "add six labels to this",
  ]) {
    expect(readsAsChange(words), words).toBe(true);
  }
});

test("a polite opening before the verb still reads as a change", () => {
  for (const words of [
    "please set this to P1",
    "Can you assign it to ana",
    "could you close DEMO-2",
    "please could you move DEMO-4 under DEMO-1",
    "can you please mark it done",
  ]) {
    expect(readsAsChange(words), words).toBe(true);
  }
});

test("a statement about an issue reads as a change", () => {
  for (const words of [
    "this blocks DEMO-3",
    "this is no longer blocked by DEMO-3",
    "it's blocked by DEMO-3",
    "it’s done",
    "DEMO-3 blocks this",
    "DEMO-3 depends on this",
    "DEMO-3 is done",
    "blocked by DEMO-3",
    "blocks DEMO-3",
    "P0 for this, and it blocks DEMO-3",
  ]) {
    expect(readsAsChange(words), words).toBe(true);
  }
});

test("a verb with nothing after it, a search, a question or a key does not read as a change", () => {
  for (const words of [
    "set",
    "  close  ",
    "please assign",
    "can you",
    "settings",
    "the export button on the board does nothing",
    "where does the astrolabe log stand",
    "DEMO-15",
    "DEMO-15 export",
    "DEMO-15 is",
    "this",
    "P0",
    "blocked issues",
    "open DEMO-15",
    "open the board",
    "opener",
    "closed issues in DEMO",
    "",
  ]) {
    expect(readsAsChange(words), words).toBe(false);
  }
});

test("a change verb whose next word is not an object reads as a search", () => {
  for (const words of [
    "close issue",
    "reopen issue",
    "set priority p1",
    "mark all read",
    "release notes",
    "file viewer",
    "label colours",
    "change history",
    "block editor",
    "p1 bugs",
    "this week",
    "start page",
    "split view",
    "tag list",
    "it support",
    "release notes for DEMO-12",
    "move the",
  ]) {
    expect(readsAsChange(words), words).toBe(false);
  }
});

test("a statement that starts with several keys reads as a change", () => {
  for (const words of [
    "DEMO-17 and DEMO-18 are both blocked by this one",
    "DEMO-14 and DEMO-30 both have PRs up, move them to testing",
    "these are done",
  ]) {
    expect(readsAsChange(words), words).toBe(true);
  }
});

test("punctuation and case around the verb do not change the reading", () => {
  expect(readsAsChange("SET, this to P1")).toBe(true);
  expect(readsAsChange("Please, set this to P1.")).toBe(true);
  expect(readsAsChange("Open A bug about the board")).toBe(true);
});
