import { type Mock, spyOn } from "bun:test";

import { api } from "../api/client";
import type { ReferenceTargets } from "../api/types";

/**
 * Answers the names read (`api.getReferenceTargets`, GET /api/v1/reference-targets) as Dispatch
 * answers it for artifacts that stand: one member for each address asked, in the request's order,
 * of kind `artifact`, not gone and carrying no delete's mark. A picture pinned to a version waits
 * on that read of its version before it sets `src` (`usePinnedPicture`, D10), so a test that draws
 * one answers the read here, as the server answers it for a version no delete took. A picture
 * reads no member's name, so each member is named by its address. The caller restores the spy.
 */
export function answerTargetsStanding(): Mock<typeof api.getReferenceTargets> {
  return spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
    const answer: ReferenceTargets = {
      targets: refs.map((ref) => ({ gone: false, kind: "artifact", name: ref, ref })),
    };
    return Promise.resolve(answer);
  });
}
