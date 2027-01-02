import { afterEach, expect, test } from "bun:test";

import type { KeptRun } from "../plan-card/run-store";
import {
  askInPanel,
  closePanel,
  dockPanel,
  keepAtSide,
  newConversation,
  panelOpen,
  panelState,
  resetPanel,
  subscribePanel,
  widenPanel,
} from "./panel-store";

const CONTEXT = {
  block: "",
  blocks: [],
  issue: "DEMO-7",
  issues: [],
  path: "/issues/DEMO-7",
  project: "DEMO",
  selection: "",
  session: "",
};

const PLACE = { context: CONTEXT, scope: { lead: "", name: "DEMO-7" } };

const STORED: KeptRun = { id: "run-1", login: "ana@example.com", place: PLACE, typed: "ask" };

afterEach(() => {
  resetPanel();
});

test("the panel starts closed, at the side, with nothing to take over", () => {
  expect(panelState()).toEqual({
    generation: 0,
    open: false,
    taking: undefined,
    width: "side",
  });
});

test("Open in panel opens the panel on the question the bar was asked", () => {
  askInPanel({ line: "ask", mode: undefined, place: PLACE, words: "what is open on DEMO-1" });
  const state = panelState();
  expect(state.taking?.kind).toBe("ask");
  expect(state.taking).toMatchObject({
    line: "ask",
    place: PLACE,
    words: "what is open on DEMO-1",
  });
});

test("a second question is a take-over of its own, so the panel starts it", () => {
  askInPanel({ line: "ask", mode: undefined, place: PLACE, words: "the same words" });
  const first = panelState().taking?.key;
  askInPanel({ line: "ask", mode: undefined, place: PLACE, words: "the same words" });
  expect(panelState().taking?.key).not.toBe(first);
});

test("Keep at the side hands the bar's open conversation over by its run", () => {
  keepAtSide(STORED);
  expect(panelState().taking).toMatchObject({ kind: "run", run: STORED });
});

test("the close control leaves no conversation to take over", () => {
  askInPanel({ line: "ask", mode: undefined, place: PLACE, words: "what is open" });
  closePanel();
  expect(panelState().taking).toBeUndefined();
  expect(panelOpen()).toBe(false);
});

test("New leaves the conversation and keeps the panel open", () => {
  askInPanel({ line: "ask", mode: undefined, place: PLACE, words: "what is open" });
  const before = panelState().generation;
  newConversation();
  expect(panelState().taking).toBeUndefined();
  expect(panelOpen()).toBe(true);
  expect(panelState().generation).toBe(before + 1);
});

test("widening and docking keep the conversation the panel shows", () => {
  askInPanel({ line: "ask", mode: undefined, place: PLACE, words: "what is open" });
  const taking = panelState().taking;
  widenPanel();
  expect(panelState()).toMatchObject({ open: true, taking, width: "wide" });
  dockPanel();
  expect(panelState()).toMatchObject({ open: true, taking, width: "side" });
});

test("the width the person chose outlives one conversation", () => {
  widenPanel();
  closePanel();
  askInPanel({ line: "ask", mode: undefined, place: PLACE, words: "a later question" });
  expect(panelState().width).toBe("wide");
});

test("every change tells the readers of the store", () => {
  const seen: string[] = [];
  const stop = subscribePanel(() => seen.push(panelState().width));
  try {
    askInPanel({ line: "ask", mode: undefined, place: PLACE, words: "what is open" });
    widenPanel();
    dockPanel();
    closePanel();
  } finally {
    stop();
  }
  expect(seen).toEqual(["side", "wide", "side", "side"]);
});
