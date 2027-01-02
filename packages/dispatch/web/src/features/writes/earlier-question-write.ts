import { shape } from "./tab-storage";
import type { KeptWrite } from "./write-storage";

const EARLIER_ANSWER = /^\/api\/v1\/asks\/([^/]+)\/answer$/u;

const fields = shape.record({});

export function adoptEarlierQuestionWrite(kept: KeptWrite): KeptWrite | undefined {
  const { request } = kept;
  if (request === null || !("body" in request) || !fields(request.body)) return undefined;
  const [, ask] = EARLIER_ANSWER.exec(request.path) ?? [];
  if (ask === undefined) return undefined;
  return {
    ...kept,
    carried: kept.carried === null ? null : "PUT",
    request: {
      body: { ...request.body, state: "answered" },
      method: "PUT",
      path: `/api/v2/asks/${ask}/state`,
    },
  };
}
