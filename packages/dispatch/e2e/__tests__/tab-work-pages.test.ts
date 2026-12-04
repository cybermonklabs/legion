import { expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import type { Page } from "@playwright/test";

import { READING_PANE_WIDTH } from "../reading-pane";
import {
  lastProseLine,
  markLocator,
  type PageSubjects,
  TAB_WORK_PAGE_NAMES,
  TAB_WORK_PAGES,
  TAB_WORK_WIDTH,
} from "../tab-work/pages";

// The inventory of the five pages the measure opens at once: each with its address rule, the
// steps that bring its view up, and the mark that proves the right view drew. Each test id,
// accessible name and attribute a mark names is held to the app's own source, so a mark that the
// app no longer draws fails here rather than waiting for ever in the browser.

const fixtures = new URL("./fixtures/tab-work/", import.meta.url);
const subjects = JSON.parse(readFileSync(new URL("subjects.json", fixtures), "utf8"));
const spec = JSON.parse(readFileSync(new URL("answers/spec-twice.equal.json", fixtures), "utf8"));

const pageSubjects: PageSubjects = {
  lastCommentId: "c-last",
  oldTabsPage: true,
  projectKey: subjects.project,
  rosterSession: subjects.roster_sessions[0],
  specLastLine: lastProseLine(spec.first.body.markdown),
  subjectAskId: subjects.subject_ask_id,
  subjectIssue: subjects.subject_issue,
};

/** Every source file of the web app, read once. */
const appSource = (() => {
  const root = fileURLToPath(new URL("../../web/src/", import.meta.url));
  const texts: string[] = [];
  const walk = (dir: string) => {
    for (const name of readdirSync(dir)) {
      const path = join(dir, name);
      if (statSync(path).isDirectory()) walk(path);
      else if (/\.tsx?$/u.test(name) && !/\.test\.tsx?$/u.test(name))
        texts.push(readFileSync(path, "utf8"));
    }
  };
  walk(root);
  return texts.join("\n");
})();

test("the pages are issue, inbox, board, agents and spec, opened at the reading pane's width", () => {
  expect([...TAB_WORK_PAGE_NAMES]).toEqual(["issue", "inbox", "board", "agents", "spec"]);
  expect(Object.keys(TAB_WORK_PAGES).sort()).toEqual([...TAB_WORK_PAGE_NAMES].sort());
  expect(TAB_WORK_WIDTH).toBe(READING_PANE_WIDTH);
  expect(TAB_WORK_WIDTH).toBe(1280);
});

test("each page's address rule", () => {
  const address = (page: keyof typeof TAB_WORK_PAGES, given: Partial<PageSubjects> = {}) =>
    TAB_WORK_PAGES[page].address({ ...pageSubjects, ...given });
  expect(address("issue")).toBe("/issues/SHAPE-1/conversation");
  expect(address("issue", { oldTabsPage: false })).toBe("/issues/SHAPE-1");
  // Bare `/` lists the asks that wait on the reader, and every ask of A waits on bob.
  expect(address("inbox")).toBe(`/?assignee=everyone&item=${subjects.subject_ask_id}`);
  expect(address("board")).toBe("/projects/SHAPE");
  expect(address("agents")).toBe("/agents");
  expect(address("spec")).toBe("/issues/SHAPE-1/spec");
});

test("each page's steps bring up its view after the load", () => {
  expect(TAB_WORK_PAGES.issue.steps).toEqual(["open-issue-details"]);
  expect(TAB_WORK_PAGES.board.steps).toEqual(["open-board-view"]);
  expect(TAB_WORK_PAGES.agents.steps).toEqual(["open-agent-from-rail"]);
  expect(TAB_WORK_PAGES.inbox.steps).toEqual([]);
  expect(TAB_WORK_PAGES.spec.steps).toEqual([]);
});

test("each page's mark is the view it opened: the conversation, the pane's ask, the board, the agent view, the spec", () => {
  expect(TAB_WORK_PAGES.issue.mark(pageSubjects)).toEqual([
    { accessibleName: "Conversation turns", locate: "role", role: "list" },
    { locate: "css", selector: '[data-turn="comment:c-last"]' },
  ]);
  expect(TAB_WORK_PAGES.inbox.mark(pageSubjects)).toEqual([
    { locate: "testId", testId: "inbox-pane" },
    { locate: "css", selector: `a[href^="/issues/${subjects.subject_issue}/asks/"]` },
  ]);
  expect(TAB_WORK_PAGES.board.mark(pageSubjects)).toEqual([
    { accessibleName: "Project board", locate: "role", role: "region" },
    { locate: "testId", testId: "board-column-header" },
  ]);
  expect(TAB_WORK_PAGES.agents.mark(pageSubjects)).toEqual([
    { locate: "css", selector: '[data-testid="agent-live-view"][data-front="true"]' },
    { locate: "testId", testId: "agent-conversation" },
    { locate: "css", selector: "[data-message-id]" },
  ]);
  expect(TAB_WORK_PAGES.spec.mark(pageSubjects)).toEqual([
    { locate: "css", selector: "#issue-spec-panel" },
    { holds: "Which way does q3 settle?", locate: "text" },
  ]);
});

test("every test id, name and attribute a mark names is one the app's source draws", () => {
  for (const drawn of [
    '"Conversation turns"',
    "data-turn",
    'data-testid="inbox-pane"',
    "/asks/",
    'aria-label="Project board"',
    'data-testid="board-column-header"',
    'data-testid="agent-live-view"',
    "data-front",
    'data-testid="agent-conversation"',
    "data-message-id",
    'id="issue-spec-panel"',
  ]) {
    expect(appSource.includes(drawn), drawn).toBe(true);
  }
  // And the source scan can fail: a name the app draws nowhere is not found.
  expect(appSource.includes('data-testid="no-such-mark-anywhere"')).toBe(false);
});

test("the spec's mark is its last line of prose, past headings, blocks and list items", () => {
  expect(lastProseLine("# Title\n\nFirst.\n\n:::ask{#q1}\nWhich way?\n\n- Yes\n- No\n:::\n")).toBe(
    "Which way?"
  );
  expect(lastProseLine("# Title\n\nOne.\nTwo.\n")).toBe("Two.");
  expect(() => lastProseLine("# Title\n\n- a\n")).toThrow("no line of prose");
});

test("a mark's parts are each found inside the one before", () => {
  const chain: string[] = [];
  const scope = (at: string) => ({
    first: () => scope(`${at}.first`),
    getByRole: (role: string, options: { name: string }) => {
      chain.push(`${at} role ${role} ${options.name}`);
      return scope(`${at}>role`);
    },
    getByTestId: (id: string) => {
      chain.push(`${at} testId ${id}`);
      return scope(`${at}>testId`);
    },
    getByText: (holds: string) => {
      chain.push(`${at} text ${holds}`);
      return scope(`${at}>text`);
    },
    locator: (selector: string) => {
      chain.push(`${at} css ${selector}`);
      return scope(`${at}>css`);
    },
  });
  markLocator(scope("page") as unknown as Page, TAB_WORK_PAGES.inbox.mark(pageSubjects));
  expect(chain).toEqual([
    "page testId inbox-pane",
    `page>testId.first css a[href^="/issues/${subjects.subject_issue}/asks/"]`,
  ]);
});
