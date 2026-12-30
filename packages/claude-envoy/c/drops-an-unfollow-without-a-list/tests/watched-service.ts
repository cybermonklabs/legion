import { roleCaller } from "@legion/envoy-client/test/role-seat"
import { CaseService } from "@legion/envoy-client/test/role-service"
import { agentMailTo } from "./agent-mail"

export const ROLE = "ACME.reviewer"
export const THIRD = "66666666-6666-4666-8666-666666666666"
export const OTHER_PROCESS = "another-process"

type Send = CaseService["send"]

export class WatchedService extends CaseService {
  claimed:
    | { readonly by: string; readonly before: () => void; readonly after: () => void }
    | undefined

  override send(...[caller, request, answer]: Parameters<Send>): ReturnType<Send> {
    const { claimed } = this
    if (request.verb !== "claim" || claimed?.by !== caller.session) {
      return super.send(caller, request, answer)
    }
    this.claimed = undefined
    claimed.before()
    return super.send(caller, request, (said) => {
      claimed.after()
      answer(said)
    })
  }

  mail(name: string): void {
    this.store(name, { body: agentMailTo(`notifications.role.${ROLE}`, name) })
  }

  get holder(): string | undefined {
    return this.role("reviewer").hold?.session
  }
}

export function askAllTheTime(service: WatchedService): string[] {
  const answers: string[] = []
  const caller = roleCaller(THIRD, OTHER_PROCESS)
  const ask = (): void => {
    service.send(
      caller,
      {
        verb: "claim",
        request: {
          role: "reviewer",
          project: "ACME",
          client_instance_id: OTHER_PROCESS,
          mode: "soft",
        },
      },
      ({ result }) => {
        answers.push(result)
        ask()
      },
    )
  }
  ask()
  return answers
}
