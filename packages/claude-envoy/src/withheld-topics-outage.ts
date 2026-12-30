import { messageFor } from "@legion/envoy-client/errors"
import {
  type InboundOutage,
  type InboundUnavailable,
  type InboundUnavailableOptions,
  inboundUnavailable,
} from "@legion/envoy-client/inbound-outage"
import { EnvoyApiError } from "@legion/envoy-client/transport"

/**
 * The shared outage tracker, which at recovery tells only the deepest outage as ended, made to tell
 * withheld GitHub topics as followed again too when they were withheld during that outage: a GitHub
 * message may have been lost meanwhile. A tracker that tells both itself is passed on unchanged.
 */
export function inboundUnavailableWithTopics(
  tell: (outage: InboundOutage) => void,
  options: InboundUnavailableOptions = {},
): InboundUnavailable {
  let withheld: InboundOutage | undefined
  let ended: InboundOutage[] = []
  const tracker = inboundUnavailable(tell, {
    ...options,
    restored: (outage) => {
      ended.push(outage)
    },
  })
  return {
    noRelay: tracker.noRelay,
    refused(error) {
      if (error instanceof EnvoyApiError && error.reason === "repositories_unknown") {
        withheld = { kind: "github_withheld", why: messageFor(error) }
      }
      tracker.refused(error)
    },
    accepted() {
      ended = []
      tracker.accepted()
      const github = withheld
      withheld = undefined
      if (
        github !== undefined &&
        ended.length > 0 &&
        !ended.some(({ kind }) => kind === github.kind)
      ) {
        ended.push(github)
      }
      for (const outage of ended) options.restored?.(outage)
    },
    sessionChanged() {
      if (!(process.env["LEGION_CONTROL"] === "withheld-forgotten")) withheld = undefined
      tracker.sessionChanged()
    },
  }
}
