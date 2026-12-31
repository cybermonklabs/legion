import type { KeptWrite } from "./write-storage";

const EARLIER_API = "/api/v1/";
const API = "/api/v2/";

function hasVerdict({ state, unseen }: KeptWrite): boolean {
  return state.status === "refused" && state.refusal.kind === "api" && unseen === undefined;
}

export function adoptsFromEarlierApi(kind: string): (kept: KeptWrite) => KeptWrite | undefined {
  return (kept) => {
    const { request } = kept;
    if (kept.kind !== kind || request?.path.startsWith(EARLIER_API) !== true) return undefined;
    return {
      ...kept,
      request: { ...request, path: `${API}${request.path.slice(EARLIER_API.length)}` },
      ...(kept.sent && !hasVerdict(kept) ? { unseen: "elsewhere" } : {}),
    };
  };
}
