import type { AskRewriteAnswer } from "../../api/types";
import { shape } from "../writes/tab-storage";
import type { KeptWrite } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";

const EARLIER_PATH = /^\/api\/v1(\/asks\/[^/]+\/instructed-rewrites)$/u;

const RETURNED = "ask-rewrite-returned-instructions";

const instructed = shape.record({ instructions: shape.string });

export function returnedInstructionsKey(askId: string): readonly [string, string] {
  return [RETURNED, askId];
}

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
  opened: (client, writes) => {
    client.setQueryDefaults([RETURNED], { gcTime: Number.POSITIVE_INFINITY });
    writes.onOutcome((outcome) => {
      if (outcome.kind !== "landed" || !outcome.write.resumed) return;
      const { detail: instructions, kind } = outcome.write;
      if (kind !== askRewriteWrite.name || typeof instructions !== "string") return;
      const answer = outcome.answer as AskRewriteAnswer | null;
      if (answer === null || answer.started) return;
      if (answer.rewrite.instructions === instructions) return;
      client.setQueryData(returnedInstructionsKey(answer.ask_id), instructions);
    });
  },
  recoverInIndicator: (instructions) => instructions !== null,
});
