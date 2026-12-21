// The answers a test's fake Dispatch serves (`routeAnswer`) and the answers the keyed-write table
// drives each write against (`instance`), both read from the OpenAPI documents the server
// generates (`test/route-answers.ts`): a stub's answer is one its route declares, and the table's
// answers leave no branch of a route's answer untried. `dispatch-write-rows.test.ts` drives every
// keyed write with them.
import { describe, expect, test } from "bun:test";
import {
  answerErrors,
  answersOf,
  instance,
  leastAnswerFor,
  routeAnswer,
  routeOf,
} from "../../test/route-answers";
import { WRITE_ROWS } from "../dispatch-write-rows";

describe("a stub's answer names only members its route declares (routeAnswer)", () => {
  test("a member the route does not declare is refused, naming it", () => {
    expect(() =>
      routeAnswer("PATCH /api/v1/issues/{key}", { key: "DSP-1", artifacts: [] })
    ).toThrow("names artifacts, which the route does not declare");
    expect(() =>
      routeAnswer("POST /api/v1/issues/{key}/artifacts", { artifact: { id: "a", sha: "x" } })
    ).toThrow("names artifact.sha, which the route does not declare");
  });

  // A reply route answers the reply it made or the delivery it settled (`oneOf`), so a member of
  // either branch is the route's, and an answer is one branch: a member no branch declares, or
  // members of two branches together, is no answer the route gives.
  test("a member a union's second branch declares is the route's, and a member no branch declares is refused", () => {
    const reply = "POST /api/v1/messages/{id}/reply";
    const delivery = routeAnswer(reply, { message_id: "message-1", state: "accepted" }, 200);
    expect(delivery).toMatchObject({ message_id: "message-1", state: "accepted" });
    expect(answerErrors(reply, 200, delivery)).toEqual([]);
    expect(() => routeAnswer(reply, { message_id: "message-1", sent_to: "x" }, 200)).toThrow(
      "names sent_to, which the route does not declare"
    );
    expect(() => routeAnswer(reply, { message_id: "message-1", body: "Shipped." }, 200)).toThrow(
      "which the route does not declare"
    );
  });
});

describe("the answers the table drives each write against (instance)", () => {
  // The table drives each branch of an answer's union apart (`answersOf` splits the top), and
  // `instance` writes one answer, so a union of two branches below the top would leave one branch
  // untried by every row: it is refused, naming it, and a member that is a value or null is not.
  test("a union of two branches below an answer's top is refused, and a nullable member is not", () => {
    const answer = (target: Record<string, unknown>) => ({
      type: "object",
      required: ["target"],
      properties: { target },
    });
    expect(() =>
      instance(answer({ oneOf: [{ type: "string" }, { type: "integer" }] }), "least")
    ).toThrow("a union of 2 branches below an answer's top");
    expect(instance(answer({ anyOf: [{ type: "string" }, { type: "null" }] }), "most")).toEqual({
      target: "x",
    });
    expect(instance(answer({ anyOf: [{ type: "string" }, { type: "null" }] }), "least")).toEqual({
      target: null,
    });
  });
});

describe("a stub's answer to a keyed write is one its route declares (routeAnswer)", () => {
  const comments = "POST /api/v1/issues/{key}/comments";

  test("the stub's members are laid over the route's least answer, which its row reads", () => {
    const answer = routeAnswer(comments, { id: "comment-1", body: "Shipped." });
    expect(answer).toMatchObject({ id: "comment-1", body: "Shipped.", issue_key: null });
    expect(answerErrors(comments, 201, answer)).toEqual([]);
    expect(WRITE_ROWS.comment.safeParse(answer).success).toBe(true);
    const upload = routeAnswer("POST /api/v1/issues/{key}/artifacts", {
      artifact: { id: "artifact-1", slug: "shot-png" },
    });
    expect(upload).toMatchObject({
      artifact: { id: "artifact-1", slug: "shot-png", name: "x" },
      version: { number: 1 },
    });
  });

  test("a member in a form its route does not answer is refused, naming it", () => {
    expect(() =>
      routeAnswer("PATCH /api/v1/issues/{key}", { key: "DSP-1", components: [] })
    ).toThrow("/components must be object");
    expect(() => routeAnswer(comments, { id: 1 })).toThrow("/id must be string");
  });

  test("a route that declares two 2xx statuses needs the one served", () => {
    expect(() => routeAnswer("POST /api/v1/issues", { key: "DSP-1" })).toThrow(
      "declares the 2xx statuses 200, 201"
    );
    expect(routeAnswer("POST /api/v1/issues", { key: "DSP-1" }, 201)).toMatchObject({
      key: "DSP-1",
    });
  });
});

describe("fixtures for Dispatch API v2", () => {
  const update = "POST /api/v2/issues/{key}/plan-updates";

  test("finds the concrete write route and builds its declared success answer", () => {
    const path = "/api/v2/issues/DSP-1/plan-updates";
    expect(routeOf("POST", path)).toBe(update);
    expect(routeOf("PATCH", path)).toBeUndefined();
    const answer = leastAnswerFor("POST", path);
    if (answer === undefined) throw new Error(`No answer for ${update}`);
    expect(answer.status).toBe(200);
    expect(answer.body).toMatchObject({ event: { id: 1, seq: 1, notify: false } });
    expect(answerErrors(update, answer.status, answer.body)).toEqual([]);
    expect(WRITE_ROWS.planUpdate.safeParse(answer.body).success).toBe(true);
  });

  test("overlays declared event fields and refuses an unknown nested field", () => {
    const answer = routeAnswer(update, { event: { id: 42, type: "plan.updated" } });
    expect(answer).toMatchObject({ event: { id: 42, type: "plan.updated", seq: 1 } });
    expect(() => routeAnswer(update, { event: { recipient: "session-1" } })).toThrow(
      "names event.recipient, which the route does not declare"
    );
  });

  test("builds the most instance through nested v2-only component references", () => {
    const history = "GET /api/v2/issues/{key}/plan-updates";
    const [answer] = answersOf(history);
    if (answer === undefined) throw new Error(`No answer for ${history}`);
    const body = instance(answer.schema, "most", history);
    expect(body).toMatchObject({
      items: [{ changes: [{ from: { item_id: "x" }, to: { item_id: "x" } }] }],
    });
    expect(answerErrors(history, answer.status, body)).toEqual([]);
  });
});
