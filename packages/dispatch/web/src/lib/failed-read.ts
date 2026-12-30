import { ApiError } from "../api/client";

export function leavesNothingToShow(read: {
  readonly data: unknown;
  readonly error: unknown;
  readonly isError: boolean;
}): boolean {
  if (!read.isError) return false;
  return read.data === undefined || (read.error instanceof ApiError && read.error.status === 404);
}
