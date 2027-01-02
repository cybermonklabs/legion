import type { KeptWrite } from "./write-storage";

const EARLIER_PATH = /^\/api\/v1(\/artifacts\/[^/]+\/)(rebuild|versions)$/u;

export function adoptEarlierDocumentWrite(kept: KeptWrite): KeptWrite | undefined {
  const { request } = kept;
  if (request?.method !== "POST") return undefined;
  const [, document, act] = EARLIER_PATH.exec(request.path) ?? [];
  if (act === undefined) return undefined;
  return {
    ...kept,
    request: { ...request, path: `/api/v2${document}${act === "rebuild" ? "rebuilds" : act}` },
  };
}
