import { shape } from "../writes/tab-storage";
import { defineWriteKind, plainWrite } from "../writes/write-kind";
import type { KeptWrite } from "../writes/write-storage";

const PATH = /^\/api\/v2\/asks\/[^/]+\/instructed-rewrites$/u;

const instructed = shape.record({ instructions: shape.string });

function adoptEarlierWrite(kept: KeptWrite): KeptWrite | undefined {
  const { request } = kept;
  if (kept.kind !== plainWrite.name || request?.method !== "POST" || !PATH.test(request.path)) {
    return undefined;
  }
  if (!("body" in request) || !instructed(request.body)) return undefined;
  return {
    ...kept,
    detail: request.body.instructions,
    kind: askRewriteWrite.name,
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
