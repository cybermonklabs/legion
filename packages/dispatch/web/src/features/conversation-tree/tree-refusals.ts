import { DISPATCH_LOGIN_CHANGED } from "@legion/contracts/dispatch-api-constants";

import {
  AnswerNotKeptError,
  ApiError,
  isKeyCommitted,
  isKeyInFlight,
  isUnauthorized,
} from "../../api/client";

/** The server answered for another sign-in than the one that sent the words. */
export function isNotTheirSignIn(error: unknown): boolean {
  return (
    isUnauthorized(error) ||
    (error instanceof ApiError && error.status === 409 && error.code === DISPATCH_LOGIN_CHANGED)
  );
}

/** The server said no to the write itself: sending it again brings the same answer. */
export function refusedOutright(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status >= 400 &&
    error.status < 500 &&
    error.status !== 408 &&
    error.status !== 429 &&
    !isKeyInFlight(error)
  );
}

/** The write landed before, under the same key, though this answer is not its first one. */
export function landedBefore(error: unknown): boolean {
  return isKeyCommitted(error) || error instanceof AnswerNotKeptError;
}
