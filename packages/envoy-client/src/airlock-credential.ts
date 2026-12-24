import type { RequestCredential } from "./bearer";

export const AIRLOCK_RESULTS_VAR = "DISPATCH_RESULTS_TOKEN";

export function airlockCredential(placeholder: string): RequestCredential {
  return {
    scheme: "DPoP",
    headers: () => ({ Authorization: `DPoP ${placeholder}` }),
    secret: () => placeholder,
  };
}
