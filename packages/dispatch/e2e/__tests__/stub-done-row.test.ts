/** The layout sweep's Done row (`layout-rule.stub.e2e.ts`, route `done`) as its list in
 *  e2e/stub/answers/rows/layout-rule.ts serves it: the six reads Done sends beside the shell's once
 *  it opens the answered ask of 160-character options (`answered-opened`, e2e/layout-routes.ts),
 *  each as the page writes it, answered what the layout stress state writes. */
import { describe, expect, test } from "bun:test";

import { ANSWERS_OPTIONS, ANSWERS_TITLE } from "../layout-seed-texts";
import { stress } from "../stub/answers/inventory/layout-stress";
import { createRowMatcher, type MatchOutcome } from "../stub/answers/match";
import { READS_ROUTE } from "../stub/answers/reference-reads";
import { layoutStressState } from "../stub/answers/states/layout-stress";

const FILE = "layout-rule.stub.e2e.ts";
const TITLE = "done breaks no layout rule from 360 to 1920 px @pr";
const ORIGIN = "http://127.0.0.1:4319";
const ids = layoutStressState.fixed;
const asker = stress(1);

/** What the Done row's matcher answers a GET of `path` with: its status and JSON body. */
function served(path: string): { readonly status: number; readonly body: unknown } {
  const matcher = createRowMatcher({ file: FILE, title: TITLE });
  const outcome: MatchOutcome = matcher.match({ method: "GET", url: `${ORIGIN}${path}` });
  if (outcome.kind !== "answer") {
    throw new Error(`GET ${path}: expected an answer, got ${JSON.stringify(outcome)}`);
  }
  if (outcome.answer.format !== "json") throw new Error(`GET ${path}: expected a JSON answer`);
  expect(matcher.failures()).toEqual([]);
  return { status: outcome.answer.status, body: outcome.answer.body };
}

describe("the Done row", () => {
  test("the answered ask it opens comes in the read of several records, with its three options, the reader's answer and its follower", () => {
    const read = `/api/v1/asks/${ids.askCore6221}`;
    const { status, body } = served(`${READS_ROUTE}?${new URLSearchParams({ read })}`);
    expect(status).toBe(200);
    expect(body).toMatchObject({
      total: 1,
      offset: 0,
      items: [
        {
          read,
          status: 200,
          body: {
            ask: {
              id: ids.askCore6221,
              issue_key: "CORE-6221",
              author: {
                kind: "session",
                id: asker.session_id,
                origin: { session_title: asker.title },
              },
              state: "answered",
              options: ANSWERS_OPTIONS.map((label, index) => ({ id: `b${index + 2}`, label })),
              answer: { id: "b5", user: "alice", selected: [ANSWERS_OPTIONS[1]] },
            },
            answers: [{ user: "alice", selected: [ANSWERS_OPTIONS[1]] }],
            followers: [{ session_id: asker.session_id }],
            claimant: null,
            route: null,
          },
        },
      ],
    });
    expect(body).not.toHaveProperty(["items", 0, "body", "ask", "waiting_on"]);
  });

  test("its issue, whose one document is an empty spec", () => {
    const { status, body } = served("/api/v1/issues/CORE-6221");
    expect(status).toBe(200);
    expect(body).toMatchObject({
      key: "CORE-6221",
      title: ANSWERS_TITLE,
      primary_artifact_id: ids.specCore6221,
    });
  });

  test("that spec's text, empty at its first version", () => {
    const { status, body } = served(`/api/v1/artifacts/${ids.specCore6221}/text`);
    expect(status).toBe(200);
    expect(body).toEqual({
      markdown: "",
      token: "sha256:925349f76e707d50c17e6ce368d14aa56c35b196bf975fc0dc26bd29ac969bcb",
      unsettled: false,
      version: 1,
      delete_count: 0,
    });
  });

  test("the state of the session that asked it", () => {
    const { status, body } = served(
      `/api/v1/agents/states?${new URLSearchParams({ id: asker.session_id })}`
    );
    expect(status).toBe(200);
    expect(body).toMatchObject({
      items: [{ session_id: asker.session_id, title: asker.title, state: "live", last_seen: null }],
      total: 1,
    });
  });

  test("the reader's Agree marks on the three asks it lists, by their ids in sorted order: none", () => {
    const ask = [ids.askCore6221, ids.tableAskCore1, ids.shipAsk].sort().join(",");
    const query = new URLSearchParams({ ask, limit: "200", offset: "0" });
    const { status, body } = served(`/api/v1/me/agreements?${query}`);
    expect(status).toBe(200);
    expect(body).toEqual({ rows: [], total: 0, limit: 200, offset: 0 });
  });

  test("the replies the reader dismissed: none", () => {
    const query = new URLSearchParams({ kind: "reply,agent", state: "dismissed" });
    const { status, body } = served(`/api/v1/me/replies?${query}`);
    expect(status).toBe(200);
    expect(body).toMatchObject({ rows: [], total: 0, limit: 200, offset: 0 });
  });
});
