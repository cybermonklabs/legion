import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { cleanup, waitFor } from "@testing-library/react";
import { HttpResponse, http } from "msw";

import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import { KEY } from "../../decision-card/decision-fixture";
import { buildIssuePath } from "../../refs/page-routes";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { PRESET_NAMES } from "../page-words";
import {
  commentGone,
  drawAtBrowserEntry,
  drawnSlot,
  GONE_COMMENT,
  stubReads,
} from "./stage-fixtures";

let stubs: { mockRestore(): void }[] = [];

beforeEach(() => {
  stubs = stubReads();
});

afterEach(() => {
  try {
    cleanup();
  } finally {
    for (const stub of stubs) stub.mockRestore();
    stubs = [];
  }
});

const CONVERSATION = presetPath(KEY, "conversation");

const TREE = "[data-conversation-tree]";

function drawTree(): void {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
}

function answerTodaysConversation(): void {
  answerRequests(
    http.get("/api/v1/issues/:key/asks", () => HttpResponse.json([])),
    http.get("/api/v1/issues/:key/comments", () => HttpResponse.json([])),
    http.get("/api/v1/issues/:key/events", () => HttpResponse.json([])),
    http.get("/api/v1/issues/:key/handoffs", () => HttpResponse.json([]))
  );
}

test("Conversation draws the conversation tree where the issue draws the tree", async () => {
  drawTree();
  const stage = drawAtBrowserEntry(CONVERSATION, issueDetails());
  await waitFor(() => expect(stage.container.querySelector(TREE)).not.toBeNull());
  expect(stage.queryByRole("group", { name: "Conversations" })).toBeNull();
  expect(stage.container.querySelector("[data-issue-body]")).toBeNull();
});

test("Conversation draws today's conversation where the reader keeps today's page", async () => {
  answerTodaysConversation();
  const stage = drawAtBrowserEntry(CONVERSATION, issueDetails());
  await waitFor(() =>
    expect(stage.getByRole("group", { name: "Conversations" })).toBeInTheDocument()
  );
  expect(stage.container.querySelector(TREE)).toBeNull();
  expect(stage.container.querySelector("[data-issue-body]")).toBeNull();
});

test("Conversation draws its loading line while the read that decides the tree is out", async () => {
  stubs.push(spyOn(api, "get").mockImplementation((() => new Promise(() => {})) as never));
  const stage = drawAtBrowserEntry(`${CONVERSATION}?conversation=tree`, {
    ...issueDetails(),
    parent: "CORE-0",
  });
  const line = await stage.findByRole("status", { name: PRESET_NAMES.conversation });
  expect(line).toHaveAttribute("aria-busy", "true");
  expect(stage.container.querySelector(TREE)).toBeNull();
  expect(stage.queryByRole("group", { name: "Conversations" })).toBeNull();
});

test("an address that names an item on Conversation still draws the outline", async () => {
  drawTree();
  stubs.push(commentGone());
  const stage = drawAtBrowserEntry(
    buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
    issueDetails()
  );
  await waitFor(() => expect(drawnSlot(stage)).toBe("the body"));
  expect(stage.container.querySelector(TREE)).toBeNull();
});
