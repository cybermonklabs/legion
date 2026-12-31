import type { WriteRequest } from "../../api/client";
import { shape } from "../writes/tab-storage";

const STATE_PATH = /^\/api\/v2\/asks\/[^/]+\/state$/u;

const answered = shape.record({ state: shape.oneOf("answered"), text: shape.string });
const declined = shape.record({ reason: shape.string, state: shape.oneOf("declined") });

export function askStateText({ body, path }: WriteRequest): string | undefined {
  if (!STATE_PATH.test(path)) return undefined;
  if (answered(body)) return body.text;
  return declined(body) ? body.reason : undefined;
}
