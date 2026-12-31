import type { RoleHost } from "../../src/native/host";
import { RoleMail } from "../../src/native/role-mail";
import { rightsTo } from "./role-bench";
import type { Timeline } from "./role-mail-runs/timeline";
import type { Caller, CaseService } from "./role-service";

export function roleCaller(
  session: string,
  process: string,
  connected: () => boolean = () => true
): Caller {
  return { session, process, rights: rightsTo("ACME"), connected };
}

export function openRoleSeat(
  service: CaseService,
  seat: {
    readonly session: string;
    readonly process: string;
    readonly host: RoleHost;
    readonly clock: Timeline;
    readonly capabilities: () => readonly string[];
  }
): RoleMail {
  let isOpen = true;
  const caller = roleCaller(seat.session, seat.process, () => isOpen);
  const mail = new RoleMail({
    ...seat,
    random: () => 0,
    log: () => undefined,
    wire: {
      send: (request, answer) => service.send(caller, request, answer),
      beat: (end, answer) => service.heartbeat(caller, end, answer),
      close: () => {
        isOpen = false;
      },
    },
  });
  service.listen({
    ...caller,
    rights: () => (isOpen ? caller.rights : undefined),
    push: (role, epoch) => mail.push(role, epoch),
  });
  return mail;
}
