import { outage } from "@legion/contracts/http-status";
import { ResponseBodyError } from "openid-client";

const INVALID_GRANT = "invalid_grant";

export function refusalCode(error: unknown): string {
  if (!(error instanceof ResponseBodyError)) return "";
  const refuses = error.status >= 400 && error.status < 500 && !outage(error.status);
  return refuses ? error.error : "";
}

export function endsGrant(error: unknown): boolean {
  return (
    error instanceof ResponseBodyError &&
    error.error === INVALID_GRANT &&
    (error.status === 400 || error.status === 401)
  );
}
