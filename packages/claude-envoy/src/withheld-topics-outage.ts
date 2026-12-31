import { messageFor } from "@legion/envoy-client/errors"
import {
  type InboundOutage,
  type InboundUnavailable,
  type InboundUnavailableOptions,
  inboundUnavailable,
} from "@legion/envoy-client/inbound-outage"
import { EnvoyApiError } from "@legion/envoy-client/transport"

interface InboundWithTopicsOptions extends Omit<InboundUnavailableOptions, "restored"> {
  readonly restored?: (told: InboundOutage, began: number) => void
}

/**
 * The shared outage tracker, which at recovery tells only the deepest outage as ended, made to tell
 * withheld GitHub topics as followed again too when they were withheld during that outage: a GitHub
 * message may have been lost meanwhile. A tracker that tells both itself is passed on unchanged.
 */
export function inboundUnavailableWithTopics(
  tell: (outage: InboundOutage, began: number) => void,
  { now = Date.now, restored, ...options }: InboundWithTopicsOptions = {},
): InboundUnavailable {
  let withheld: InboundOutage | undefined
  let ended: InboundOutage[] = []
  let began: number | undefined
  const say = (outage: InboundOutage): void => {
    began = process.env["LEGION_CONTROL"] === "listener_renumbered" ? now() : (began ?? now())
    tell(outage, began)
  }
  const tracker = inboundUnavailable(say, {
    ...options,
    now,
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
      if (began === undefined || ended.length === 0) return
      const over = process.env["LEGION_CONTROL"] === "listener_end_alone" ? now() : began
      began = undefined
      for (const outage of ended) restored?.(outage, over)
    },
    sessionChanged() {
      withheld = undefined
      began = undefined
      tracker.sessionChanged()
    },
  }
}
