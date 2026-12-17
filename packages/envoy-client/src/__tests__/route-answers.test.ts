// The answers a test's fake Dispatch serves (`routeAnswer`) and the answers the keyed-write table
// drives each write against (`instance`), both read from the OpenAPI documents the server
// generates (`test/route-answers.ts`): a stub's answer is one its route declares, and the table's
// answers leave no branch of a route's answer untried. `dispatch-write-rows.test.ts` drives every
// keyed write with them.
import { describe, expect, test } from "bun:test";
import { answerErrors, instance, routeAnswer } from "../../test/route-answers";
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

  // A union's discriminator overlay declares its state as values alone, with no type
  // (`keyedMembers`, packages/envoy/internal/dispatch/api/openapi.go), and an `allOf` lays that
  // overlay over the branch: the instance is the value, in its own type, and never an object.
  test("a schema of values alone is one of its values, also where an allOf lays it over a branch", () => {
    expect(instance({ enum: ["pending"] }, "least")).toBe("pending");
    expect(instance({ enum: [2, 3] }, "most")).toBe(2);
    expect(instance({ enum: [false] }, "most")).toBe(false);
    expect(instance({ enum: [null, "set"] }, "least")).toBeNull();
    expect(instance({ enum: [null, "set"] }, "most")).toBe("set");
    const branch = {
      allOf: [
        { type: "object", required: ["state"], properties: { state: { type: "string" } } },
        { type: "object", required: ["state"], properties: { state: { enum: ["pending"] } } },
      ],
    };
    for (const extent of ["least", "most"] as const) {
      expect(instance(branch, extent)).toEqual({ state: "pending" });
    }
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
