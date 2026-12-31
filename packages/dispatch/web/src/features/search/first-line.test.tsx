import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen } from "@testing-library/react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { ApiError } from "../../api/client";
import type { SearchResult } from "../../api/types";
import { type Bar, box, flush, openBar, typeWords } from "../going/plan-card/plan-bar-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
});

const hull: SearchResult = {
  href: "/issues/DEMO-7",
  id: "DEMO-7",
  kind: "issue",
  owner: { key: "DEMO-7", kind: "issue", status: "todo", title: "Hull plating survey" },
  rank: 1,
  snippet: "Hull plating survey",
};

const ASK_WORDS = "who owns the hull survey";
const CHANGE_WORDS = "raise the hull survey";

function lead(): HTMLElement | null {
  return screen.queryAllByRole("option")[0] ?? null;
}

function leadId(): string {
  return lead()?.getAttribute("id") ?? "no row";
}

type Answer = { line: string; decided: boolean };

function answers(line: string, decided = true): (words: string) => Promise<Answer> {
  return () => Promise.resolve({ decided, line });
}

function held(line: string): {
  readonly answer: (words: string) => Promise<Answer>;
  readonly give: () => void;
} {
  const gate = Promise.withResolvers<Answer>();
  return { answer: () => gate.promise, give: () => gate.resolve({ decided: true, line }) };
}

async function barWithLine(line: string, hits: readonly SearchResult[] = [hull]): Promise<Bar> {
  const bar = openBar({ asks: true, hits: [...hits] });
  bar.lineAnswer.current = answers(line);
  return bar;
}

test("the row on top is the line the server names, not the line the words alone give", async () => {
  const bar = await barWithLine("ask");
  try {
    await typeWords(bar, CHANGE_WORDS);
    await flush();
    expect(bar.linesAsked.map((asked) => asked.words)).toEqual([CHANGE_WORDS]);
    expect(leadId()).toBe("search-option-ask");
  } finally {
    bar.restore();
  }
});

test("the hits show while the server names the line", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  const gate = held("ask");
  bar.lineAnswer.current = gate.answer;
  try {
    await typeWords(bar, CHANGE_WORDS);
    await flush();
    expect(
      screen.queryAllByRole("option").map((row) => row.getAttribute("id")),
      "the rows while the server names the line"
    ).toContain("search-option-issue-DEMO-7");
    gate.give();
    await flush();
    expect(leadId()).toBe("search-option-ask");
  } finally {
    bar.restore();
  }
});

test("Enter while the answer is on its way runs the row that is drawn, and the late answer changes nothing", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  const gate = held("ask");
  bar.lineAnswer.current = gate.answer;
  try {
    await typeWords(bar, CHANGE_WORDS);
    expect(leadId()).toBe("search-option-do");
    await bar.user.keyboard("{Enter}");
    await flush();
    const started = bar.sent.filter((one) => one.path === "/api/v2/going-runs");
    expect(started).toHaveLength(1);
    gate.give();
    await flush();
    expect(bar.sent.filter((one) => one.path === "/api/v2/going-runs")).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("an answer for earlier words never names the line of newer words", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  bar.lineAnswer.current = answers("ask");
  try {
    await typeWords(bar, ASK_WORDS);
    await flush();
    expect(leadId(), "the row on top for the first words").toBe("search-option-ask");
    const later = held("do");
    bar.lineAnswer.current = later.answer;
    await bar.user.clear(box());
    await typeWords(bar, CHANGE_WORDS);
    await flush();
    expect(leadId(), "the row on top while the newer words wait for their line").toBe(
      "search-option-do"
    );
    later.give();
    await flush();
    expect(leadId(), "the row on top once the newer words are answered").toBe("search-option-do");
  } finally {
    bar.restore();
  }
});

test("a server that answers no line keeps the line the words alone give", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  bar.lineAnswer.current = () =>
    Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no such route" }));
  try {
    await typeWords(bar, ASK_WORDS);
    await flush();
    expect(leadId()).toBe("search-option-ask");
    await bar.user.clear(box());
    await typeWords(bar, CHANGE_WORDS);
    await flush();
    expect(leadId()).toBe("search-option-do");
  } finally {
    bar.restore();
  }
});

test("the server is asked only after the words rest, and only once for the same words", async () => {
  const bar = await barWithLine("ask");
  try {
    await bar.user.click(box());
    await bar.user.paste(CHANGE_WORDS);
    await tick(200, 10);
    expect(bar.linesAsked, "what the bar asked before the words rested").toEqual([]);
    await tick(600, 50);
    await flush();
    expect(bar.linesAsked.map((asked) => asked.words)).toEqual([CHANGE_WORDS]);
    await bar.user.clear(box());
    await typeWords(bar, CHANGE_WORDS);
    await flush();
    expect(
      bar.linesAsked.map((asked) => asked.words),
      "the words asked after they were typed a second time"
    ).toEqual([CHANGE_WORDS]);
  } finally {
    bar.restore();
  }
});

test("a line the server did not decide in time is asked again when the words come back", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  bar.lineAnswer.current = answers("ask", false);
  try {
    await typeWords(bar, CHANGE_WORDS);
    await flush();
    expect(leadId(), "the row on top for a line the server did not decide").toBe(
      "search-option-ask"
    );
    expect(bar.linesAsked.map((asked) => asked.words)).toEqual([CHANGE_WORDS]);
    bar.lineAnswer.current = answers("do");
    await bar.user.clear(box());
    await typeWords(bar, ASK_WORDS);
    await flush();
    await bar.user.clear(box());
    await typeWords(bar, CHANGE_WORDS);
    await flush();
    expect(
      bar.linesAsked.map((asked) => asked.words),
      "the words asked after a line the server did not decide was typed again"
    ).toEqual([CHANGE_WORDS, ASK_WORDS, CHANGE_WORDS]);
    expect(leadId(), "the row on top once the second answer is in").toBe("search-option-do");
  } finally {
    bar.restore();
  }
});

test("a line of file leads with the new issue, which files it", async () => {
  const bar = openBar({ asks: true, hits: [] });
  bar.lineAnswer.current = answers("file");
  try {
    await typeWords(bar, "pdf export times out on boards");
    await flush();
    expect(leadId()).toBe("search-option-new-issue");
  } finally {
    bar.restore();
  }
});

test("words that find nothing lead with Ask, so Enter takes them to the conversation", async () => {
  const bar = openBar({ asks: true, hits: [] });
  bar.lineAnswer.current = answers("search");
  try {
    await typeWords(bar, "draft a polite reply to the vendor");
    await flush();
    expect(leadId()).toBe("search-option-ask");
    expect(box().getAttribute("aria-activedescendant")).toBe("search-option-ask");
  } finally {
    bar.restore();
  }
});

test("words that find hits keep the first hit for Enter when the server names search", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  bar.lineAnswer.current = answers("search");
  try {
    await typeWords(bar, "hull plating survey");
    await flush();
    expect(box().getAttribute("aria-activedescendant")).not.toBe("search-option-ask");
  } finally {
    bar.restore();
  }
});

test("an arrow key keeps the row the person picked against the server's answer", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  const gate = held("ask");
  bar.lineAnswer.current = gate.answer;
  try {
    await typeWords(bar, CHANGE_WORDS);
    expect(leadId()).toBe("search-option-do");
    await bar.user.keyboard("{ArrowDown}");
    await bar.user.keyboard("{ArrowUp}");
    gate.give();
    await flush();
    expect(leadId()).toBe("search-option-do");
  } finally {
    bar.restore();
  }
});
