import { shape } from "../writes/tab-storage";
import type { KeptRequest, KeptWrite } from "../writes/write-storage";
import { defineWriteKind, plainWrite } from "../writes/write-store";
import { type DocumentDeleteDecision, deleteConfirmedDocument } from "./document-delete-write";

function documentDeleteId(request: Pick<KeptRequest, "method" | "path">): string | undefined {
  const encoded =
    request.method === "DELETE"
      ? /^\/api\/v1\/artifacts\/([^/?#]+)$/u.exec(request.path)?.[1]
      : undefined;
  if (encoded === undefined) return undefined;
  try {
    return decodeURIComponent(encoded);
  } catch {
    return undefined;
  }
}

export const documentDeleteWrite = defineWriteKind<DocumentDeleteDecision>({
  name: "document-delete",
  kept: shape.record({
    id: shape.string,
    recoverable: shape.boolean,
    owner: shape.optional(
      shape.record({ kind: shape.oneOf("issue", "project"), key: shape.string })
    ),
    deleteCount: shape.optional(shape.number),
  }),
  resume: (decision, request, sent) => {
    if (request === null || documentDeleteId(request) !== decision.id) return undefined;
    const attempt = { attempted: sent };
    return (bounds) => deleteConfirmedDocument(decision, bounds, attempt);
  },
});

export function normalizeSavedDocumentDelete(saved: KeptWrite): KeptWrite {
  if (saved.kind !== plainWrite.name || saved.request === null) return saved;
  const id = documentDeleteId(saved.request);
  return id === undefined
    ? saved
    : { ...saved, kind: documentDeleteWrite.name, detail: { id, recoverable: false } };
}
