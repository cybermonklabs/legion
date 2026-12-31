import { shape } from "../writes/tab-storage";
import type { KeptWrite } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";

const EARLIER_PATH = /^\/api\/v1(\/asks\/[^/]+\/instructed-rewrites)$/u;

const instructed = shape.record({ instructions: shape.string });

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  const { request } = kept;
  if (request?.method !== "POST" || !("body" in request) || !instructed(request.body)) {
    return undefined;
  }
  const [, path] = EARLIER_PATH.exec(request.path) ?? [];
  if (path === undefined) return undefined;
  return {
    ...kept,
    detail: request.body.instructions,
    kind: askRewriteWrite.name,
    request: { ...request, path: `/api/v2${path}` },
    ...(kept.sent ? { unseen: "elsewhere" } : {}),
  };
}

export const askRewriteWrite = defineWriteKind<string | null>({
  adopts: adoptEarlierWrite,
  draft: ({ detail }) => detail ?? undefined,
  kept: shape.nullable(shape.string),
  name: "ask-rewrite",
  recoverInIndicator: (instructions) => instructions !== null,
});
