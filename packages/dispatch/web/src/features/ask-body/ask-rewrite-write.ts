import { shape } from "../writes/tab-storage";
import { type KeptWrite, refusedOutright } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";

const EARLIER_PATH = /^\/api\/v[12](\/asks\/[^/]+)\/(?:instructed-)?rewrites$/u;

const instructed = shape.record({ instructions: shape.string });

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  const { request } = kept;
  if (request?.method !== "POST" || "form" in request) return undefined;
  const [, ask] = EARLIER_PATH.exec(request.path) ?? [];
  if (ask === undefined) return undefined;
  const { body } = request;
  if (body !== undefined && !instructed(body)) return undefined;
  const decided = kept.unseen === undefined && refusedOutright(kept.state);
  return {
    ...kept,
    carried: kept.carried === null ? null : "PUT",
    detail: body?.instructions ?? null,
    kind: askRewriteWrite.name,
    request: { ...request, method: "PUT", path: `/api/v2${ask}/rewrite` },
    ...(kept.sent && !decided ? { unseen: "elsewhere" } : {}),
  };
}

export const askRewriteWrite = defineWriteKind<string | null>({
  adopts: adoptEarlierWrite,
  draft: ({ detail }) => detail ?? undefined,
  kept: shape.nullable(shape.string),
  name: "ask-rewrite",
  recoverInIndicator: (instructions) => instructions !== null,
});
