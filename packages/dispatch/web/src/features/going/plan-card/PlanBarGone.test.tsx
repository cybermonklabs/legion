import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  answered,
  type Bar,
  DO_ROW,
  flush,
  openBar,
  runView,
  startsSent,
  typeWords,
  wordsOf,
} from "./plan-bar-fixture";
import { resetKeptRun } from "./run-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
});

const ONE_GONE = "Dispatch can no longer show this.";
const SEVERAL_GONE = "Dispatch can no longer show these earlier requests.";

function question(at: number): string {
  return `Which footnote issue is number ${at}?`;
}

function answer(at: number): string {
  return `The footnote issue number ${at} is open.`;
}

async function asked(bar: Bar, count: number): Promise<void> {
  await typeWords(bar, question(1));
  const doRow = document.getElementById(DO_ROW);
  if (doRow === null) throw new Error("the bar offers no Do row for the question");
  await bar.user.click(doRow);
  await flush();
  await answered(bar, "run-1", answer(1));
  for (let at = 2; at <= count; at += 1) {
    await typeWords(bar, question(at));
    await bar.user.keyboard("{Enter}");
    await flush();
    await tick(300, 50);
    await answered(bar, `run-${at}`, answer(at));
  }
}

function shownText(): string {
  return runView().textContent ?? "";
}

function bubbles(): number {
  return runView().querySelectorAll("h2").length;
}

function times(text: string, part: string): number {
  return text.split(part).length - 1;
}

function allGone(bar: Bar, count: number): void {
  for (let at = 1; at <= count; at += 1) bar.runs.delete(`run-${at}`);
}

function showsOnlyTheLine(count: number): void {
  const text = shownText();
  expect(times(text, SEVERAL_GONE)).toBe(1);
  expect(text).not.toContain(ONE_GONE);
  expect(bubbles()).toBe(0);
  for (let at = 1; at <= count; at += 1) {
    expect(text).not.toContain(question(at));
    expect(text).not.toContain(answer(at));
  }
}

test("six questions whose runs Dispatch no longer shows leave one line, no bubble and none of their words, also once the next request is sent", async () => {
  const bar = openBar();
  try {
    await asked(bar, 6);
    expect(shownText()).toContain(answer(6));
    allGone(bar, 6);
    await bar.readAll();
    showsOnlyTheLine(6);
    const before = startsSent(bar).length;
    await typeWords(bar, "Who works on DEMO-7?");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(startsSent(bar)).toHaveLength(before + 1);
    expect(wordsOf(startsSent(bar).at(-1))).toBe("Who works on DEMO-7?");
    const after = shownText();
    expect(times(after, SEVERAL_GONE)).toBe(1);
    expect(after).toContain("Who works on DEMO-7?");
    for (let at = 1; at <= 6; at += 1) expect(after).not.toContain(question(at));
  } finally {
    bar.restore();
  }
});

test("after a reload, the kept conversation whose runs Dispatch no longer shows opens on one line, no bubble and none of their words", async () => {
  const bar = openBar();
  try {
    await asked(bar, 6);
    bar.reopen();
    await flush();
    allGone(bar, 6);
    const kept = screen.getByTestId("kept-run");
    await bar.user.click(within(kept).getByRole("button", { name: "Open" }));
    await flush();
    await bar.readAll();
    showsOnlyTheLine(6);
  } finally {
    bar.restore();
  }
});

test("one run Dispatch no longer shows, between two it still shows, leaves one line in its place and its words in no other turn", async () => {
  const bar = openBar();
  try {
    await asked(bar, 3);
    bar.runs.delete("run-2");
    await bar.readAll();
    const text = shownText();
    expect(times(text, ONE_GONE)).toBe(1);
    expect(text).not.toContain(SEVERAL_GONE);
    expect(text).not.toContain(question(2));
    expect(text).not.toContain(answer(2));
    expect(text).toContain(question(1));
    expect(text).toContain(answer(1));
    expect(text).toContain(question(3));
    expect(text).toContain(answer(3));
    expect(text.indexOf(answer(1))).toBeLessThan(text.indexOf(ONE_GONE));
    expect(text.indexOf(ONE_GONE)).toBeLessThan(text.indexOf(question(3)));
    expect(bubbles()).toBe(2);
  } finally {
    bar.restore();
  }
});

function headTitle(): string | null | undefined {
  return document.querySelector("[data-plan-head] h2")?.textContent;
}

test("once Dispatch no longer shows any run of the conversation, the head names none of their words", async () => {
  const bar = openBar();
  try {
    await asked(bar, 2);
    expect(headTitle()).toBe(question(1));
    allGone(bar, 2);
    await bar.readAll();
    showsOnlyTheLine(2);
    expect(headTitle()).toBe("Command bar");
  } finally {
    bar.restore();
  }
});

test("once Dispatch no longer shows the first run, the head names the first request it still shows", async () => {
  const bar = openBar();
  try {
    await asked(bar, 3);
    bar.runs.delete("run-1");
    await bar.readAll();
    expect(headTitle()).toBe(question(2));
  } finally {
    bar.restore();
  }
});
