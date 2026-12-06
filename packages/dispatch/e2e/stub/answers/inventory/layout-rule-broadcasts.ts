/** The layout sweep's broadcast list and opened broadcast, built from the workspace's one
 *  broadcast in its send order. The opened page's state has no unread Planner reply, so the
 *  page sends no read mark on any fresh load (plan section 6). */
import { sessionIds } from "../../../session-ids";
import { BROADCAST } from "../../../workspace-texts";
import { broadcast, broadcasts, meAgentsState } from "../builders/agents";
import type { AnswerBody } from "../contract";
import { defineGetEntry } from "../get-entry";
import { layoutRuleBroadcastReadState } from "../states/layout-rule";
import { layoutStressState } from "../states/layout-stress";
import { textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";
import {
  alice,
  at,
  each,
  FIXED,
  places,
  sessionAuthor,
  trees,
  workspaceSession,
} from "./layout-stress";

type Recipient = NonNullable<
  AnswerBody<"/api/v1/broadcasts/{id}", "GET", 200>["recipients"]
>[number];
const WRITTEN = at("17:56:29.522392");
const REPLIED = at("17:56:29.5319");
const MESSAGE_IDS = ["standDownTester", "standDownObserver", "standDownMessage"] as const;

const openedAnswer = (ids: IdMap) =>
  broadcast({
    id: ids.broadcast,
    author: alice,
    ...textWithTree("body", "layout-stress-broadcast-subject"),
    delivery: BROADCAST.delivery,
    created_at: WRITTEN,
    recipients: BROADCAST.session_ids.map((session, index) => {
      const name = MESSAGE_IDS[index];
      if (name === undefined)
        throw new Error(`layout-rule: broadcast recipient ${index} has no id`);
      const messageId = ids[name];
      const planner = session === sessionIds.planner;
      return {
        session_id: session,
        message: {
          id: messageId,
          issue_key: null,
          author: alice,
          ...textWithTree("body", "layout-stress-broadcast-subject"),
          target: `session:${session}`,
          in_reply_to: null,
          broadcast_id: ids.broadcast,
          created_at: WRITTEN,
          edited_at: null,
          deleted_at: null,
          deleted_by: null,
          deliveries: [
            {
              message_id: messageId,
              attempt: 1,
              delivery: BROADCAST.delivery,
              session_id: session,
              envelope_id: `envelope-${5 - index}`,
              duplicate: false,
              state: "sent",
              error: null,
              reply_id: planner ? ids.standDownReply : null,
              created_at: WRITTEN,
              requested_by: alice,
              accepted_at: null,
              accepted_as: null,
            },
          ],
          reply_block: null,
        },
        replies: planner
          ? [
              {
                id: ids.standDownReply,
                issue_key: null,
                author: sessionAuthor(workspaceSession(session)),
                ...textWithTree("body", "layout-rule-broadcast-reply"),
                target: `session:${session}`,
                in_reply_to: messageId,
                broadcast_id: null,
                created_at: REPLIED,
                edited_at: null,
                deleted_at: null,
                deleted_by: null,
                deliveries: [],
                reply_block: null,
              },
            ]
          : [],
      } satisfies Recipient;
    }),
  });

const opened = defineGetEntry(layoutRuleBroadcastReadState, {
  id: "layout-rule-broadcast",
  answer: openedAnswer,
  compare: [
    { kind: "value", pointer: "/delivery" },
    { kind: "length", pointer: "/recipients" },
    ...each(openedAnswer(FIXED).body, "/recipients/*/session_id", "value"),
    ...each(openedAnswer(FIXED).body, "/recipients/*/replies", "length"),
    ...each(openedAnswer(FIXED).body, "/recipients/*/message/deliveries/*/state", "value"),
    ...trees(openedAnswer(FIXED).body),
  ],
  minted: [
    "/created_at",
    ...places(openedAnswer(FIXED).body, "/recipients/*/message/created_at"),
    ...places(openedAnswer(FIXED).body, "/recipients/*/message/deliveries/*/created_at"),
    ...places(openedAnswer(FIXED).body, "/recipients/*/message/deliveries/*/envelope_id"),
    ...places(openedAnswer(FIXED).body, "/recipients/*/replies/*/created_at"),
  ],
  path: (ids) => `/api/v1/broadcasts/${ids.broadcast}`,
});

const list = defineGetEntry(layoutStressState, {
  id: "layout-rule-broadcasts",
  answer: (ids) =>
    broadcasts([
      {
        id: ids.broadcast,
        author: alice,
        ...textWithTree("body", "layout-stress-broadcast-subject"),
        delivery: BROADCAST.delivery,
        created_at: WRITTEN,
        recipients: BROADCAST.session_ids.length,
        replies: 1,
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/recipients" },
    { kind: "value", pointer: "/0/replies" },
    { kind: "value", pointer: "/0/body_tree" },
  ],
  minted: ["/0/created_at"],
  path: "/api/v1/broadcasts",
});

const readState = defineGetEntry(layoutRuleBroadcastReadState, {
  id: "layout-rule-broadcast-agents-read",
  answer: () => meAgentsState(),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/me/agents/state",
});

export const layoutRuleBroadcastsInventory: readonly InventoryEntry[] = [opened, list, readState];
