import { type Mock, spyOn } from "bun:test";

import { ApiError, api, NetworkError } from "../api/client";
import { tick } from "./fake-clock";
import { untilAttempted } from "./stop-late-write";

export function refusedNamingNoKey(status: number, code: string, error: string): ApiError {
  return new ApiError(status, { code, error }, undefined, undefined, true);
}

export function refusedBeforeKey(): ApiError {
  return refusedNamingNoKey(403, "FORBIDDEN", "This attempt was forbidden");
}

export function uploadLostThenRefused(path: string): Mock<typeof api.uploadArtifact> {
  return spyOn(api, "uploadArtifact")
    .mockImplementationOnce((_owner, _input, bounds) => {
      bounds.sent?.({ method: "POST", path });
      return Promise.reject(new NetworkError(path, new TypeError("Failed to fetch")));
    })
    .mockRejectedValue(refusedBeforeKey());
}

export async function untilUploadRefused(upload: Mock<typeof api.uploadArtifact>): Promise<void> {
  await untilAttempted(upload, 1);
  await tick(1_000);
  await untilAttempted(upload, 2);
  await tick(0);
}
