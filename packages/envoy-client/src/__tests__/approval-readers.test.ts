// The reads of a document's approval and reviews that this client and the CLI and plugins built on
// it make (T5 of the approval reader inventory, `packages/contracts/src/approval-readers.test.ts`),
// and the two published OpenAPI documents' verdicts on those answers (C8 and C9), replayed over
// what Dispatch's own routes answered (`packages/contracts/fixtures/approval-readers`, which
// `TestTheApprovalReaderFixturesAreThisBuildsAnswers` in `packages/envoy/internal/dispatch/api`
// captures). No answer here is written by hand: each is a captured one, or a captured one with
// members a later Dispatch may add laid over it.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { Ajv2020 } from "ajv/dist/2020";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { answerErrors } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";

type Json = Record<string, unknown>;

/** One captured fixture's answers, by scenario. */
function captured(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(
      new URL(`../../../contracts/fixtures/approval-readers/${name}`, import.meta.url),
      "utf8"
    )
  ) as Record<string, unknown>;
}

/** Members a later Dispatch may add to an approval or a review: the source version of a carried
 *  approval, the verdict on the latest version, and one no release names yet. */
const ADDED = {
  carried_from_version: 1,
  current_sha256: "a".repeat(64),
  digest_owed: false,
  a_member_no_release_names: { nested: [1, "two", null] },
};

/** `body`, a document's read, with ADDED on its approval and a member no release names on the
 *  document. */
function withAddedApproval(body: Json): Json {
  return {
    ...body,
    another_member_no_release_names: true,
    approval: { ...(body.approval as Json), ...ADDED },
  };
}

/** A client of a fake Dispatch that answers every request with `body`, and each request the client
 *  sent, as `METHOD path?query`. */
function answering(body: unknown) {
  const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => Response.json(body) });
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);
  const requests = () => calls.map(({ method, url }) => `${method} ${url.pathname}${url.search}`);
  return { client, requests };
}

describe("the approval reader inventory's client reads (T5)", () => {
  // `getArtifact` and `getIssueEvents` parse JSON and cast it: every member Dispatch sends reaches
  // the caller, and none is refused. So each document read of `v1-artifact.json`, in every
  // approval state, and each event of `events.json` reads as Dispatch sent it, and so does each
  // with members a later Dispatch may add, on the approval, on the document and on an event's
  // payload.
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
        expect<unknown>(await client.getArtifact(body.id as string), scenario).toEqual(answer);
        expect(requests()).toEqual([`GET /api/v1/artifacts/${body.id as string}`]);
      }
    }

    const events = Object.values(captured("events.json")) as Json[];
    const withProvenance = events.map((event) => ({
      ...event,
      payload: { ...(event.payload as Json), ...ADDED },
    }));
    for (const answer of [events, withProvenance]) {
      const { client, requests } = answering(answer);
      expect<unknown>(await client.getIssueEvents("READER-1", 0, 50)).toEqual(answer);
      expect(requests()).toEqual(["GET /api/v1/issues/READER-1/events?after=0&limit=50"]);
    }
  });
});

// The v2 document's schemas close every object (`additionalProperties: false`); the v1 document's
// do not. Read by a JSON Schema validator the way `test/route-answers.ts` reads the v1 document.
const v2Document = JSON.parse(
  readFileSync(
    new URL("../../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url),
    "utf8"
  )
) as Json;
const v2 = new Ajv2020({ allErrors: true, strict: false, validateFormats: false });
v2.addSchema({ $id: "dispatch-v2", ...v2Document });

/** Each way `body` is not an answer the v2 document declares for `route` with `status`. */
function v2AnswerErrors(route: string, status: number, body: unknown): string[] {
  const [method, path] = route.split(" ") as [string, string];
  const pointer = path.replaceAll("~", "~0").replaceAll("/", "~1");
  const answer = `${pointer}/${method.toLowerCase()}/responses/${status}`;
  const validate = v2.getSchema(`dispatch-v2#/paths/${answer}/content/application~1json/schema`);
  if (validate === undefined) throw new Error(`the v2 document declares no ${route} ${status}`);
  if (validate(body)) return [];
  return (validate.errors ?? []).map((error) => `${error.instancePath || "/"} ${error.message}`);
}

const V1_ARTIFACT = "GET /api/v1/artifacts/{id}";
const V1_REVIEWS = "GET /api/v1/artifacts/{id}/reviews";
const V1_EVENTS = "GET /api/v1/issues/{key}/events";
const V2_ARTIFACT = "GET /api/v2/artifacts/{id}";
const V2_REVIEWS = "GET /api/v2/artifacts/{id}/reviews";
/** Ajv's words for a member a closed object does not declare. */
const CLOSED = "must NOT have additional properties";

describe("the published OpenAPI documents' verdicts on approval answers (C8, C9)", () => {
  // Each captured answer this test reads is one its version's document declares: the v1 document
  // holds `v1-artifact.json`, `v1-artifact-trees.json`, `v1-reviews.json`, `events.json` and the
  // three /api/v1 review routes' answers of `write-answers.json`, and the v2 document holds
  // `v2-artifact.json`, `v2-reviews.json` and the two /api/v2 review routes' answers. A member a
  // later Dispatch adds to an approval or a review is one the v1 document still admits, since its
  // objects take members they do not name, and one the v2 document refuses, since each of its
  // objects is closed: a client that validated against the old v2 document would refuse that
  // answer, which is why the change that sends such a member declares it in both documents in the
  // same change.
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
      expect(v2AnswerErrors(V2_ARTIFACT, 200, body), scenario).toEqual([]);
      const refused = v2AnswerErrors(V2_ARTIFACT, 200, {
        ...body,
        approval: { ...(body.approval as Json), carried_from_version: 1 },
      });
      expect(refused, scenario).toContain(`/approval ${CLOSED}`);
    }
    for (const [scenario, read] of Object.entries(captured("v2-reviews.json"))) {
      const page = read as Json & { items: Json[] };
      expect(v2AnswerErrors(V2_REVIEWS, 200, page), scenario).toEqual([]);
      const refused = v2AnswerErrors(V2_REVIEWS, 200, {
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
      expect(v2AnswerErrors(route, 201, review), scenario).toEqual([]);
      const added = { ...review, carried_from_version: null };
      expect(v2AnswerErrors(route, 201, added), scenario).toEqual([`/ ${CLOSED}`]);
    }
  });
});
