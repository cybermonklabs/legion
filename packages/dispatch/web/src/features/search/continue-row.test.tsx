import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import type { GoingConversationRead } from "@legion/contracts/dispatch-api-v2";
import { screen } from "@testing-library/react";

import { realClock } from "../../__tests__/fake-clock";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { conversation } from "../going/history/conversation-fixture";
import { resetPanel } from "../going/panel/panel-store";
import { box, flush, openBar, typeWords } from "../going/plan-card/plan-bar-fixture";
import { changeRun } from "../going/plan-card/plan-fixture";
import { keptRun, resetKeptRun } from "../going/plan-card/run-store";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { recordRecent } from "./recents";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
  resetPanel();
  window.localStorage.removeItem(userPreferenceStorageKey("ana@example.com", "search.recents"));
});

const CONTINUE_ROW = "search-option-continue";

const MINUTE_MS = 60_000;

function conversationFrom(minutesAgo: number): GoingConversationRead {
  return {
    ...conversation({
      at: new Date(Date.now() - minutesAgo * MINUTE_MS).toISOString(),
      latest: "run-2",
      latest_title: "Now assign it to me",
      state: "done",
      title: "Set DEMO-15 to P1",
      turn_count: 2,
    }),
    turns: [
      {
        ...changeRun({ id: "run-1", state: "done", words: "Set DEMO-15 to P1" }),
        context: null,
        frames: [],
        plan: null,
        steps: [],
        undoable: false,
      },
      {
        ...changeRun({ id: "run-2", state: "done", words: "Now assign it to me" }),
        context: null,
        frames: [],
        plan: null,
        steps: [],
        undoable: false,
      },
    ],
  } as GoingConversationRead;
}

test("with the box empty, a conversation from the last hour is row 1, Continue: its title, and Enter opens it in the bar with its earlier turn", async () => {
  recordRecent("ana@example.com", { label: "DEMO-3 Hull plating", path: "/issues/DEMO-3" });
  const bar = openBar({ conversations: [conversationFrom(20)] });
  bar.runs.set("run-1", changeRun({ id: "run-1", state: "done", words: "Set DEMO-15 to P1" }));
  bar.runs.set("run-2", changeRun({ id: "run-2", state: "done", words: "Now assign it to me" }));
  try {
    await bar.user.click(box());
    await flush();
    const row = document.getElementById(CONTINUE_ROW);
    expect(row, "the Continue row").not.toBeNull();
    expect(row?.textContent, "row 1 with the box empty").toContain("Continue: Set DEMO-15 to P1");
    expect(screen.getAllByRole("option")[0], "the first row").toBe(row as HTMLElement);
    expect(box()).toHaveAttribute("aria-activedescendant", CONTINUE_ROW);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(keptRun("run-2"), "the conversation the bar keeps").toEqual({
      draft: "",
      earlier: ["run-1"],
      id: "run-2",
      login: "ana@example.com",
      place: {
        context: {
          block: "",
          blocks: [],
          issue: "DEMO-15",
          issues: [],
          path: "/issues/DEMO-15",
          project: "DEMO",
          selection: "",
          session: "",
        },
        scope: undefined,
      },
      typed: "Now assign it to me",
    });
    expect(bar.onClose, "the bar stays open on the conversation").not.toHaveBeenCalled();
    expect(screen.queryByRole("listbox", { name: "Search results" })).toBeNull();
    expect(screen.getByTestId("plan-run")).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("a conversation older than an hour draws no Continue row, and typed words take it away", async () => {
  const old = openBar({ conversations: [conversationFrom(61)] });
  try {
    await old.user.click(box());
    await flush();
    expect(document.getElementById(CONTINUE_ROW), "a conversation of 61 minutes ago").toBeNull();
  } finally {
    old.restore();
  }
  const recent = openBar({ conversations: [conversationFrom(5)] });
  try {
    await recent.user.click(box());
    await flush();
    expect(document.getElementById(CONTINUE_ROW)).not.toBeNull();
    await typeWords(recent, "hull");
    await flush();
    expect(document.getElementById(CONTINUE_ROW), "the row once words are typed").toBeNull();
  } finally {
    recent.restore();
  }
});

test("the bar reads the conversation list again each time it opens, so a conversation from this hour shows at once", async () => {
  const listed: GoingConversationRead[] = [];
  const bar = openBar({ appDefaults: true, conversations: listed });
  try {
    await bar.user.click(box());
    await flush();
    expect(document.getElementById(CONTINUE_ROW), "no conversation yet").toBeNull();
    listed.push(conversationFrom(5));
    bar.reopen();
    await bar.user.click(box());
    await flush();
    expect(
      document.getElementById(CONTINUE_ROW),
      "the conversation made since the bar last opened"
    ).not.toBeNull();
  } finally {
    bar.restore();
  }
});

test("a Continue row that comes after the first row was active becomes the active row, so Enter opens it", async () => {
  const listed: GoingConversationRead[] = [];
  recordRecent("ana@example.com", { label: "DEMO-3 Hull plating", path: "/issues/DEMO-3" });
  const bar = openBar({ conversations: listed });
  bar.runs.set("run-1", changeRun({ id: "run-1", state: "done", words: "Set DEMO-15 to P1" }));
  bar.runs.set("run-2", changeRun({ id: "run-2", state: "done", words: "Now assign it to me" }));
  try {
    await bar.user.click(box());
    await flush();
    const before = box().getAttribute("aria-activedescendant");
    expect(before, "a row was active before the conversation came").not.toBeNull();
    listed.push(conversationFrom(5));
    await bar.readAll();
    await flush();
    expect(document.getElementById(CONTINUE_ROW), "the Continue row").not.toBeNull();
    expect(box()).toHaveAttribute("aria-activedescendant", CONTINUE_ROW);
  } finally {
    bar.restore();
  }
});
