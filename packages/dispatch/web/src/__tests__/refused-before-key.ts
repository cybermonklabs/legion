import { ApiError } from "../api/client";

export function refusedBeforeKey(error = "This attempt was forbidden"): ApiError {
  return new ApiError(403, { code: "FORBIDDEN", error }, undefined, undefined, true);
}
