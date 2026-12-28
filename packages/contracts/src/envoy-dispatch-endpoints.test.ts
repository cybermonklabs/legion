import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import { DISPATCH_ENDPOINT_BODIES } from "./envoy-dispatch-endpoints";
import { type DispatchEndpoint, ENVOY_DISPATCH_ENDPOINTS } from "./envoy-native-subjects";

interface Row {
  readonly endpoint: DispatchEndpoint;
  readonly name: string;
  readonly body: unknown;
  readonly read?: unknown;
}

const vectors = JSON.parse(
  readFileSync(
    path.join(import.meta.dir, "../fixtures/envoy-native/dispatch-endpoints.json"),
    "utf8"
  )
) as Record<
  "requests" | "refused_requests" | "answers" | "refused_answers" | "widened_answers",
  Row[]
>;

const request = (endpoint: DispatchEndpoint): z.ZodType =>
  z.union(DISPATCH_ENDPOINT_BODIES[endpoint].requests);
const answer = (endpoint: DispatchEndpoint): z.ZodType => DISPATCH_ENDPOINT_BODIES[endpoint].answer;

test("the shared bodies hold a request, an answer and a refusal of each for every endpoint", () => {
  for (const section of ["requests", "refused_requests", "answers", "refused_answers"] as const) {
    expect(new Set(vectors[section].map(({ endpoint }) => endpoint)), section).toEqual(
      new Set(ENVOY_DISPATCH_ENDPOINTS)
    );
  }
});

test("each shared body reads back as itself, without the fields its reader does not know", () => {
  for (const { endpoint, name, body } of vectors.requests) {
    expect<unknown>({ endpoint, name, body: request(endpoint).parse(body) }).toEqual({
      endpoint,
      name,
      body,
    });
  }
  for (const { endpoint, name, body, read = body } of [
    ...vectors.answers,
    ...vectors.widened_answers,
  ]) {
    expect<unknown>({ endpoint, name, body: answer(endpoint).parse(body) }).toEqual({
      endpoint,
      name,
      body: read,
    });
  }
});

test("each refused body is refused", () => {
  for (const { endpoint, name, body } of vectors.refused_requests) {
    expect({ endpoint, name, read: request(endpoint).safeParse(body).success }).toEqual({
      endpoint,
      name,
      read: false,
    });
  }
  for (const { endpoint, name, body } of vectors.refused_answers) {
    expect({ endpoint, name, read: answer(endpoint).safeParse(body).success }).toEqual({
      endpoint,
      name,
      read: false,
    });
  }
});
