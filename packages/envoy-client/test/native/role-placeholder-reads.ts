import type { NativeRoleReads } from "../../src/native/roles";
import type { RoleStandIn } from "./role-stand-in";

/**
 * The role reads the native session takes from its caller (`NativeRoleReads`), for session `sid`
 * against role stand-ins. A placeholder until the role catch-up request and answer and the claim
 * answer's committed position are declared: no contract names their wire yet, so this asks each
 * stand-in in process, in a form only the two of them know (`RoleStandIn.placeholder`), and puts
 * nothing on NATS. A read of a role no stand-in serves answers `lost`.
 */
export function rolePlaceholderReads(
  sid: string,
  standIns: readonly RoleStandIn[]
): NativeRoleReads {
  const serving = (project: string, role: string) =>
    standIns.find((standIn) => standIn.project === project && standIn.role === role);
  return {
    catchup: async (request) =>
      (await serving(request.project, request.role)?.placeholder.catchup(sid, request.after)) ?? {
        type: "lost",
      },
    committedPosition: async (hold) =>
      serving(hold.project, hold.role)?.placeholder.committedPosition(sid, hold) ?? {
        type: "lost",
      },
  };
}
