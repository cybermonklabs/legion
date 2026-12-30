import { expect, test } from "bun:test";

import { inboxDraws } from "./inbox-draws";

type Reads = Parameters<typeof inboxDraws>[0];

const FIRST_LOAD: Reads = {
  anyAnswered: false,
  anyListEnded: false,
  choosing: true,
  done: false,
  shown: "loading",
};
const LOADED: Reads = {
  anyAnswered: true,
  anyListEnded: true,
  choosing: false,
  done: false,
  shown: "current",
};

test.each<{ draws: ReturnType<typeof inboxDraws>; reads: Reads; when: string }>([
  {
    draws: "error",
    reads: { ...LOADED, shown: "refused" },
    when: "Dispatch refused the shown choice's list",
  },
  { draws: "skeleton", reads: FIRST_LOAD, when: "no list of questions has ended yet" },
  {
    draws: "skeleton",
    reads: { ...FIRST_LOAD, anyAnswered: true },
    when: "the threads answered before the first list of questions",
  },
  {
    draws: "error",
    reads: { ...FIRST_LOAD, anyListEnded: true, choosing: false, shown: "failed" },
    when: "no read has an answer and the shown choice's list failed",
  },
  {
    draws: "reading",
    reads: { ...FIRST_LOAD, anyListEnded: true },
    when: "no read has an answer and the next choice's list is out",
  },
  {
    draws: "reading",
    reads: { ...LOADED, choosing: true },
    when: "the shown choice's list is out over the last choice's rows",
  },
  {
    draws: "reading",
    reads: { ...LOADED, choosing: true, shown: "loading" },
    when: "the shown choice's list is out after another choice's failed",
  },
  {
    draws: "failed",
    reads: { ...LOADED, shown: "failed" },
    when: "the shown choice's list got no answer beside loaded threads",
  },
  { draws: "rows", reads: LOADED, when: "the shown choice's list is loaded" },
  {
    draws: "rows",
    reads: { ...LOADED, done: true, shown: "failed" },
    when: "Done has an answer and the questions have none",
  },
  {
    draws: "rows",
    reads: { ...LOADED, choosing: true, done: true, shown: "loading" },
    when: "Done has an answer and the next choice's list is out",
  },
  {
    draws: "rows",
    reads: { ...LOADED, shown: "old" },
    when: "a refresh of the loaded list got no answer",
  },
])("the Inbox draws $draws where $when", ({ draws, reads }) => {
  expect(inboxDraws(reads)).toBe(draws);
});
