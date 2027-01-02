import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen } from "@testing-library/react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { ApiError } from "../../api/client";
import type { SearchResult } from "../../api/types";
import { panelState, resetPanel } from "../going/panel/panel-store";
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
  resetPanel();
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

function deciding(): boolean {
  return lead()?.querySelector("[data-line-deciding]") != null;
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
    expect(leadId(), "the row on top while the server names the line").toBe("search-option-ask");
    expect(
      screen.queryAllByRole("option").map((row) => row.getAttribute("id")),
      "the rows while the server names the line"
    ).toContain("search-option-issue-DEMO-7");
    expect(deciding(), "the dot on Ask while the server names the line").toBe(true);
    gate.give();
    await flush();
    expect(leadId()).toBe("search-option-ask");
    expect(deciding(), "the dot once the server named the line").toBe(false);
  } finally {
    bar.restore();
  }
});

test("Enter while the answer is on its way runs the Ask on screen, undecided, and the late answer changes nothing", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  const gate = held("do");
  bar.lineAnswer.current = gate.answer;
  try {
    await typeWords(bar, CHANGE_WORDS);
    expect(leadId()).toBe("search-option-ask");
    expect(deciding()).toBe(true);
    await bar.user.keyboard("{Enter}");
    await flush();
    const taken = () => {
      const taking = panelState().taking;
      return taking?.kind === "ask" ? { line: taking.line, words: taking.words } : undefined;
    };
    expect(taken()).toEqual({ line: "ask", words: CHANGE_WORDS });
    expect(bar.onClose).toHaveBeenCalledTimes(1);
    gate.give();
    await flush();
    expect(taken()).toEqual({ line: "ask", words: CHANGE_WORDS });
    expect(bar.sent.filter((one) => one.path === "/api/v2/going-runs")).toEqual([]);
  } finally {
    bar.restore();
  }
});

const COMMENT_WORDS = "Comment on DEMO-7: contrast looks fine now.";

test("words that name an issue, whose hit shows before the line, go as the Ask on Enter and open no issue", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  const gate = held("do");
  bar.lineAnswer.current = gate.answer;
  try {
    await typeWords(bar, COMMENT_WORDS);
    await flush();
    const hit = document.getElementById("search-option-issue-DEMO-7");
    expect(hit, "the hit of the issue the words name, drawn before the line").not.toBeNull();
    expect(hit, "the hit, not chosen while the line is not named").toHaveAttribute(
      "aria-selected",
      "false"
    );
    expect(leadId(), "the row on top while the server names the line").toBe("search-option-ask");
    await bar.user.keyboard("{Enter}");
    await flush();
    const taken = () => {
      const taking = panelState().taking;
      return taking?.kind === "ask" ? { line: taking.line, words: taking.words } : undefined;
    };
    expect(taken(), "what Enter did: the Ask, not the hit").toEqual({
      line: "ask",
      words: COMMENT_WORDS,
    });
    gate.give();
    await flush();
    expect(bar.onClose).toHaveBeenCalledTimes(1);
    expect(taken()).toEqual({ line: "ask", words: COMMENT_WORDS });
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
      "search-option-ask"
    );
    expect(deciding(), "the dot while the newer words wait for their line").toBe(true);
    later.give();
    await flush();
    expect(leadId(), "the row on top once the newer words are answered").toBe("search-option-do");
  } finally {
    bar.restore();
  }
});

test("a server that answers no line leaves Ask on top for any words, as no word list in the page names the line", async () => {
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
    expect(leadId()).toBe("search-option-ask");
    expect(deciding()).toBe(false);
  } finally {
    bar.restore();
  }
});

test("an answer later than 500 ms changes nothing: the line on top stays Ask", async () => {
  const bar = openBar({ asks: true, hits: [hull] });
  const gate = held("do");
  bar.lineAnswer.current = gate.answer;
  try {
    await typeWords(bar, CHANGE_WORDS);
    expect(deciding()).toBe(true);
    await tick(500, 50);
    await flush();
    expect(leadId()).toBe("search-option-ask");
    expect(deciding(), "the dot once the 500 ms are over").toBe(false);
    gate.give();
    await flush();
    expect(leadId(), "the row on top after the late answer").toBe("search-option-ask");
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
  const gate = held("do");
  bar.lineAnswer.current = gate.answer;
  try {
    await typeWords(bar, CHANGE_WORDS);
    expect(leadId()).toBe("search-option-ask");
    await bar.user.keyboard("{ArrowDown}");
    await bar.user.keyboard("{ArrowUp}");
    gate.give();
    await flush();
    expect(leadId()).toBe("search-option-ask");
  } finally {
    bar.restore();
  }
});

function rowIds(): string[] {
  return screen.queryAllByRole("option").map((row) => row.getAttribute("id") ?? "");
}

const HIT_ROW = "search-option-issue-DEMO-7";
const FILE_ROW = "search-option-new-issue";
const DO_ROW = "search-option-do";

for (const [line, top] of [
  ["ask", "search-option-ask"],
  ["do", DO_ROW],
  ["file", FILE_ROW],
  ["search", HIT_ROW],
] as const) {
  test(`the arrow keys reach File and Do when the server names ${line} and the words find hits`, async () => {
    const bar = await barWithLine(line);
    try {
      await typeWords(bar, "Board: show the card count in each column header");
      await flush();
      const ids = rowIds();
      expect(ids[0], "the first line").toBe(top);
      expect(ids, "the rows").toContain(FILE_ROW);
      expect(ids, "the rows").toContain(DO_ROW);
    } finally {
      bar.restore();
    }
  });
}

const ASK_ROW = "search-option-ask";

test("a line of file with hits leads with the new issue, then Ask, then Do", async () => {
  const bar = await barWithLine("file");
  try {
    await typeWords(bar, "Board: show the card count in each column header");
    await flush();
    expect(rowIds().slice(0, 3)).toEqual([FILE_ROW, ASK_ROW, DO_ROW]);
    expect(box().getAttribute("aria-activedescendant")).toBe(FILE_ROW);
  } finally {
    bar.restore();
  }
});

test("a line of do with hits leads with Do, Ask is the second line, and Enter runs Do", async () => {
  const bar = await barWithLine("do");
  try {
    await typeWords(bar, CHANGE_WORDS);
    await flush();
    expect(leadId()).toBe(DO_ROW);
    expect(rowIds().slice(0, 2)).toEqual([DO_ROW, ASK_ROW]);
    expect(box().getAttribute("aria-activedescendant")).toBe(DO_ROW);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(bar.sent.filter((one) => one.path === "/api/v2/going-runs")).toHaveLength(1);
  } finally {
    bar.restore();
  }
});

test("a line of search with hits puts the first hit on top, with Ask, Do and File below it", async () => {
  const bar = await barWithLine("search");
  try {
    await typeWords(bar, "hull plating survey report");
    await flush();
    const ids = rowIds();
    expect(ids[0]).toBe(HIT_ROW);
    expect(box().getAttribute("aria-activedescendant")).toBe(HIT_ROW);
    expect(ids.slice(1)).toContain(DO_ROW);
    expect(ids.slice(1)).toContain(FILE_ROW);
  } finally {
    bar.restore();
  }
});

const tenHits: readonly SearchResult[] = Array.from({ length: 10 }, (_, place) => {
  const key = `DEMO-${place + 40}`;
  const title = `Board: column work ${place + 1}`;
  return {
    href: `/issues/${key}`,
    id: key,
    kind: "issue",
    owner: { key, kind: "issue", status: "todo", title },
    rank: place + 1,
    snippet: title,
  };
});

for (const [line, top] of [
  ["do", DO_ROW],
  ["search", "search-option-issue-DEMO-40"],
] as const) {
  test(`words that may be a new issue keep File as the second line below ${line}, however many hits there are`, async () => {
    const bar = openBar({ asks: true, hits: [...tenHits] });
    bar.lineAnswer.current = () => Promise.resolve({ decided: true, file_second: true, line });
    try {
      await typeWords(bar, "Board: export the board as a CSV file");
      await flush();
      const below = line === "do" ? [ASK_ROW, FILE_ROW] : [FILE_ROW];
      expect(rowIds().slice(0, 1 + below.length)).toEqual([top, ...below]);
      expect(box().getAttribute("aria-activedescendant")).toBe(top);
      await bar.user.keyboard("{ArrowDown}");
      expect(box().getAttribute("aria-activedescendant")).toBe(below[0]);
    } finally {
      bar.restore();
    }
  });
}

test("a line of ask puts File as a new issue right under Ask, above the hits", async () => {
  const bar = await barWithLine("ask");
  try {
    await typeWords(bar, ASK_WORDS);
    await flush();
    expect(rowIds().slice(0, 3)).toEqual([ASK_ROW, FILE_ROW, HIT_ROW]);
  } finally {
    bar.restore();
  }
});

test("words the server does not read as a new issue keep File below the hits", async () => {
  const bar = openBar({ asks: true, hits: [...tenHits] });
  bar.lineAnswer.current = () => Promise.resolve({ decided: true, file_second: false, line: "do" });
  try {
    await typeWords(bar, CHANGE_WORDS);
    await flush();
    const ids = rowIds();
    expect(ids[0]).toBe(DO_ROW);
    expect(ids.indexOf(FILE_ROW)).toBeGreaterThan(tenHits.length);
  } finally {
    bar.restore();
  }
});

test("words that are exactly an item's title put its hit on top, with no Do line above it", async () => {
  const bar = await barWithLine("do");
  try {
    await typeWords(bar, "Hull plating survey");
    await flush();
    const ids = rowIds();
    expect(ids[0]).toBe(HIT_ROW);
    expect(box().getAttribute("aria-activedescendant")).toBe(HIT_ROW);
    expect(ids.indexOf(DO_ROW)).toBeGreaterThan(0);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(bar.sent.filter((one) => one.path === "/api/v2/going-runs")).toHaveLength(0);
  } finally {
    bar.restore();
  }
});

test("the arrow keys reach the Do row below an exact hit, and Enter there runs Do", async () => {
  const bar = await barWithLine("search");
  try {
    await typeWords(bar, "Hull plating survey");
    await flush();
    const steps = rowIds().indexOf(DO_ROW);
    expect(steps).toBeGreaterThan(0);
    for (let step = 0; step < steps; step++) await bar.user.keyboard("{ArrowDown}");
    expect(box().getAttribute("aria-activedescendant")).toBe(DO_ROW);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(bar.sent.filter((one) => one.path === "/api/v2/going-runs")).toHaveLength(1);
  } finally {
    bar.restore();
  }
});
