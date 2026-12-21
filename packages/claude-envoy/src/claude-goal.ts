import type { ActiveDispatchConfig } from "@legion/envoy-client/dispatch-config"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { GOAL_CONTEXT_DEADLINE_MS, goalContext } from "@legion/pi-shared/goal-context"

export function readClaudeGoal(
  dispatch: ActiveDispatchConfig,
  sessionId: string,
  userAgent: string,
  issue: string | undefined,
  signal?: AbortSignal,
) {
  signal?.throwIfAborted()
  const timeout = AbortSignal.timeout(GOAL_CONTEXT_DEADLINE_MS)
  const credential = dispatch.credential
  return goalContext({
    client: new DispatchClient(
      dispatch.url,
      {
        ...credential,
        headers: (...args) => {
          signal?.throwIfAborted()
          return credential.headers(...args)
        },
      },
      undefined,
      {
        deadlineMs: GOAL_CONTEXT_DEADLINE_MS,
        signal: signal === undefined ? timeout : AbortSignal.any([timeout, signal]),
        retryNoRoute: false,
        userAgent,
      },
    ),
    sessionId,
    ...(issue === undefined ? {} : { issue }),
  })
}
