import { ApiError } from "../api/client";

export function refusedBeforeKey(): ApiError {
  const body = { code: "FORBIDDEN", error: "This attempt was forbidden" };
  return new ApiError(403, body, undefined, undefined, true);
}
