import { shape } from "./tab-storage";
import type { KeptWrite } from "./write-storage";

const EARLIER_ACT = /^\/api\/v1(\/asks\/[^/]+)\/(answer|asked-of|decline)$/u;
const EARLIER_QUESTION = /^\/api\/v1(\/(?:artifacts|issues)\/[^/]+\/asks)$/u;

const fields = shape.record({});
const noted = shape.record({ note: shape.string });

export function adoptEarlierQuestionWrite(kept: KeptWrite): KeptWrite | undefined {
  const { request } = kept;
  if (request === null || !("body" in request) || !fields(request.body)) return undefined;
  const { body } = request;
  const [, asks] = EARLIER_QUESTION.exec(request.path) ?? [];
  if (asks !== undefined) return { ...kept, request: { ...request, path: `/api/v2${asks}` } };
  const [, ask, act] = EARLIER_ACT.exec(request.path) ?? [];
  if (ask === undefined) return undefined;
  if (act === "asked-of") {
    return {
      ...kept,
      carried: null,
      keyed: true,
      request: { body, method: "PATCH", path: `/api/v2${ask}` },
      ...(kept.sent ? { unseen: "elsewhere" } : {}),
    };
  }
  return {
    ...kept,
    carried: kept.carried === null ? null : "PUT",
    request: {
      body:
        act === "answer"
          ? { ...body, state: "answered" }
          : { ...(noted(body) ? { reason: body.note } : {}), state: "declined" },
      method: "PUT",
      path: `/api/v2${ask}/state`,
    },
  };
}
