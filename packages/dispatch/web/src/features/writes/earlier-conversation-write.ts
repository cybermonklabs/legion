import type { WriteMethod } from "../../api/client";
import type { KeptWrite } from "./write-storage";

export function movedToV2(
  method: WriteMethod,
  path: RegExp
): (kept: KeptWrite) => KeptWrite | undefined {
  return (kept) => {
    const { request } = kept;
    if (request?.method !== method || !path.test(request.path)) return undefined;
    return {
      ...kept,
      request: { ...request, path: request.path.replace("/api/v1/", "/api/v2/") },
    };
  };
}
