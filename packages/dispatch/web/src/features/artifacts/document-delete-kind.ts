import { shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-store";
import {
  DOCUMENT_DELETE_KIND,
  type DocumentDeleteDecision,
  deleteConfirmedDocument,
  documentDeleteId,
} from "./document-delete-write";

export const documentDeleteWrite = defineWriteKind<DocumentDeleteDecision>({
  name: DOCUMENT_DELETE_KIND,
  kept: shape.record({
    id: shape.string,
    recoverable: shape.boolean,
    deleteCount: shape.optional(shape.number),
  }),
  resume: (decision, request, sent) => {
    if (request === null || documentDeleteId(request) !== decision.id) return undefined;
    const attempt = { attempted: sent };
    return (bounds) => deleteConfirmedDocument(decision, bounds, attempt);
  },
});
