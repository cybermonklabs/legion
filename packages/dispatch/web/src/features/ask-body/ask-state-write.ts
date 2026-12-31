import {
  answerAskRequest,
  declineAskRequest,
  type WriteRequest,
  writesAskState,
} from "../../api/client";
import { shape } from "../writes/tab-storage";
import type { KeptWrite } from "../writes/write-storage";
import { adoptPlainWrites, plainWrite } from "../writes/write-store";

const EARLIER_PATH = /^\/api\/v1\/asks\/([^/]+)\/(answer|decline)$/u;

const earlierAnswer = shape.record({ expected_edited_at: shape.nullable(shape.string) });
const earlierDecline = shape.record({ note: shape.optional(shape.string) });

const answered = shape.record({ state: shape.oneOf("answered"), text: shape.string });
const declined = shape.record({ reason: shape.string, state: shape.oneOf("declined") });

export function askStateText({ body, path }: WriteRequest): string | undefined {
  if (!writesAskState(path)) return undefined;
  if (answered(body)) return body.text;
  return declined(body) ? body.reason : undefined;
}

function requestOf(path: string, body: unknown): WriteRequest | undefined {
  const [, ask, act] = EARLIER_PATH.exec(path) ?? [];
  if (ask === undefined) return undefined;
  const id = decodeURIComponent(ask);
  if (act === "answer") return earlierAnswer(body) ? answerAskRequest(id, body) : undefined;
  if (!earlierDecline(body)) return undefined;
  return declineAskRequest(id, body.note === undefined ? {} : { reason: body.note });
}

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  const { request } = kept;
  if (kept.kind !== plainWrite.name || request?.method !== "POST" || !("body" in request)) {
    return undefined;
  }
  const taken = requestOf(request.path, request.body);
  return taken === undefined ? undefined : { ...kept, request: taken };
}

adoptPlainWrites(adoptEarlierWrite);
