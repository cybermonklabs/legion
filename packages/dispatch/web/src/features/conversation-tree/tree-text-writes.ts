import type { KeptWrite } from "../writes/write-storage";
import { defineWriteKind } from "../writes/write-store";

const EARLIER_LABELS = new Set(["Save the words", "Undo"]);
const POSTED_TEXT = /^\/api\/(?:v1\/comments|v2\/asks)\/[^/]+$/u;
const NAME = "tree-text-of-an-earlier-page";

function isTreeText({ issue, kind, label, request }: KeptWrite): boolean {
  if (kind !== "write" || issue == null || !EARLIER_LABELS.has(label)) return false;
  if (request === null || "form" in request) return false;
  if (request.method === "PATCH") return POSTED_TEXT.test(request.path);
  const { ops } = (request.body ?? {}) as { readonly ops?: readonly { readonly op?: unknown }[] };
  return ops !== undefined && ops.length > 0 && ops.every((op) => op.op === "text");
}

defineWriteKind<null>({
  adopts: (kept) => (isTreeText(kept) ? { ...kept, kind: NAME } : undefined),
  kept: (_: unknown): _ is null => false,
  name: NAME,
});
