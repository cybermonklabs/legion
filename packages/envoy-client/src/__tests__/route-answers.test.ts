import { describe, expect, test } from "bun:test";
import { answerErrors, instance, routeAnswer } from "../../test/route-answers";

describe("a stub's answer names only members its route declares (routeAnswer)", () => {
  test("a member the route does not declare is refused, naming it", () => {
    expect(() =>
      routeAnswer("PATCH /api/v1/issues/{key}", { key: "DSP-1", artifacts: [] })
    ).toThrow("names artifacts, which the route does not declare");
    expect(() =>
      routeAnswer("POST /api/v1/issues/{key}/artifacts", { artifact: { id: "a", sha: "x" } })
    ).toThrow("names artifact.sha, which the route does not declare");
  });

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

  test("a member in a form its route does not answer is refused, naming it", () => {
    expect(() =>
      routeAnswer("PATCH /api/v1/issues/{key}", { key: "DSP-1", components: [] })
    ).toThrow("/components must be object");
    expect(() => routeAnswer(comments, { id: 1 })).toThrow("/id must be string");
  });
});
