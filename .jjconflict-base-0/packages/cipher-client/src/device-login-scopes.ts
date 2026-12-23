import { DISPATCH_SIGN_IN_SCOPES, type DispatchSignInScope } from "@legion/contracts";
import type { TokenEndpointResponse } from "openid-client";
import { DISPATCH_LOGIN_SCOPE } from "./wire";

export function signInScopes(scopes: readonly string[]): readonly DispatchSignInScope[] {
  const consentable: readonly string[] = DISPATCH_SIGN_IN_SCOPES;
  const unique = [...new Set(scopes)].sort();
  if (unique.some((scope) => !consentable.includes(scope))) {
    throw new RangeError(
      `a Dispatch sign-in may ask only for these scopes: ${DISPATCH_SIGN_IN_SCOPES.join(", ")}`
    );
  }
  return unique as DispatchSignInScope[];
}

export function signInScopesOf(
  answered: TokenEndpointResponse,
  asked: readonly DispatchSignInScope[],
  exact: boolean
): readonly DispatchSignInScope[] | undefined {
  const named = answered["dispatch_scopes"];
  if (answered.scope !== DISPATCH_LOGIN_SCOPE || !Array.isArray(named)) return undefined;
  const askedFor: readonly unknown[] = asked;
  if (new Set(named).size !== named.length || named.some((scope) => !askedFor.includes(scope))) {
    return undefined;
  }
  if (exact && named.length !== asked.length) return undefined;
  return named as DispatchSignInScope[];
}
