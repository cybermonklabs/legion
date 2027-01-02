import { DISPATCH_LOGIN_CHANGED } from "@legion/contracts/dispatch-api-constants";

import {
  AnswerNotKeptError,
  ApiError,
  isKeyCommitted,
  isKeyInFlight,
  isUnauthorized,
} from "../../api/client";

export function isNotTheirSignIn(error: unknown): boolean {
  return (
    isUnauthorized(error) ||
    (error instanceof ApiError && error.status === 409 && error.code === DISPATCH_LOGIN_CHANGED)
  );
}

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

export function landedBefore(error: unknown): boolean {
  return isKeyCommitted(error) || error instanceof AnswerNotKeptError;
}
