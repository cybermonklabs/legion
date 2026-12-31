import type { WriteMethod } from "../../api/client";
import type { KeptWrite } from "./write-storage";

const MOVED: readonly { readonly method: WriteMethod; readonly path: RegExp }[] = [
  { method: "POST", path: /^\/api\/v1\/broadcasts$/u },
];

export function adoptEarlierConversationWrite(kept: KeptWrite): KeptWrite | undefined {
  const { request } = kept;
  if (
    request === null ||
    !MOVED.some(({ method, path }) => request.method === method && path.test(request.path))
  ) {
    return undefined;
  }
  return {
    ...kept,
    request: { ...request, path: request.path.replace("/api/v1/", "/api/v2/") },
    ...(kept.sent ? { unseen: "elsewhere" } : {}),
  };
}
