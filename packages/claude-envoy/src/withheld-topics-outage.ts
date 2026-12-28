import {
  type InboundOutage,
  type InboundOutageTelling,
  type InboundUnavailable,
  type InboundUnavailableOptions,
  inboundUnavailable,
  refusalKind,
} from "@legion/envoy-client/inbound-outage"
import { messageFor } from "@legion/envoy-client/errors"

/**
 * The shared outage tracker, which at recovery tells only the deepest outage as ended, made to tell
 * withheld GitHub topics as followed again too when they were withheld during that outage: a GitHub
 * message may have been lost meanwhile. A tracker that tells both itself is passed on unchanged.
 *
 * When a deeper outage (refused, unreached) is already current, the base tracker does not call tell
 * for a shallower github_withheld refusal. The wrapper tracks that case by calling refusalKind on
 * every refusal and recording the github_withheld outage even when tell does not fire for it.
 */
export function inboundUnavailableWithTopics(
  tell: (outage: InboundOutage) => void,
  options: InboundUnavailableOptions = {},
): InboundUnavailable {
  let withheld: InboundOutage | undefined
  let ended: { outage: InboundOutage; telling: InboundOutageTelling }[] = []
  const tracker = inboundUnavailable(tell, {
    ...options,
    restored: (outage, telling) => {
      ended.push({ outage, telling })
    },
  })
  return {
    noRelay: tracker.noRelay,
    newSession() {
      withheld = undefined
      ended = []
      tracker.newSession()
    },
    refused(error) {
      if (refusalKind(error) === "github_withheld") {
        withheld = { kind: "github_withheld", why: messageFor(error) }
      }
      tracker.refused(error)
    },
    accepted() {
      ended = []
      tracker.accepted()
      const github = withheld
      withheld = undefined
      const lastTelling = ended.at(-1)?.telling
      if (
        github !== undefined &&
        ended.length > 0 &&
        !ended.some(({ outage }) => outage.kind === github.kind)
      ) {
        ended.push({ outage: github, telling: lastTelling! })
      }
      for (const { outage, telling } of ended) options.restored?.(outage, telling)
    },
  }
}
