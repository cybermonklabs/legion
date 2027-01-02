import { expect, test } from "bun:test";

import type { Result } from "../../web/src/api/paths";
import { offContract } from "./contract";
import { type Answer, type Ask, respond } from "./endpoint";
import { doneEndpoints } from "./endpoints/done";
import { type AskThread, type Issue, person, type World, world } from "./world";

function ask(target: string): Ask {
  const url = new URL(target, "http://fake.test");
  return {
    body: null,
    headers: new Headers(),
    method: "GET",
    path: url.pathname,
    query: url.searchParams,
  };
}

function issue(key: string, labels?: readonly string[]): Issue {
  return {
    key,
    project: "CORE",
    title: `Issue ${key}`,
    ...(labels === undefined ? {} : { labels }),
  };
}

function answered(id: string, on: Issue, at: string, by = "alice"): AskThread {
  return {
    answer: { by, selected: ["Ship"] },
    at,
    author: { id: "session-a", kind: "session" },
    id,
    issue: on,
    options: ["Ship", "Hold"],
    question: `Ship ${id}?`,
    readThrough: null,
    replies: [],
  };
}

const FRONTEND = issue("CORE-1", ["Frontend", "ops"]);
const PLAIN = issue("CORE-2");
const SHOUTED = issue("CORE-3", ["FRONTEND"]);

function doneWorld(): World {
  return world({
    signedInAs: person("alice"),
    threads: [
      answered("ask-1", FRONTEND, "2026-01-01T00:00:01.000Z"),
      answered("ask-2", PLAIN, "2026-01-01T00:00:02.000Z"),
      answered("ask-3", SHOUTED, "2026-01-01T00:00:03.000Z"),
      answered("ask-4", FRONTEND, "2026-01-01T00:00:04.000Z", "bob"),
    ],
  });
}

function answerOf(target: string): Answer {
  const answer = respond(doneEndpoints, doneWorld(), ask(target));
  if ("unanswered" in answer) throw new Error(`${target}: ${answer.unanswered}`);
  return answer;
}

type AnswersPage = Result<"/api/v2/me/answers", "get">;

function answersPage(target: string): AnswersPage {
  const answer = answerOf(target);
  const off = offContract("GET", "/api/v2/me/answers", answer.status, answer.body);
  if (answer.status !== 200 || off !== undefined)
    throw new Error(`${target}: ${off ?? answer.status}`);
  const page: AnswersPage = answer.body as AnswersPage;
  return page;
}

function askIds(target: string): string[] {
  return (answersPage(target).items ?? []).map((item) => item.ask_id);
}

function refusedCode(target: string): { code: unknown; status: number } {
  const { body, status } = answerOf(target);
  return {
    code: typeof body === "object" && body !== null && "code" in body ? body.code : undefined,
    status,
  };
}

test("the fake's answers list the person's own answers newest first, each with its issue's labels, and fit the contract", () => {
  const page = answersPage("/api/v2/me/answers?limit=50&offset=0");
  expect((page.items ?? []).map((item) => [item.ask_id, item.labels])).toEqual([
    ["ask-3", ["FRONTEND"]],
    ["ask-2", []],
    ["ask-1", ["Frontend", "ops"]],
  ]);
  expect(page.total).toBe(3);
});

test("the fake's answers under labels keep what carries every one whatever its case, as the server's do", () => {
  expect(askIds("/api/v2/me/answers?label=frontend")).toEqual(["ask-3", "ask-1"]);
  expect(askIds("/api/v2/me/answers?label=FrontEnd&label=OPS")).toEqual(["ask-1"]);
  expect(askIds("/api/v2/me/answers?label=backend")).toEqual([]);
  expect(answersPage("/api/v2/me/answers?label=frontend&limit=1").total).toBe(2);
});

test("the fake refuses an empty or too long label, or too many, as LABELS_INPUT on both of Done's reads", () => {
  const many = Array.from({ length: 21 }, (_, index) => `label=l${index}`).join("&");
  for (const query of ["label=%20", `label=${"x".repeat(41)}`, many]) {
    for (const path of ["/api/v2/me/answers?", "/api/v2/me/threads?state=dismissed&"]) {
      expect(refusedCode(`${path}${query}`)).toEqual({ code: "LABELS_INPUT", status: 400 });
    }
  }
  expect(askIds(`/api/v2/me/answers?label=repo:${"o".repeat(39)}/${"r".repeat(100)}`)).toEqual([]);
});

test("the fake's dismissed threads answer an empty page of the contract's shape, under a label too, and model only state=dismissed", () => {
  const answer = answerOf(
    "/api/v2/me/threads?kind=reply&kind=agent&limit=200&state=dismissed&label=frontend"
  );
  expect(answer.body).toEqual({
    as_of: doneWorld().at,
    items: [],
    limit: 200,
    offset: 0,
    total: null,
  });
  expect(offContract("GET", "/api/v2/me/threads", 200, answer.body)).toBeUndefined();
  expect(respond(doneEndpoints, doneWorld(), ask("/api/v2/me/threads?state=inbox"))).toEqual({
    unanswered: "expected state=dismissed, got inbox",
  });
});

test("the fake answers the read of Agree marks, which Done sends for its decisions, with none", () => {
  const answer = answerOf("/api/v1/me/agreements?ask=ask-1&ask=ask-2&limit=200&offset=0");
  expect(answer.body).toEqual({ limit: 200, offset: 0, rows: [], total: 0 });
  expect(offContract("GET", "/api/v1/me/agreements", 200, answer.body)).toBeUndefined();
});
