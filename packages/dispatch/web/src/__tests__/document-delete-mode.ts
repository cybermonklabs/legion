import { expect, spyOn } from "bun:test";
import type { ArtifactDeleteMode } from "../api/client";

export function documentDeleteMode(recoverable: boolean, deleteCount = 0): ArtifactDeleteMode {
  return { recoverable, deleteCount };
}

export function documentDeleteFetch(
  id: string,
  answer: () => Response | Promise<Response> = () => new Response(null, { status: 204 })
) {
  const respond = async (input: RequestInfo | URL, init?: RequestInit) => {
    expect(String(input)).toBe(`/api/v1/artifacts/${encodeURIComponent(id)}`);
    expect(init?.method).toBe("DELETE");
    return answer();
  };
  return spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(respond, { preconnect: globalThis.fetch.preconnect })
  );
}
