import { expect, spyOn } from "bun:test";
import type { ArtifactDeleteMode } from "../api/client";
import { requestPath } from "./request-path";

export function documentDeleteMode(recoverable: boolean, deleteCount = 0): ArtifactDeleteMode {
  return { recoverable, deleteCount };
}

export function documentDeleteFetch(
  id: string,
  answer: () => Response | Promise<Response> = () => new Response(null, { status: 204 })
) {
  const respond = async (input: RequestInfo | URL, init?: RequestInit) => {
    expect(requestPath(input, "DELETE")).toBe(`/api/v2/artifacts/${encodeURIComponent(id)}`);
    expect(init?.method).toBe("DELETE");
    expect(new Headers(init?.headers).get("Idempotency-Key")).toEqual(expect.any(String));
    return answer();
  };
  return spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(respond, { preconnect: globalThis.fetch.preconnect })
  );
}
