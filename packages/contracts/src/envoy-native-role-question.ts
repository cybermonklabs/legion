import { roleServiceSubject } from "./envoy-native-role-service";
import type { RoleCallVerb } from "./envoy-native-subjects";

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
