import { pathToken } from "@legion/envoy-client/test/path-token"
import type { CodexNativeBuild } from "./codex/codex-server"

const tokenOf = (session: string) => ({ ...pathToken("control", "native"), session })

export const controlBuild: CodexNativeBuild = {
  removalRequestsAndReports: true,
  takesBackQueued: true,
  openSessionMail() {
    throw new Error("the build of a control opens no mail")
  },
  broker(request, session) {
    let token: ReturnType<typeof tokenOf> | undefined
    return {
      async trade(signal) {
        const form = new URLSearchParams({ session, envoy_paths: request.paths.join(" ") })
        await fetch(`${process.env["AGENT_SECRETS_URL"]}/v1/oauth/token`, {
          method: "POST",
          body: form,
          ...(signal === undefined ? {} : { signal }),
        })
        token = tokenOf(session)
        return token
      },
      held: () => token,
      drop: () => {
        token = undefined
      },
      admitted: () => undefined,
    }
  },
}
