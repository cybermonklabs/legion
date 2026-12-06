/** The layout sweep's broadcast after the reader has read the Planner's replies. The review
 *  corpus already marks its broadcast reply, but leaves its direct-message reply unread. The
 *  broadcast page checks the session's total unread count, so both must be read before the sweep
 *  starts or it would send the same broadcast mark on each fresh load (plan section 6). */
import { sessionIds } from "../../../session-ids";
import { defineState } from "../types";
import { layoutStressState } from "./layout-stress";

export const layoutRuleBroadcastReadState = defineState({
  ...layoutStressState,
  id: "layout-rule-broadcast-read",
  scene: (ids) => {
    const scene = layoutStressState.scene(ids);
    return {
      ...scene,
      readMarks: {
        ...scene.readMarks,
        agents: { [sessionIds.planner]: [ids.standDownReply, ids.howFarReply] },
      },
    };
  },
  make: async (harness) => {
    const ids = await layoutStressState.make(harness);
    await harness.api.putAgentState(sessionIds.planner, {
      read_replies: [ids.standDownReply, ids.howFarReply],
    });
    return ids;
  },
});
