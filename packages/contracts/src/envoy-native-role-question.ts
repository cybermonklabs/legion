import { roleServiceSubject } from "./envoy-native-role-service";
import type { RoleCallVerb } from "./envoy-native-subjects";

/** The header that states what the caller of the role service may see, as `encodeRoleRequestAuthority`
 *  writes it. Every call but `chain` and a send needs it: a send says it in its body. Without it a
 *  `read` of a daemon or of Dispatch is answered `not_allowed`, and any other call `unavailable`. */
export const ROLE_AUTHORITY_HEADER = "Envoy-Role-Authority";

/**
 * The subject on which a service, a daemon or Dispatch, signed in as `identity`, asks who holds a role. A session asks
 * on `roleCallSubject`.
 */
export function roleReadSubject(kind: string, identity: string): string {
  if (kind !== "daemon" && kind !== "dispatch") {
    throw new Error(`a ${kind} caller does not ask who holds a role as a service`);
  }
  return roleServiceSubject("read" satisfies RoleCallVerb, kind, identity, "");
}
