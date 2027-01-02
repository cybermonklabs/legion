import { describe, expect, test } from "bun:test";
import { ADDED, captured, withAddedApproval } from "../../test/approval-readers";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { answerErrors } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";

type Json = Record<string, unknown>;

function answering(body: unknown) {
  const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => Response.json(body) });
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);
  const requests = () => calls.map(({ method, url }) => `${method} ${url.pathname}${url.search}`);
  return { client, requests };
}

describe("the client's reads of approval answers", () => {
  // If this test fails because it is brittle, delete it.
  test("baseline HTTP reads tolerate approval additions", async () => {
    const reads = Object.entries(captured("v1-artifact.json"));
    expect(reads.map(([scenario]) => scenario).sort()).toEqual([
      "awaiting",
      "carried",
      "changes_requested",
      "draft",
      "own",
      "plan_review",
      "stale",
    ]);
    for (const [scenario, read] of reads) {
      const body = read as Json;
      for (const answer of [body, withAddedApproval(body)]) {
        const { client, requests } = answering(answer);
        expect<unknown>(await client.getArtifact(body["id"] as string), scenario).toEqual(answer);
        expect(requests()).toEqual([`GET /api/v1/artifacts/${body["id"] as string}`]);
      }
    }

    const events = Object.values(captured("events.json")) as Json[];
    const withProvenance = events.map((event) => ({
      ...event,
      payload: { ...(event["payload"] as Json), ...ADDED },
    }));
    for (const answer of [events, withProvenance]) {
      const { client, requests } = answering({
        items: answer,
        total: answer.length,
        limit: 50,
        offset: 0,
      });
      expect<unknown>(await client.getIssueEvents("READER-1", 0, 50)).toEqual(answer);
      expect(requests()).toEqual(["GET /api/v2/events?issue=READER-1&after_seq=0&limit=50"]);
    }
  });
});

const V1_ARTIFACT = "GET /api/v1/artifacts/{id}";
const V1_REVIEWS = "GET /api/v1/artifacts/{id}/reviews";
const V1_EVENTS = "GET /api/v1/issues/{key}/events";
const V2_ARTIFACT = "GET /api/v2/artifacts/{id}";
const V2_REVIEWS = "GET /api/v2/artifacts/{id}/reviews";
const CLOSED = "must NOT have additional properties";

describe("the published OpenAPI documents' verdicts on approval answers", () => {
  test("the baseline v1 document admits added approval members and the closed v2 document refuses them", () => {
    for (const name of ["v1-artifact.json", "v1-artifact-trees.json"]) {
      for (const [scenario, read] of Object.entries(captured(name))) {
        const body = read as Json;
        expect(answerErrors(V1_ARTIFACT, 200, body), `${name} ${scenario}`).toEqual([]);
        const added = withAddedApproval(body);
        expect(answerErrors(V1_ARTIFACT, 200, added), `${name} ${scenario}`).toEqual([]);
      }
    }
    for (const [scenario, list] of Object.entries(captured("v1-reviews.json"))) {
      const reviews = list as Json[];
      expect(answerErrors(V1_REVIEWS, 200, reviews), scenario).toEqual([]);
      const added = reviews.map((review) => ({ ...review, ...ADDED }));
      expect(answerErrors(V1_REVIEWS, 200, added), scenario).toEqual([]);
    }
    const answers = captured("write-answers.json") as Record<string, Json>;
    for (const [scenario, route] of [
      ["v1_reviews", "POST /api/v1/artifacts/{id}/reviews"],
      ["v1_version_reviews", "POST /api/v1/artifacts/{id}/versions/{number}/reviews"],
      ["v1_plan_reviews", "POST /api/v1/artifacts/{id}/plan-reviews"],
    ] as const) {
      const review = answers[scenario] as Json;
      expect(answerErrors(route, 201, review), scenario).toEqual([]);
      expect(answerErrors(route, 201, { ...review, ...ADDED }), scenario).toEqual([]);
    }
    const events = Object.values(captured("events.json"));
    expect(answerErrors(V1_EVENTS, 200, events)).toEqual([]);

    for (const [scenario, read] of Object.entries(captured("v2-artifact.json"))) {
      const body = read as Json;
      expect(answerErrors(V2_ARTIFACT, 200, body), scenario).toEqual([]);
      const refused = answerErrors(V2_ARTIFACT, 200, {
        ...body,
        approval: { ...(body["approval"] as Json), carried_from_version: 1 },
      });
      expect(refused, scenario).toContain(`/approval ${CLOSED}`);
    }
    for (const [scenario, read] of Object.entries(captured("v2-reviews.json"))) {
      const page = read as Json & { items: Json[] };
      expect(answerErrors(V2_REVIEWS, 200, page), scenario).toEqual([]);
      const refused = answerErrors(V2_REVIEWS, 200, {
        ...page,
        items: page.items.map((review) => ({ ...review, carried_from_version: null })),
      });
      expect(refused, scenario).toContain(`/items/0 ${CLOSED}`);
    }
    for (const [scenario, route] of [
      ["v2_reviews", "POST /api/v2/artifacts/{id}/reviews"],
      ["v2_plan_reviews", "POST /api/v2/artifacts/{id}/plan-reviews"],
    ] as const) {
      const review = answers[scenario] as Json;
      expect(answerErrors(route, 201, review), scenario).toEqual([]);
      const added = { ...review, carried_from_version: null };
      expect(answerErrors(route, 201, added), scenario).toEqual([`/ ${CLOSED}`]);
    }
  });
});
