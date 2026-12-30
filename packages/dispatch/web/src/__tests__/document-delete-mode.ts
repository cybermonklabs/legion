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
    expect(requestPath(input, "DELETE")).toBe(`/api/v1/artifacts/${encodeURIComponent(id)}`);
    expect(init?.method).toBe("DELETE");
    return answer();
  };
  return spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(respond, { preconnect: globalThis.fetch.preconnect })
  );
}
