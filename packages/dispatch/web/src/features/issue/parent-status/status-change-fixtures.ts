import type { Mock } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { answerRoute, isStatusChangeBody } from "../../../__tests__/send-answers";
import { ApiError, type WriteBounds } from "../../../api/client";
import type { StatusChangeAnswer, StatusChangeInput } from "../../../api/types";

interface Recorded {
  readonly status: number;
  readonly body: Record<string, unknown>;
}

const FIXTURES = join(
  import.meta.dir,
  "..",
  "..",
  "..",
  "..",
  "..",
  "..",
  "envoy",
  "internal",
  "dispatch",
  "api",
  "testdata",
  "status-change"
);

type StatusChangeFixture = "changed" | "conflict" | "conflict-midway" | "dry-run" | "stale";

const fixtureTexts = new Map<StatusChangeFixture, string>();

function recorded(name: StatusChangeFixture): Recorded {
  let text = fixtureTexts.get(name);
  if (text === undefined) {
    text = readFileSync(join(FIXTURES, `${name}.json`), "utf8");
    fixtureTexts.set(name, text);
  }
  return JSON.parse(text) as Recorded;
}

export function fixtureAnswer(name: "changed" | "dry-run"): StatusChangeAnswer {
  const { body, status } = recorded(name);
  if (status !== 200) throw new Error(`${name}.json holds a ${status}, not an answer`);
  return body as unknown as StatusChangeAnswer;
}

export function fixtureRefusal(name: "conflict" | "conflict-midway" | "stale"): ApiError {
  const { body, status } = recorded(name);
  return new ApiError(status, body as ConstructorParameters<typeof ApiError>[1]);
}

export type StatusChangeAnswerer = (
  key: string,
  input: StatusChangeInput,
  bounds: WriteBounds
) => Promise<StatusChangeAnswer>;

export const answerStatusChanges = (): Mock<StatusChangeAnswerer> =>
  answerRoute<StatusChangeAnswerer>("PATCH", "/api/v2/issues/*", isStatusChangeBody);
