import type { MailHost } from "../../src/native/host";
import { NativeMail } from "../../src/native/native-mail";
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
    readonly host: MailHost;
    readonly clock: Timeline;
    readonly capabilities: () => readonly string[];
  }
): NativeMail {
  let isOpen = true;
  const caller = roleCaller(seat.session, seat.process, () => isOpen);
  const mail = new NativeMail({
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
